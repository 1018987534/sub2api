package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

// Health is independent of latency and intelligence. Open circuits admit only
// leased internal inference probes, rather than reopening on a timer alone.
type InferenceHealthKey struct {
	AccountID int64  `json:"account_id"`
	Model     string `json:"model"`
	Protocol  string `json:"protocol"`
}

type InferenceHealthState struct {
	InferenceHealthKey
	FailureStreak     int       `json:"failure_streak"`
	StatusCode        int       `json:"status_code"`
	Open              bool      `json:"open"`
	BlockUntil        time.Time `json:"block_until"`
	NextProbeAt       time.Time `json:"next_probe_at"`
	LastFailureAt     time.Time `json:"last_failure_at"`
	LastSuccessAt     time.Time `json:"last_success_at"`
	Generation        string    `json:"generation"`
	LeaseToken        string    `json:"-"`
	RecoverySuccesses int       `json:"recovery_successes"`
}

func (h InferenceHealthState) Blocks(now time.Time) bool { return h.Open || h.BlockUntil.After(now) }

// Optional extension of the existing shared scheduling cache; no DB migration.
type InferenceHealthStore interface {
	RecordInferenceFailure(context.Context, InferenceHealthKey, string, int, time.Duration) (InferenceHealthState, error)
	RecordInferenceSuccess(context.Context, InferenceHealthKey) error
	GetInferenceHealth(context.Context, []int64) (map[int64][]InferenceHealthState, error)
	ClaimInferenceHealthProbes(context.Context, int, time.Duration) ([]InferenceHealthState, error)
	CompleteInferenceHealthProbe(context.Context, InferenceHealthState, string) (InferenceHealthState, error)
}

type inferenceHealthContextKey struct{}
type inferenceHealthProbeContextKey struct{}

const inferenceBridgeModelKey = "inference_health_bridge_model"

func (s *RateLimitService) inferenceHealthStore() InferenceHealthStore {
	if s == nil {
		return nil
	}
	store, _ := s.firstTokenLatencyStatsCache.(InferenceHealthStore)
	return store
}

func (s *OpenAIGatewayService) inferenceHealthStore() InferenceHealthStore {
	if s == nil {
		return nil
	}
	return s.rateLimitService.inferenceHealthStore()
}

func inferenceProtocol(account *Account, requested string) string {
	if shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
		return "chat_completions"
	}
	if account != nil && account.GetExtraString("openai_responses_mode") == "force_responses" {
		return "responses"
	}
	if strings.Contains(strings.ToLower(requested), "chat") {
		return "chat_completions"
	}
	if strings.Contains(strings.ToLower(requested), "messages") {
		return "messages"
	}
	return "responses"
}

func (s *OpenAIGatewayService) withInferenceHealthSnapshot(ctx context.Context, accounts []Account) context.Context {
	store := s.inferenceHealthStore()
	if store == nil {
		return ctx
	}
	ids := make([]int64, 0, len(accounts))
	for i := range accounts {
		if isFirstTokenPriorityAccount(&accounts[i]) {
			ids = append(ids, accounts[i].ID)
		}
	}
	if len(ids) == 0 {
		return ctx
	}
	readCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	states, err := store.GetInferenceHealth(readCtx, ids)
	if err != nil {
		slog.Warn("inference_health_read_failed", "error", err)
		return ctx
	}
	return context.WithValue(ctx, inferenceHealthContextKey{}, states)
}

func (s *OpenAIGatewayService) inferenceHealthBlocked(ctx context.Context, account *Account, req OpenAIAccountScheduleRequest) bool {
	if !isFirstTokenPriorityAccount(account) {
		return false
	}
	states, ok := ctx.Value(inferenceHealthContextKey{}).(map[int64][]InferenceHealthState)
	if !ok && s.inferenceHealthStore() != nil {
		ctx = s.withInferenceHealthSnapshot(ctx, []Account{*account})
		states, _ = ctx.Value(inferenceHealthContextKey{}).(map[int64][]InferenceHealthState)
	}
	model := canonicalOpenAIAccountSchedulingModel(account, req.RequestedModel)
	if req.RequiredCapability == OpenAIEndpointCapabilityChatCompletions {
		// Chat/Messages bridge to Responses, but unlike raw passthrough they
		// apply the account alias. Don't look up a circuit for the raw alias.
		model = normalizeOpenAIModelForUpstream(account, resolveOpenAIForwardModel(account, req.RequestedModel, ""))
	}
	model = strings.ToLower(model)
	protocol := inferenceProtocol(account, string(req.RequiredCapability))
	if openAIInferenceModelNotListed(account, model, protocol, time.Now()) {
		return false // Inapplicable is a capability veto, never a healthy recovery.
	}
	for _, state := range states[account.ID] {
		if state.Model == model && state.Protocol == protocol && state.Blocks(time.Now()) {
			return true
		}
	}
	return false
}

// The forwarding boundary attributes failures to the real attempted account.
// A server-generated Gin request ID deduplicates the same request's retries.
func requestedInferenceModel(body []byte) string { return gjson.GetBytes(body, "model").String() }

func (s *OpenAIGatewayService) observeInferenceHealth(ctx context.Context, c *gin.Context, account *Account, model string, protocol string, result *OpenAIForwardResult, forwardErr error) {
	if s == nil || !isFirstTokenPriorityAccount(account) || ctx.Value(inferenceHealthProbeContextKey{}) == true {
		return
	}
	store := s.inferenceHealthStore()
	if store == nil {
		return
	}
	if model == "" {
		return
	}
	upstreamModel := canonicalOpenAIAccountSchedulingModel(account, model)
	if protocol == "responses" && isOpenAIResponsesCompactPath(c) {
		upstreamModel = resolveOpenAIAccountUpstreamModelForRequest(account, model, true)
	}
	if c != nil && protocol != "responses" {
		if sent := c.GetString(inferenceBridgeModelKey); sent != "" {
			upstreamModel = sent
		}
	}
	key := InferenceHealthKey{AccountID: account.ID, Model: strings.ToLower(upstreamModel), Protocol: inferenceProtocol(account, protocol)}
	if len(key.Model) > 512 {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 300*time.Millisecond)
	defer cancel()
	if forwardErr == nil && result != nil && !result.ClientDisconnect {
		if err := store.RecordInferenceSuccess(writeCtx, key); err != nil {
			slog.Warn("inference_health_success_failed", "account_id", account.ID, "error", err)
		}
		return
	}
	status, _, eligible := classifyOpenAIInferenceHealthFailure(forwardErr)
	if !eligible {
		return
	}
	if openAIInferenceModelNotListed(account, key.Model, key.Protocol, time.Now()) {
		return
	}
	id := ""
	if c != nil {
		id = c.GetString("inference_health_request_id")
		if id == "" {
			id = uuid.NewString()
			c.Set("inference_health_request_id", id)
		}
	}
	if id == "" {
		id = uuid.NewString()
	}
	retryAfter := time.Duration(0)
	headers := http.Header(nil)
	if result != nil {
		headers = result.UpstreamHeaders
	}
	var failure *UpstreamFailoverError
	if errors.As(forwardErr, &failure) && failure.ResponseHeaders != nil {
		headers = failure.ResponseHeaders
	}
	if headers != nil {
		raw := headers.Get("Retry-After")
		if seconds, err := strconv.Atoi(raw); err == nil {
			if seconds > 300 {
				seconds = 300
			}
			retryAfter = time.Duration(seconds) * time.Second
		} else if at, err := http.ParseTime(raw); err == nil {
			retryAfter = time.Until(at)
		}
	}
	state, err := store.RecordInferenceFailure(writeCtx, key, id, status, retryAfter)
	if err != nil {
		slog.Warn("inference_health_failure_failed", "account_id", account.ID, "error", err)
		return
	}
	if state.Open {
		slog.Warn("inference_health_open", "account_id", account.ID, "model", key.Model, "protocol", key.Protocol, "failure_streak", state.FailureStreak, "next_probe_at", state.NextProbeAt)
	}
}

func classifyOpenAIInferenceHealthFailure(err error) (int, []byte, bool) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 0, nil, false
	}
	var failure *UpstreamFailoverError
	if !errors.As(err, &failure) {
		return 0, nil, false
	}
	if failure.IsCredentialFailure() || failure.RequestScopedTransient || failure.RetryableOnSameAccount || failure.Scope == GatewayFailureScopeRequest {
		return failure.StatusCode, failure.ResponseBody, false
	}
	return failure.StatusCode, failure.ResponseBody, shouldCooldownOpenAITransientUpstreamError(failure.StatusCode, failure.ResponseBody) && failure.StatusCode >= 500
}
