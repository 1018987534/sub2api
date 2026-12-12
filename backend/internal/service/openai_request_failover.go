package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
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
	failover.transportOutcomeUnknown = true
	failover.ResponseBody = payload
	return failover
}

// OpenAIRequestFailoverCache is an optional shared retry journal. Each addition
// must merge atomically so concurrent gateway instances cannot lose failures.
type OpenAIRequestFailoverCache interface {
	GetOpenAIRequestFailedAccounts(context.Context, string) ([]int64, error)
	ClaimOpenAIRequestAccount(context.Context, string, int64, string, time.Duration) (bool, error)
	FinishOpenAIRequestAccount(context.Context, string, int64, string, bool, time.Duration) error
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

// A fresh client request prefers untried routes. Only its inherited failures
// are soft. Current-turn attempts, policy vetoes and active owners never are.
type OpenAIRequestRotation struct {
	Excluded      map[int64]struct{}
	history       map[int64]struct{}
	key, owner    string
	lastAccountID int64
	relaxed       bool
}

func (s *OpenAIGatewayService) NewOpenAIRequestRotation(ctx context.Context, key string) (*OpenAIRequestRotation, error) {
	history, err := s.OpenAIRequestFailedAccounts(ctx, key)
	if err != nil {
		return nil, err
	}
	return NewOpenAIRequestPreference(key, history), nil
}

func NewOpenAIRequestPreference(key string, history map[int64]struct{}) *OpenAIRequestRotation {
	excluded := make(map[int64]struct{}, len(history))
	maps.Copy(excluded, history)
	return &OpenAIRequestRotation{Excluded: excluded, history: history, key: key}
}

// RetrySelection asks the SAME selector once without its inherited preference.
// No second pass for a failed lookup, a cancelled request or after dispatch.
func (r *OpenAIRequestRotation) RetrySelection(ctx context.Context, selected *AccountSelectionResult, err error) bool {
	if len(r.history) == 0 || r.relaxed || r.lastAccountID != 0 || ctx.Err() != nil || selected != nil {
		return false
	}
	if err != nil && !errors.Is(err, ErrNoAvailableAccounts) && !errors.Is(err, ErrNoAvailableCompactAccounts) {
		return false
	}
	r.relaxed = true
	for id := range r.history {
		delete(r.Excluded, id)
	}
	return true
}

func (s *OpenAIGatewayService) OpenAIRequestFailedAccounts(ctx context.Context, key string) (map[int64]struct{}, error) {
	failed := make(map[int64]struct{})
	if s == nil || key == "" {
		return failed, nil
	}
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		ids, err := cache.GetOpenAIRequestFailedAccounts(cacheCtx, key)
		if err != nil {
			return nil, fmt.Errorf("load request failover state: %w", err)
		}
		for _, id := range ids {
			if id > 0 {
				failed[id] = struct{}{}
			}
		}
		return failed, nil
	}
	s.openaiRequestFailoverMu.Lock()
	defer s.openaiRequestFailoverMu.Unlock()
	if entry, ok := s.openaiRequestFailovers[key]; ok {
		if time.Now().Before(entry.expiresAt) {
			maps.Copy(failed, entry.accounts)
		} else {
			delete(s.openaiRequestFailovers, key)
		}
	}
	return failed, nil
}

type openAIRequestClaimKey struct {
	key       string
	accountID int64
}
type openAIRequestClaim struct {
	owner     string
	expiresAt time.Time
}

// Claim the selected account independently of completed failures. A CAS owner
// prevents an expired attempt or duplicate WS callback releasing its successor.
func (s *OpenAIGatewayService) BeginOpenAIRequestAttempt(ctx context.Context, r *OpenAIRequestRotation, account *Account) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s == nil || account == nil {
		return true, nil
	}
	owner := ""
	if r.key != "" && account.IsOpenAI() {
		owner = uuid.NewString()
		ok, err := s.claimOpenAIRequestAccount(ctx, r.key, account.ID, owner)
		if err != nil || !ok {
			return false, err
		}
	}
	// Count only a real handoff. A failed search for a backup is not a switch.
	if r.lastAccountID != 0 && r.lastAccountID != account.ID {
		s.RecordOpenAIAccountSwitch()
	}
	r.lastAccountID, r.owner = account.ID, owner
	// An exhausted pool permits one previously failed route, not another
	// traversal of the failed pool in the same request.
	if r.relaxed {
		maps.Copy(r.Excluded, r.history)
	}
	return true, nil
}

func (s *OpenAIGatewayService) claimOpenAIRequestAccount(ctx context.Context, key string, id int64, owner string) (bool, error) {
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return cache.ClaimOpenAIRequestAccount(cacheCtx, key, id, owner, openAIRequestFailoverTTL)
	}
	s.openaiRequestFailoverMu.Lock()
	defer s.openaiRequestFailoverMu.Unlock()
	if s.openaiRequestClaims == nil {
		s.openaiRequestClaims = make(map[openAIRequestClaimKey]openAIRequestClaim)
	}
	now := time.Now()
	k := openAIRequestClaimKey{key, id}
	if now.Before(s.openaiRequestClaims[k].expiresAt) {
		return false, nil
	}
	if len(s.openaiRequestClaims) >= openAIRequestFailoverMaxEntries {
		for k, v := range s.openaiRequestClaims {
			if !now.Before(v.expiresAt) {
				delete(s.openaiRequestClaims, k)
			}
		}
		if len(s.openaiRequestClaims) >= openAIRequestFailoverMaxEntries {
			return false, errors.New("request reservation journal is full")
		}
	}
	s.openaiRequestClaims[k] = openAIRequestClaim{owner, now.Add(openAIRequestFailoverTTL)}
	return true, nil
}

func (s *OpenAIGatewayService) finishOpenAIRequestAttempt(ctx context.Context, r *OpenAIRequestRotation, id int64, failed bool) {
	if cache, ok := s.cache.(OpenAIRequestFailoverCache); ok {
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := cache.FinishOpenAIRequestAccount(cacheCtx, r.key, id, r.owner, failed, openAIRequestFailoverTTL); err != nil {
			logger.L().Warn("openai.request_failover_cache_finish_failed", zap.Int64("account_id", id), zap.Error(err))
		}
		return
	}
	s.openaiRequestFailoverMu.Lock()
	defer s.openaiRequestFailoverMu.Unlock()
	k := openAIRequestClaimKey{r.key, id}
	if claim := s.openaiRequestClaims[k]; r.owner == "" || claim.owner != r.owner || !time.Now().Before(claim.expiresAt) {
		return
	}
	delete(s.openaiRequestClaims, k)
	if failed {
		s.rememberOpenAIRequestFailedAccountLocked(r.key, id)
	}
}

func (s *OpenAIGatewayService) RememberOpenAIRequestFailure(c *gin.Context, r *OpenAIRequestRotation, account *Account, err error, results ...*OpenAIForwardResult) {
	var result *OpenAIForwardResult
	if len(results) > 0 {
		result = results[0]
	}
	// Pricing admission failed before dispatch, even if the caller is now gone.
	if errors.Is(err, ErrModelPricingUnavailable) {
		if s != nil && c != nil && c.Request != nil && r != nil && r.owner != "" && account != nil {
			s.finishOpenAIRequestAttempt(c.Request.Context(), r, account.ID, false)
		}
		return
	}
	s.recordAccountStability(c, account, result, err)
	if s == nil || c == nil || c.Request == nil || r == nil || r.key == "" || r.owner == "" || account == nil || !account.IsOpenAI() {
		return
	}
	// A client disconnect alone says nothing about the upstream. Once the
	// detached request has returned a definitive error, do not strand its
	// reservation just because the downstream has gone away.
	if c.Request.Context().Err() != nil {
		var failure *UpstreamFailoverError
		var image *OpenAIImagesUpstreamError
		if errors.Is(err, ErrImageOutcomeUnknown) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		confirmed := errors.As(err, &failure) && failure.StatusCode >= 400 && !failure.transportOutcomeUnknown && !failure.ConnectionResetBeforeOutput && !openAIStreamTransportFailure(failure.ResponseBody)
		if !confirmed && !(errors.As(err, &image) && image.StatusCode >= 400) {
			return
		}
	}
	if GetOpsCyberPolicy(c) != nil {
		s.finishOpenAIRequestAttempt(c.Request.Context(), r, account.ID, false)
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
	s.finishOpenAIRequestAttempt(c.Request.Context(), r, account.ID, upstreamFailure)
}

func (s *OpenAIGatewayService) rememberOpenAIRequestFailedAccountLocked(key string, id int64) {
	now := time.Now()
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
}

// Caller holds openaiRequestFailoverMu. Only evict preference history, never claims.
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
