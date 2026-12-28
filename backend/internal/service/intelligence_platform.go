package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// The public edge strips X-Sub2API-* ingress identity headers. This receipt
// is untrusted input; normal Key auth and the one-use Redis binding validate it.
const IntelligenceRequestHeader = "X-Intelligence-Request"

// This short-lived routing receipt contains no credentials. The normal API
// key middleware must authenticate every HTTP request before it can be used.
// Consuming it once prevents replay, including across gateway processes.
type IntelligenceRequestCache interface {
	PutIntelligenceRequest(context.Context, string, []byte, time.Duration) error
	TakeIntelligenceRequest(context.Context, string) ([]byte, error)
}

type intelligencePlatformKey struct{}
type intelligencePlatformBoundKey struct{}
type intelligencePlatform struct {
	probe      *intelligence.HTTPProbe
	config     intelligence.Config
	generation string
}

type intelligencePlatformReceipt struct {
	KeyID      int64
	UserID     int64
	GroupID    int64
	AccountID  int64
	Model      string
	Protocol   string
	Path       string
	BodyHash   string
	Generation string
	ExpiresAt  time.Time
	Retries    int
}

type intelligencePlatformBound struct {
	receipt   intelligencePlatformReceipt
	account   *Account
	token     string
	probe     intelligenceProbeStream
	err       error
	forwarded bool
}

type intelligencePlatformOutcome struct {
	Code   string
	Limit  string
	Stop   string
	Status int
	Delay  time.Duration
	Until  time.Time
}

// WithIntelligencePlatformRequests switches sampling transport to our public
// platform API. Selection and the round slot stay with the probe runner; all
// API authentication, user limits, usage logging and charging stay in the API.
func WithIntelligencePlatformRequests(ctx context.Context, c intelligence.Config, probe *intelligence.HTTPProbe, recoveryGeneration string) context.Context {
	return context.WithValue(ctx, intelligencePlatformKey{}, &intelligencePlatform{probe: probe, config: c, generation: recoveryGeneration})
}

func hasIntelligencePlatformTransport(ctx context.Context) bool {
	platform, _ := ctx.Value(intelligencePlatformKey{}).(*intelligencePlatform)
	return platform != nil && platform.probe != nil && platform.config.APIKeyID > 0 && platform.config.UpdatedBy > 0
}

func IsIntelligencePlatformRequest(ctx context.Context) bool {
	return ctx != nil && ctx.Value(intelligencePlatformBoundKey{}) != nil
}

var errIntelligencePlatformRequest = errors.New("invalid intelligence routing receipt")

func intelligenceBodyHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// BindIntelligencePlatformRequest is called after normal key authentication
// and before the handler changes the model/body. No header can select an
// account without an exact key, owner, group, payload and live runner receipt.
func (s *OpenAIGatewayService) BindIntelligencePlatformRequest(ctx context.Context, req *http.Request, key *APIKey, body []byte) (context.Context, error) {
	token := req.Header.Get(IntelligenceRequestHeader)
	if token == "" {
		return ctx, nil
	}
	if _, err := uuid.Parse(token); err != nil || len(token) != 36 || key == nil || key.User == nil || key.User.ID != key.UserID || !key.User.IsAdmin() || key.GroupID == nil {
		return ctx, errIntelligencePlatformRequest
	}
	cache, ok := s.cache.(IntelligenceRequestCache)
	if !ok {
		return ctx, errIntelligencePlatformRequest
	}
	raw, err := cache.TakeIntelligenceRequest(ctx, token)
	var r intelligencePlatformReceipt
	if err != nil || json.Unmarshal(raw, &r) != nil || !time.Now().Before(r.ExpiresAt) ||
		r.KeyID != key.ID || r.UserID != key.UserID || r.GroupID != *key.GroupID ||
		req.Method != http.MethodPost || req.URL.Path != r.Path || r.BodyHash != intelligenceBodyHash(body) ||
		!IntelligenceProtectionGroupEligible(key.Group) || s.accountRepo == nil {
		return ctx, errIntelligencePlatformRequest
	}
	var requestModel struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &requestModel) != nil || requestModel.Model != r.Model ||
		(r.Protocol == "responses" && r.Path != "/v1/responses") ||
		(r.Protocol == "chat_completions" && r.Path != "/v1/chat/completions") ||
		(r.Protocol == "messages" && r.Path != "/v1/messages") ||
		(r.Protocol != "responses" && r.Protocol != "chat_completions" && r.Protocol != "messages") {
		return ctx, errIntelligencePlatformRequest
	}
	account, err := s.accountRepo.GetByID(ctx, r.AccountID)
	if err != nil || account == nil || account.ID != r.AccountID || account.Platform != PlatformOpenAI || !account.matchesSchedulingGroup(key.GroupID) {
		return ctx, errIntelligencePlatformRequest
	}
	recovery := r.Generation != ""
	if recovery && (account.GetExtraString(intelligencePauseUntilKey) != r.Generation || !intelligenceIsolationActive(account, time.Now())) {
		return ctx, errIntelligencePlatformRequest
	}
	if !recovery && intelligenceIsolationActive(account, time.Now()) {
		return ctx, errIntelligencePlatformRequest
	}
	if recovery {
		if due, err := time.Parse(time.RFC3339Nano, r.Generation); err != nil || time.Now().Before(due) {
			return ctx, errIntelligencePlatformRequest
		}
		ctx = context.WithValue(ctx, intelligenceFallbackGroupKey{}, r.GroupID)
	}
	check := *account
	if recovery && strings.HasPrefix(check.TempUnschedulableReason, "intelligence:") {
		check.TempUnschedulableUntil = nil
	}
	ctx = s.withOpenAIProfitControlGate(context.WithValue(ctx, ctxkey.Group, key.Group), key.GroupID)
	if !s.openAIAccountMatchesSchedulingGroup(ctx, account, key.GroupID) ||
		!isOpenAICompatibleAccountEligibleForRequest(ctx, &check, PlatformOpenAI, r.Model, false, intelligenceCapability(intelligence.Config{Protocol: r.Protocol})) || s.isOpenAIProxyStreamQuarantined(ctx, account) {
		return ctx, errIntelligencePlatformRequest
	}
	if delay, allowed := s.intelligenceAdmission(ctx, account, r.Model, recovery); !allowed || delay > 0 {
		return ctx, errIntelligencePlatformRequest
	}
	bound := &intelligencePlatformBound{receipt: r, account: account, token: token, probe: intelligenceProbeStream{retries: r.Retries}}
	req.Header.Del(IntelligenceRequestHeader)
	ctx = context.WithValue(ctx, intelligencePlatformBoundKey{}, bound)
	ctx = context.WithValue(ctx, intelligenceRecoveryContextKey{}, true)
	return context.WithValue(ctx, intelligenceStreamKey{}, &bound.probe), nil
}

// The runner already holds this exact account's concurrency slot. This is
// routing metadata only; the surrounding API handler still performs billing
// admission and its final profit check, then records the real forwarded usage.
func intelligencePlatformSelection(ctx context.Context, groupID *int64, excluded map[int64]struct{}) (*AccountSelectionResult, bool, error) {
	bound, _ := ctx.Value(intelligencePlatformBoundKey{}).(*intelligencePlatformBound)
	if bound == nil {
		return nil, false, nil
	}
	if groupID == nil || *groupID != bound.receipt.GroupID {
		return nil, true, ErrNoAvailableAccounts
	}
	if _, rejected := excluded[bound.account.ID]; rejected {
		return nil, true, ErrNoAvailableAccounts
	}
	return &AccountSelectionResult{Account: bound.account, Acquired: true}, true, nil
}

// Keep raw errors inside the current server request. Only a fixed diagnostic
// vocabulary and wait durations cross back to the runner through Redis.
func RecordIntelligencePlatformError(ctx context.Context, err error) {
	if bound, _ := ctx.Value(intelligencePlatformBoundKey{}).(*intelligencePlatformBound); bound != nil {
		bound.err = err
		bound.forwarded = true
	}
}

func (s *OpenAIGatewayService) CompleteIntelligencePlatformRequest(c *gin.Context) {
	bound, _ := c.Request.Context().Value(intelligencePlatformBoundKey{}).(*intelligencePlatformBound)
	if bound == nil {
		return
	}
	writer := &intelligenceRecoveryWriter{probe: bound.probe, status: c.Writer.Status(), header: c.Writer.Header()}
	var failure *UpstreamFailoverError
	errors.As(bound.err, &failure)
	// Client error projection may have replaced a real 429 with a generic 502.
	if failure != nil && !bound.probe.started {
		writer.status = http.StatusOK
	}
	decision := writer.attemptFailure(bound.err, failure)
	outcome := intelligencePlatformOutcome{}
	if !bound.forwarded {
		outcome = intelligencePlatformOutcome{Code: "fixed_account_admission_rejected", Stop: "platform_rejected"}
	} else if decision != nil {
		outcome = intelligencePlatformOutcome{Code: decision.code, Limit: decision.limit, Stop: decision.stop, Status: decision.status, Delay: decision.delay, Until: decision.until}
	}
	raw, _ := json.Marshal(outcome)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if cache, ok := s.cache.(IntelligenceRequestCache); ok {
		if err := cache.PutIntelligenceRequest(ctx, bound.token+":outcome", raw, time.Minute); err != nil {
			// Failure to persist diagnostics must not erase or repeat billed usage.
			return
		}
	}
}

func (s *OpenAIGatewayService) forwardIntelligencePlatformAttempt(ctx context.Context, writer *intelligenceRecoveryWriter, account *Account, platform *intelligencePlatform, path string, body []byte) (*OpenAIForwardResult, error) {
	cache, ok := s.cache.(IntelligenceRequestCache)
	if !ok || platform.probe == nil {
		return nil, &intelligence.SampleError{Code: "endpoint_unavailable"}
	}
	req, err := platform.probe.NewRequest(ctx, platform.config, path, body)
	if err != nil {
		return nil, err
	}
	token := uuid.NewString()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 15*time.Minute {
		deadline = time.Now().Add(15 * time.Minute)
	}
	if !time.Now().Before(deadline) {
		return nil, context.DeadlineExceeded
	}
	r := intelligencePlatformReceipt{KeyID: platform.config.APIKeyID, UserID: platform.config.UpdatedBy, GroupID: platform.config.GroupID,
		AccountID: account.ID, Model: platform.config.Model, Protocol: platform.config.Protocol, Path: path, BodyHash: intelligenceBodyHash(body),
		Generation: platform.generation, ExpiresAt: deadline, Retries: writer.probe.retries}
	raw, _ := json.Marshal(r)
	if err := cache.PutIntelligenceRequest(ctx, token, raw, time.Until(deadline)); err != nil {
		return nil, &intelligence.SampleError{Code: "endpoint_unavailable"}
	}
	req.Header.Set(IntelligenceRequestHeader, token)
	req.Header.Set("User-Agent", "Sub2API-Intelligence-Check/1.0")
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = cache.TakeIntelligenceRequest(clean, token)
	}()
	res, err := platform.probe.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A connection failure to our own API says nothing about the selected
		// supplier account. Preserve the setup error instead of degrading it.
		return nil, &intelligence.SampleError{Code: "endpoint_unavailable"}
	}
	defer res.Body.Close()
	for name, values := range res.Header {
		writer.header[name] = values
	}
	writer.WriteHeader(res.StatusCode)
	// The bounded writer retains only answer text. Reasoning/progress events
	// may exceed the answer limit over a long stream without consuming it.
	_, copyErr := io.Copy(writer, res.Body)
	result := &OpenAIForwardResult{}
	if id := strings.TrimSpace(res.Header.Get("X-Client-Request-ID")); intelligenceRequestID(id) != "" {
		writer.probe.requestID = "client:" + id
	}
	read, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	confirmed := false
	for attempts := 0; attempts < 5; attempts++ {
		raw, err := cache.TakeIntelligenceRequest(read, token+":outcome")
		var outcome intelligencePlatformOutcome
		if err == nil && json.Unmarshal(raw, &outcome) == nil {
			confirmed = true
			if outcome.Code != "" {
				writer.platformFailure = &intelligenceAttemptFailure{code: outcome.Code, limit: outcome.Limit, stop: outcome.Stop, status: outcome.Status, delay: outcome.Delay, until: outcome.Until}
			}
			break
		}
		if !waitIntelligenceDelay(read, time.Now().Add(25*time.Millisecond), time.Now().Add(50*time.Millisecond), time.Time{}) {
			break
		}
	}
	if !confirmed {
		// Older gateways cannot consume the routing receipt. Their ordinary
		// API call may be billed, but its answer cannot establish which pinned
		// account was tested. Stop without changing account protection.
		writer.platformFailure = &intelligenceAttemptFailure{code: "fixed_account_admission_rejected", stop: "platform_unconfirmed"}
	}
	if writer.platformFailure == nil && res.StatusCode >= 400 {
		// Auth, API-key quota and platform admission failures have no account
		// verdict. Only a failure reported by the bound gateway request may
		// affect account protection or spend the per-round upstream retry budget.
		writer.platformFailure = &intelligenceAttemptFailure{code: "fixed_account_admission_rejected", stop: "platform_rejected"}
	}
	return result, copyErr
}
