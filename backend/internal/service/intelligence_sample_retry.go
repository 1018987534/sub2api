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
		base = 5 * time.Second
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
func (s *OpenAIGatewayService) waitIntelligenceRetry(ctx context.Context, account *Account, model string, delay time.Duration, retryDeadline time.Time) bool {
	if ctx.Err() != nil || s.accountRepo == nil || delay <= 0 {
		return false
	}
	if d, ok := ctx.Deadline(); ok && (retryDeadline.IsZero() || d.Before(retryDeadline)) {
		retryDeadline = d
	}
	if !retryDeadline.IsZero() && time.Until(retryDeadline) <= delay {
		return false
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	}
	current, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil || current == nil || current.ID != account.ID || current.Platform != account.Platform ||
		current.GetExtraString(intelligencePauseUntilKey) != account.GetExtraString(intelligencePauseUntilKey) ||
		s.isOpenAIAccountRuntimeBlocked(current) {
		return false
	}
	check := *current
	if intelligenceIsolationActive(account, time.Now()) && strings.HasPrefix(check.TempUnschedulableReason, "intelligence:") {
		check.TempUnschedulableUntil = nil // same exception as the recovery admission check
	}
	return check.IsSchedulableForModelWithContext(ctx, model) && ctx.Err() == nil && (retryDeadline.IsZero() || time.Now().Before(retryDeadline))
}
