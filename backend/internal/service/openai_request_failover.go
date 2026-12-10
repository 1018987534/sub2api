package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const openAIRequestFailoverTTL = 30 * time.Minute
const openAIRequestFailoverMaxEntries = 4096

// Buffered endpoints have not emitted their response when reading fails. Use
// the same transport classification as Responses instead of ending rotation.
func (s *OpenAIGatewayService) newOpenAIBufferedReadFailoverError(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, err error) error {
	var clientCtx context.Context
	if c != nil && c.Request != nil {
		clientCtx = c.Request.Context()
	}
	if account == nil || !account.IsOpenAI() || !shouldClassifyOpenAIUpstreamStreamReadError(err, ctx, clientCtx) {
		return err
	}
	code, message := classifyOpenAIUpstreamStreamReadError(err)
	payload, _ := json.Marshal(gin.H{"error": gin.H{"type": "upstream_error", "code": code, "message": message}})
	failover := s.newOpenAIStreamFailoverError(c, account, false, resp.Header.Get("x-request-id"), payload, message, resp.Header)
	failover.ResponseBody = payload
	return failover
}

// OpenAIRequestFailoverCache is an optional shared retry journal. Each addition
// must merge atomically so concurrent gateway instances cannot lose failures.
type OpenAIRequestFailoverCache interface {
	GetOpenAIRequestFailedAccounts(context.Context, string) ([]int64, error)
	AddOpenAIRequestFailedAccount(context.Context, string, int64, time.Duration) error
	ClaimOpenAIRequestAccount(context.Context, string, int64, time.Duration) (bool, error)
	ReleaseOpenAIRequestAccount(context.Context, string, int64) error
	ClearOpenAIRequestFailedAccounts(context.Context, string) error
}

type openAIRequestFailoverEntry struct {
	accounts  map[int64]struct{}
	expiresAt time.Time
}

// OpenAIRequestFailoverKey identifies one logical request across fresh HTTP
// requests. JSON formatting and key order do not change its identity. No prompt
// or credential is stored; session, key, group, model and endpoint isolate it.
func OpenAIRequestFailoverKey(apiKeyID int64, groupID *int64, model, session, endpoint string, body []byte) string {
	if apiKeyID <= 0 || len(body) == 0 {
		return ""
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&value) == nil {
		if normalized, err := json.Marshal(value); err == nil {
			body = normalized
		}
	}
	group := int64(0)
	if groupID != nil {
		group = *groupID
	}
	return HashUsageRequestPayload([]byte(fmt.Sprintf("%d:%d:%q:%q:%q:%s", apiKeyID, group, model, session, endpoint, HashUsageRequestPayload(body))))
}

// Multipart boundaries change on client retries. Hash parsed fields and the
// actual uploads so an edited source image cannot inherit another request's failures.
func (r *OpenAIImagesRequest) FailoverRequestIdentity() []byte {
	if r == nil {
		return nil
	}
	copy := *r
	copy.Body = nil
	copy.Uploads = append([]OpenAIImagesUpload(nil), r.Uploads...)
	digests := make([]string, 0, len(copy.Uploads)+2)
	for i := range copy.Uploads {
		digests = append(digests, HashUsageRequestPayload(copy.Uploads[i].Data))
		copy.Uploads[i].Data = nil
	}
	for _, ptr := range []**OpenAIImagesUpload{&copy.MaskUpload, &copy.MarkupUpload} {
		if *ptr != nil {
			upload := **ptr
			digests = append(digests, HashUsageRequestPayload(upload.Data))
			upload.Data = nil
			*ptr = &upload
		}
	}
	copy.ContentType = "multipart/form-data"
	identity, _ := json.Marshal(struct {
		Request       OpenAIImagesRequest
		UploadDigests []string
	}{copy, digests})
	return identity
}

func (s *OpenAIGatewayService) OpenAIRequestFailedAccounts(ctx context.Context, key string) (map[int64]struct{}, error) {
	failed := make(map[int64]struct{})
	if s == nil || key == "" {
		return failed, nil
	}
	now := time.Now()
	s.openaiRequestFailoverMu.Lock()
	if entry, ok := s.openaiRequestFailovers[key]; ok {
		if now.Before(entry.expiresAt) {
			for id := range entry.accounts {
				failed[id] = struct{}{}
			}
			entry.expiresAt = now.Add(openAIRequestFailoverTTL)
			s.openaiRequestFailovers[key] = entry
		} else {
			delete(s.openaiRequestFailovers, key)
		}
	}
	s.openaiRequestFailoverMu.Unlock()
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		ids, err := cache.GetOpenAIRequestFailedAccounts(cacheCtx, key)
		if err != nil {
			logger.L().Warn("openai.request_failover_cache_read_failed", zap.Error(err))
			return failed, fmt.Errorf("load request failover state: %w", err)
		} else {
			failed = make(map[int64]struct{}, len(ids))
			for _, id := range ids {
				if id > 0 {
					failed[id] = struct{}{}
				}
			}
			s.openaiRequestFailoverMu.Lock()
			entry := s.openaiRequestFailovers[key]
			if len(failed) > 0 {
				if s.openaiRequestFailovers == nil {
					s.openaiRequestFailovers = make(map[string]openAIRequestFailoverEntry)
				}
				entry.accounts = make(map[int64]struct{}, len(failed))
				for id := range failed {
					entry.accounts[id] = struct{}{}
				}
				entry.expiresAt = now.Add(openAIRequestFailoverTTL)
				s.makeOpenAIRequestFailoverSpace(key, now)
				s.openaiRequestFailovers[key] = entry
			} else {
				delete(s.openaiRequestFailovers, key)
			}
			s.openaiRequestFailoverMu.Unlock()
		}
	}
	return failed, nil
}

// Reserve before forwarding. A lost connection after the shared write cannot
// make another gateway repeat an account whose outcome is already uncertain.
func (s *OpenAIGatewayService) BeginOpenAIRequestAttempt(ctx context.Context, key string, account *Account) (bool, error) {
	if s == nil || key == "" || account == nil || !account.IsOpenAI() {
		return true, nil
	}
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		claimed, err := cache.ClaimOpenAIRequestAccount(cacheCtx, key, account.ID, openAIRequestFailoverTTL)
		if err != nil {
			return false, fmt.Errorf("reserve request failover account: %w", err)
		}
		return claimed, nil
	}
	now := time.Now()
	s.openaiRequestFailoverMu.Lock()
	defer s.openaiRequestFailoverMu.Unlock()
	if s.openaiRequestFailovers == nil {
		s.openaiRequestFailovers = make(map[string]openAIRequestFailoverEntry)
	}
	entry := s.openaiRequestFailovers[key]
	if !now.Before(entry.expiresAt) {
		entry = openAIRequestFailoverEntry{accounts: make(map[int64]struct{})}
	}
	if _, exists := entry.accounts[account.ID]; exists {
		return false, nil
	}
	for k, v := range s.openaiRequestFailovers {
		if !now.Before(v.expiresAt) {
			delete(s.openaiRequestFailovers, k)
		}
	}
	if _, exists := s.openaiRequestFailovers[key]; !exists && len(s.openaiRequestFailovers) >= openAIRequestFailoverMaxEntries {
		return false, errors.New("request failover journal is full")
	}
	entry.accounts[account.ID] = struct{}{}
	entry.expiresAt = now.Add(openAIRequestFailoverTTL)
	s.openaiRequestFailovers[key] = entry
	return true, nil
}

func (s *OpenAIGatewayService) releaseOpenAIRequestAttempt(ctx context.Context, key string, id int64) {
	s.openaiRequestFailoverMu.Lock()
	if entry, ok := s.openaiRequestFailovers[key]; ok {
		delete(entry.accounts, id)
		if len(entry.accounts) == 0 {
			delete(s.openaiRequestFailovers, key)
		}
	}
	s.openaiRequestFailoverMu.Unlock()
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := cache.ReleaseOpenAIRequestAccount(cacheCtx, key, id); err != nil {
			logger.L().Warn("openai.request_failover_cache_release_failed", zap.Int64("account_id", id), zap.Error(err))
		}
	}
}

func (s *OpenAIGatewayService) RememberOpenAIRequestFailure(c *gin.Context, key string, account *Account, err error, results ...*OpenAIForwardResult) {
	var result *OpenAIForwardResult
	if len(results) > 0 {
		result = results[0]
	}
	s.recordAccountStability(c, account, result, err)
	if s == nil || c == nil || c.Request == nil || key == "" || account == nil || !account.IsOpenAI() ||
		c.Request.Context().Err() != nil {
		return
	}
	if GetOpsCyberPolicy(c) != nil {
		s.releaseOpenAIRequestAttempt(c.Request.Context(), key, account.ID)
		return
	}
	var failover *UpstreamFailoverError
	upstreamFailure := errors.As(err, &failover) && failover.ShouldRetryNextAccount()
	if _, _, ok := OpenAIUpstreamStreamReadErrorDetails(err); ok {
		upstreamFailure = true
	}
	var imageErr *OpenAIImagesUpstreamError
	if errors.As(err, &imageErr) && IsOpenAIImagesRetryableUpstreamError(imageErr) {
		upstreamFailure = true
	}
	var turnErr *openAIWSIngressTurnError
	if errors.As(err, &turnErr) && (turnErr.stage == "read_upstream" || turnErr.stage == "write_upstream") {
		upstreamFailure = true
	}
	if events, ok := c.Get(OpsUpstreamErrorsKey); ok {
		if list, ok := events.([]*OpsUpstreamErrorEvent); ok {
			for _, event := range list {
				if event != nil && event.AccountID == account.ID && event.Kind == openAIStreamFailedAfterOutputKind {
					upstreamFailure = true
				}
			}
		}
	}
	if !upstreamFailure {
		s.releaseOpenAIRequestAttempt(c.Request.Context(), key, account.ID)
		return
	}
	s.rememberOpenAIRequestFailedAccount(c.Request.Context(), key, account.ID)
}

func (s *OpenAIGatewayService) rememberOpenAIRequestFailedAccount(ctx context.Context, key string, id int64) {
	now := time.Now()
	s.openaiRequestFailoverMu.Lock()
	if s.openaiRequestFailovers == nil {
		s.openaiRequestFailovers = make(map[string]openAIRequestFailoverEntry)
	}
	entry, ok := s.openaiRequestFailovers[key]
	if !ok || !now.Before(entry.expiresAt) {
		entry = openAIRequestFailoverEntry{accounts: make(map[int64]struct{})}
	}
	entry.accounts[id] = struct{}{}
	entry.expiresAt = now.Add(openAIRequestFailoverTTL)
	s.makeOpenAIRequestFailoverSpace(key, now)
	s.openaiRequestFailovers[key] = entry
	s.openaiRequestFailoverMu.Unlock()
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := cache.AddOpenAIRequestFailedAccount(cacheCtx, key, id, openAIRequestFailoverTTL); err != nil {
			logger.L().Warn("openai.request_failover_cache_write_failed", zap.Int64("account_id", id), zap.Error(err))
		}
	}
}

// Caller holds openaiRequestFailoverMu. Redis remains the shared authority;
// this bound only limits the local fallback retained during cache outages.
func (s *OpenAIGatewayService) makeOpenAIRequestFailoverSpace(key string, now time.Time) {
	if _, exists := s.openaiRequestFailovers[key]; !exists && len(s.openaiRequestFailovers) >= openAIRequestFailoverMaxEntries {
		oldestKey := ""
		var oldest time.Time
		for k, v := range s.openaiRequestFailovers {
			if !now.Before(v.expiresAt) {
				delete(s.openaiRequestFailovers, k)
				continue
			}
			if oldestKey == "" || v.expiresAt.Before(oldest) {
				oldestKey, oldest = k, v.expiresAt
			}
		}
		if len(s.openaiRequestFailovers) >= openAIRequestFailoverMaxEntries {
			delete(s.openaiRequestFailovers, oldestKey)
		}
	}
}

func (s *OpenAIGatewayService) ClearOpenAIRequestFailures(ctx context.Context, key string) {
	if s == nil || strings.TrimSpace(key) == "" {
		return
	}
	s.openaiRequestFailoverMu.Lock()
	delete(s.openaiRequestFailovers, key)
	s.openaiRequestFailoverMu.Unlock()
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := cache.ClearOpenAIRequestFailedAccounts(cacheCtx, key); err != nil {
			logger.L().Warn("openai.request_failover_cache_clear_failed", zap.Error(err))
		}
	}
}
