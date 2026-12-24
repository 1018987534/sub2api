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
	intelligenceSampleRetries = 2
	intelligenceRoundRetries  = 3
	intelligenceMaxRetryWait  = time.Minute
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

// A zero delay stops this sample. Only explicit, temporary HTTP errors qualify.
// Never retry a refusal, a failed stream, or a permanent account/request error.
func intelligenceRetryDelay(f *UpstreamFailoverError, retries int) time.Duration {
	if f == nil || retries >= intelligenceSampleRetries || f.transportOutcomeUnknown ||
		f.StreamFailedFrame != nil || f.Stage == GatewayFailureStageAccountAuth || f.Stage == GatewayFailureStageRequestCompatibility ||
		f.NextAccountAction == NextAccountStop || f.BoundUpstreamPassthrough || f.IsOpenAIRequestBodyTooLarge() ||
		(f.SameAccountRetryMax > 0 && retries >= f.SameAccountRetryMax) || (f.RequestScopedTransient && !f.RetryableOnSameAccount) {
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
	delay := slices.Max([]time.Duration{base << retries, hint, f.UpstreamRetryAfter, f.SameAccountRetryDelay})
	if delay > intelligenceMaxRetryWait {
		return 0 // Never truncate a longer requested cooldown.
	}
	if delay < intelligenceMaxRetryWait-250*time.Millisecond {
		delay += rand.N(250 * time.Millisecond)
	}
	return delay
}

// The original slot stays acquired. Recheck account and model cooldowns after
// sleeping, including any installed by another request during the wait.
func (s *OpenAIGatewayService) waitIntelligenceRetry(ctx context.Context, account *Account, model string, delay time.Duration, retryDeadline time.Time) time.Duration {
	if ctx.Err() != nil || s.accountRepo == nil || delay <= 0 || delay > intelligenceMaxRetryWait {
		return 0
	}
	if d, ok := ctx.Deadline(); ok && (retryDeadline.IsZero() || d.Before(retryDeadline)) {
		retryDeadline = d
	}
	start := time.Now()
	maxWait := start.Add(intelligenceMaxRetryWait)
	wake := start.Add(delay)
	for {
		if wake.After(maxWait) || (!retryDeadline.IsZero() && !wake.Before(retryDeadline)) {
			return 0
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0
		case <-timer.C:
		}
		current, err := s.accountRepo.GetByID(ctx, account.ID)
		if err != nil || current == nil || current.ID != account.ID || current.Platform != account.Platform ||
			current.GetExtraString(intelligencePauseUntilKey) != account.GetExtraString(intelligencePauseUntilKey) ||
			ctx.Err() != nil || (!retryDeadline.IsZero() && !time.Now().Before(retryDeadline)) {
			return 0
		}
		check := *current
		if intelligenceIsolationActive(account, time.Now()) && strings.HasPrefix(check.TempUnschedulableReason, "intelligence:") {
			check.TempUnschedulableUntil = nil
		}
		// Another request may extend the short rate-limit window during our wait.
		// Wait for that real reset, without sending or spending another attempt.
		// Other admission failures (disabled, expired, non-rate cooldowns) stop here.
		reset := s.peekOpenAIAccountRuntimeBlock(current).until
		if check.RateLimitResetAt != nil && check.RateLimitResetAt.After(reset) {
			reset = *check.RateLimitResetAt
		}
		check.RateLimitResetAt = nil
		if !check.IsSchedulable() {
			return 0
		}
		remaining := slices.Max([]time.Duration{time.Until(reset), check.GetRateLimitRemainingTimeWithContext(ctx, model)})
		if remaining <= 0 {
			if !check.IsSchedulableForModelWithContext(ctx, model) {
				return 0
			}
			return time.Since(start)
		}
		if remaining >= intelligenceMaxRetryWait {
			return 0
		}
		delay = remaining + 250*time.Millisecond
		wake = time.Now().Add(delay)
	}
}
