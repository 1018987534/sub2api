package service

import (
	"context"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	// All three questions share this budget in both group and recovery probes.
	intelligenceRoundRetries      = 10
	intelligenceAdmissionInterval = 5 * time.Second
	intelligenceMaxRetryWait      = time.Minute
)

// Persist a small fixed vocabulary only. Raw replies and headers may include
// account identifiers or other private details.
func intelligenceLimitReason(f *UpstreamFailoverError) string {
	if f.StatusCode != http.StatusTooManyRequests {
		return ""
	}
	if kind, _ := classifyOpenAIOAuth429(f.ResponseHeaders, f.ResponseBody); kind != openAIOAuth429Transient {
		return "quota_window"
	}
	for _, key := range []string{"error.code", "error.type", "code", "type"} {
		switch strings.ToLower(gjson.GetBytes(f.ResponseBody, key).String()) {
		case "insufficient_quota", "quota_exceeded", "billing_hard_limit_reached", "usage_limit_reached":
			return "quota_window"
		}
	}
	message := strings.ToLower(string(f.ResponseBody))
	if strings.Contains(message, "too many pending") || strings.Contains(message, "待处理请求过多") || strings.Contains(message, "待处理的请求过多") {
		return "pending_requests"
	}
	if strings.Contains(message, "too many concurrent") || strings.Contains(message, "concurrency_limit") || strings.Contains(message, "并发超限") {
		return "concurrency"
	}
	return ""
}

// A zero delay stops this sample. A raw failed frame cannot authorize a
// retry. The private probe observer first classifies each stream failure.
func intelligenceRetryDelay(f *UpstreamFailoverError, retries int) time.Duration {
	if f == nil || f.StreamFailedFrame != nil || retries >= intelligenceRoundRetries || intelligenceRetryBlocked(f, retries) {
		return 0
	}
	base := time.Second
	switch f.StatusCode {
	case http.StatusTooManyRequests:
		if disposition, _ := classifyOpenAIOAuth429(f.ResponseHeaders, f.ResponseBody); disposition != openAIOAuth429Transient {
			return 0
		}
		// Do not race normal traffic at the five-second fallback reset boundary.
		base = 10 * time.Second
	case http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	if IsOpenAISilentRefusalErrorBody(f.ResponseBody) || IsOpenAIAccountRequestRejection(f.StatusCode, f.ResponseBody) ||
		isOpenAIUpstreamModelCapabilityFailure(f.StatusCode, f.ResponseBody) {
		return 0
	}
	for _, key := range []string{"error.code", "error.type", "code", "type"} {
		switch strings.ToLower(gjson.GetBytes(f.ResponseBody, key).String()) {
		case "insufficient_quota", "quota_exceeded", "billing_hard_limit_reached", "usage_limit_reached", "invalid_api_key", "permission_denied":
			return 0
		}
	}
	hint, ok := parseUpstreamRetryAfterDelay(f.ResponseHeaders, f.ResponseBody)
	if ok && hint <= 0 { // Overflowing wait hints must never shorten the wait.
		return 0
	}
	// Cap our own backoff, never a server hint. Otherwise the fourth 429
	// would exceed one minute and terminate recovery before its retry limit.
	backoff := slices.Min([]time.Duration{base << retries, intelligenceMaxRetryWait})
	delay := slices.Max([]time.Duration{backoff, hint, f.UpstreamRetryAfter, f.SameAccountRetryDelay})
	if delay > intelligenceMaxRetryWait {
		return 0 // Never truncate a longer requested cooldown.
	}
	if delay < intelligenceMaxRetryWait-250*time.Millisecond {
		delay += rand.N(250 * time.Millisecond)
	}
	return delay
}

// Check a copy so that waiting never clears an actual scheduling block. The
// legacy intelligence pause is the only block an isolated account can bypass.
func (s *OpenAIGatewayService) intelligenceAdmission(ctx context.Context, account *Account, model string, isolated bool) (time.Duration, bool) {
	check := *account
	if isolated {
		if !intelligenceIsolationActive(account, time.Now()) {
			return 0, false
		}
		if strings.HasPrefix(check.TempUnschedulableReason, "intelligence:") {
			check.TempUnschedulableUntil = nil
		}
	}
	reset := s.peekOpenAIAccountRuntimeBlock(account).until
	if check.RateLimitResetAt != nil && check.RateLimitResetAt.After(reset) {
		reset = *check.RateLimitResetAt
	}
	check.RateLimitResetAt = nil
	if !check.IsSchedulable() {
		return 0, false
	}
	remaining := slices.Max([]time.Duration{time.Until(reset), check.GetRateLimitRemainingTimeWithContext(ctx, model)})
	if remaining > 0 {
		return remaining + 250*time.Millisecond, true
	}
	return 0, check.IsSchedulableForModelWithContext(ctx, model)
}

// Before the first request, short waits for capacity do not spend model calls.
func waitIntelligenceAdmission(ctx context.Context, waits int, delay time.Duration, limit time.Time) bool {
	deadline, _ := ctx.Deadline()
	return waits < intelligenceRoundRetries && waitIntelligenceDelay(ctx, time.Now().Add(delay), limit, deadline)
}

func waitIntelligenceDelay(ctx context.Context, wake, limit, deadline time.Time) bool {
	if wake.After(limit) || (!deadline.IsZero() && !wake.Before(deadline)) {
		return false
	}
	timer := time.NewTimer(time.Until(wake))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil && (deadline.IsZero() || time.Now().Before(deadline))
	}
}

// Keep the original slot. A concurrent request can extend the cooldown while
// we sleep. Recheck the account without counting another HTTP retry.
func (s *OpenAIGatewayService) waitIntelligenceRetry(ctx context.Context, account *Account, model string, delay time.Duration, retryDeadline time.Time) time.Duration {
	if ctx.Err() != nil || s.accountRepo == nil || delay <= 0 || delay > intelligenceMaxRetryWait {
		return 0
	}
	if d, ok := ctx.Deadline(); ok && (retryDeadline.IsZero() || d.Before(retryDeadline)) {
		retryDeadline = d
	}
	start := time.Now()
	isolated := intelligenceIsolationActive(account, start)
	generation := account.GetExtraString(intelligencePauseUntilKey)
	limit := start.Add(intelligenceMaxRetryWait)
	wake := start.Add(delay)
	for {
		if !waitIntelligenceDelay(ctx, wake, limit, retryDeadline) {
			return 0
		}
		current, err := s.accountRepo.GetByID(ctx, account.ID)
		if err != nil || current == nil || current.ID != account.ID || current.Platform != account.Platform ||
			current.GetExtraString(intelligencePauseUntilKey) != generation || ctx.Err() != nil ||
			(!retryDeadline.IsZero() && !time.Now().Before(retryDeadline)) {
			return 0
		}
		remaining, ok := s.intelligenceAdmission(ctx, current, model, isolated)
		if !ok {
			return 0
		}
		if remaining == 0 {
			return time.Since(start)
		}
		wake = time.Now().Add(remaining)
	}
}

func intelligenceRetryBlocked(f *UpstreamFailoverError, retries int) bool {
	return f.transportOutcomeUnknown || f.Stage == GatewayFailureStageAccountAuth || f.Stage == GatewayFailureStageRequestCompatibility ||
		f.NextAccountAction == NextAccountStop || f.BoundUpstreamPassthrough || f.IsOpenAIRequestBodyTooLarge() ||
		(f.SameAccountRetryMax > 0 && retries >= f.SameAccountRetryMax) || (f.RequestScopedTransient && !f.RetryableOnSameAccount)
}
