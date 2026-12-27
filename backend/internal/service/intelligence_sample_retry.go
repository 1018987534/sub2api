package service

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"syscall"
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

// A tag is installed only for the duration of one internal attempt. Neither
// the original error (which may include a URL) nor request data is retained.
func intelligenceTransportKind(err error, class upstreamTransportErrorClass) string {
	var plugin *PluginTransportError
	var dns *net.DNSError
	var ne net.Error
	switch {
	case errors.As(err, &plugin), class == upstreamTransportProxyAuth:
		return "transport_rejected"
	case class == upstreamTransportReachability:
		return "unreachable"
	case errors.As(err, &dns) && dns.IsTemporary:
		return "dns_temporary"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, syscall.ETIMEDOUT), errors.As(err, &ne) && ne.Timeout():
		return "network_timeout"
	case intelligenceConnectionClosed(err):
		return "connection_reset"
	}
	// TLS verification, local preparation and unknown errors are not evidence
	// of a temporary outage. Do not retry by matching arbitrary error text.
	return "transport_unclassified"
}

// This private, tool-free request also tolerates a closed connection during
// the handshake. The ordinary gateway deliberately excludes dial errors.
func intelligenceConnectionClosed(err error) bool {
	if isOpenAIUpstreamConnectionResetError(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ENETRESET) {
		return true
	}
	// These net/http errors are unexported. Match whole reasons, never a URL.
	for ; err != nil; err = errors.Unwrap(err) {
		switch err.Error() {
		case "http: server closed idle connection", "http2: client conn is closed", "http2: client conn not usable",
			"http2: Transport received Server's graceful shutdown GOAWAY":
			return true
		}
	}
	return false
}

func intelligenceTransientHTTP(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		520, 521, 522, 523, 524, 529:
		return true
	}
	return false
}

// A few services report temporary overload as HTTP 400. Only the specific
// server/processing signals recognized by the gateway qualify, never a bare 400.
func intelligenceTransientResponse(status int, body []byte) bool {
	return intelligenceTransientHTTP(status) || (status == http.StatusBadRequest && isOpenAITransientProcessingError(status, "", body))
}

// A zero delay stops this sample. A raw failed frame cannot authorize a
// retry. The private probe observer first classifies each stream failure.
func intelligenceRetryDelay(f *UpstreamFailoverError, retries int) time.Duration {
	if f == nil || !intelligenceTransientResponse(f.StatusCode, f.ResponseBody) || f.StreamFailedFrame != nil || retries >= intelligenceRoundRetries || intelligenceRetryBlocked(f, retries) {
		return 0
	}
	base := time.Second
	if f.StatusCode == http.StatusTooManyRequests {
		if disposition, _ := classifyOpenAIOAuth429(f.ResponseHeaders, f.ResponseBody); disposition != openAIOAuth429Transient {
			return 0
		}
		// Do not race normal traffic at the five-second fallback reset boundary.
		base = 10 * time.Second
	}
	if inferencePolicyRefusal(f.StatusCode, f.ResponseBody) || IsOpenAISilentRefusalErrorBody(f.ResponseBody) || IsOpenAIAccountRequestRejection(f.StatusCode, f.ResponseBody) ||
		isOpenAIContextWindowError("", f.ResponseBody) ||
		isOpenAIUpstreamModelCapabilityFailure(f.StatusCode, f.ResponseBody) {
		return 0
	}
	for _, key := range []string{"error.code", "error.type", "code", "type", "response.error.code", "response.error.type"} {
		value := strings.ToLower(gjson.GetBytes(f.ResponseBody, key).String())
		if isOpenAIStreamDeterministicClientErrorCode(value) {
			return 0
		}
		switch value {
		case "insufficient_quota", "quota_exceeded", "billing_hard_limit_reached", "usage_limit_reached", "invalid_api_key", "permission_denied", "content_filter", "refusal":
			return 0
		}
	}
	hint, ok := parseUpstreamRetryAfterDelay(f.ResponseHeaders, f.ResponseBody)
	if ok && hint <= 0 { // Overflowing wait hints must never shorten the wait.
		return 0
	}
	return intelligenceBackoff(base, retries, slices.Max([]time.Duration{hint, f.UpstreamRetryAfter, f.SameAccountRetryDelay}))
}

func intelligenceBackoff(base time.Duration, retries int, hint time.Duration) time.Duration {
	// Cap our own backoff, never a server hint. Otherwise the fourth 429
	// would exceed one minute and terminate recovery before its retry limit.
	backoff := slices.Min([]time.Duration{base << retries, intelligenceMaxRetryWait})
	delay := slices.Max([]time.Duration{backoff, hint})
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
	// A brief transport outage or overload may self-clear while we wait.
	// Only the copy is inspected without those timers. Re-read before sending.
	if check.TempUnschedulableUntil != nil && strings.HasPrefix(check.TempUnschedulableReason, "upstream transport error (proxy/network):") {
		if check.TempUnschedulableUntil.After(reset) {
			reset = *check.TempUnschedulableUntil
		}
		check.TempUnschedulableUntil = nil
	}
	if check.OverloadUntil != nil {
		if check.OverloadUntil.After(reset) {
			reset = *check.OverloadUntil
		}
		check.OverloadUntil = nil
	}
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
func (s *OpenAIGatewayService) waitIntelligenceRetry(ctx context.Context, account *Account, model string, delay time.Duration, retryDeadline time.Time) (time.Duration, string) {
	if ctx.Err() != nil {
		return 0, "cancelled"
	}
	if s.accountRepo == nil {
		return 0, "account_unavailable"
	}
	if delay <= 0 {
		return 0, "not_retryable"
	}
	if delay > intelligenceMaxRetryWait {
		return 0, "cooldown"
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
		if wake.After(limit) {
			return 0, "cooldown"
		}
		if !waitIntelligenceDelay(ctx, wake, limit, retryDeadline) {
			if ctx.Err() == context.Canceled {
				return 0, "cancelled"
			}
			return 0, "deadline"
		}
		current, err := s.accountRepo.GetByID(ctx, account.ID)
		if ctx.Err() == context.Canceled {
			return 0, "cancelled"
		}
		if ctx.Err() != nil || (!retryDeadline.IsZero() && !time.Now().Before(retryDeadline)) {
			return 0, "deadline"
		}
		if err != nil || current == nil {
			return 0, "account_unavailable"
		}
		if current.ID != account.ID || current.Platform != account.Platform || current.GetExtraString(intelligencePauseUntilKey) != generation || intelligenceIsolationActive(current, time.Now()) != isolated {
			return 0, "account_changed"
		}
		remaining, ok := s.intelligenceAdmission(ctx, current, model, isolated)
		if !ok {
			return 0, "account_changed"
		}
		if remaining == 0 {
			return time.Since(start), ""
		}
		wake = time.Now().Add(remaining)
	}
}

func intelligenceRetryBlocked(f *UpstreamFailoverError, retries int) bool {
	return f.transportOutcomeUnknown || intelligenceAccountRetryBlocked(f, retries)
}

func intelligenceAccountRetryBlocked(f *UpstreamFailoverError, retries int) bool {
	return f.Stage == GatewayFailureStageAccountAuth || f.Stage == GatewayFailureStageRequestCompatibility ||
		f.NextAccountAction == NextAccountStop || f.BoundUpstreamPassthrough || f.IsOpenAIRequestBodyTooLarge() ||
		(f.SameAccountRetryMax > 0 && retries >= f.SameAccountRetryMax) || (f.RequestScopedTransient && !f.RetryableOnSameAccount)
}

// All failure classes use the same per-round counter and account recheck. A
// nil decision permits parsing the response; it does not imply a valid score.
type intelligenceAttemptFailure struct {
	code, limit, stop string
	status            int
	delay             time.Duration
	until             time.Time
}

func (w *intelligenceRecoveryWriter) attemptFailure(err error, f *UpstreamFailoverError) *intelligenceAttemptFailure {
	if w.platformFailure != nil {
		return w.platformFailure
	}
	p := &w.probe
	beforeOutput := !w.outputStarted && (w.status == 0 || w.status == http.StatusOK)
	if f != nil && (p.transport != "" || f.transportOutcomeUnknown) {
		d := &intelligenceAttemptFailure{code: "network_error", stop: "unconfirmed_transport"}
		// A new, independent synthetic question may consume another call. Never
		// relax outcome tracking for client requests, buffered reads or plugins.
		if beforeOutput && !p.started && f.StreamFailedFrame == nil && !intelligenceAccountRetryBlocked(f, p.retries) {
			switch p.transport {
			case "network_timeout", "connection_reset", "dns_temporary", "unreachable":
				d.stop = ""
				d.delay = intelligenceBackoff(time.Second, p.retries, slices.Max([]time.Duration{f.SameAccountRetryDelay, f.UpstreamRetryAfter}))
				d.until = f.SameAccountRetryDeadline
			}
		}
		return d
	}
	if err == errIntelligenceStalled && !p.terminal && p.code == "" {
		code := "first_output_timeout"
		if w.textBytes > 0 {
			code = "partial_output_timeout"
		}
		return &intelligenceAttemptFailure{code: code, delay: time.Second}
	}
	// Parent cancellation and the round deadline have already been handled.
	// A shorter deadline in the stream reader is a per-attempt timeout.
	if p.started && !p.terminal && p.code == "" && errors.Is(err, context.DeadlineExceeded) {
		p.interrupted(nil, w.header)
	}
	if p.code != "" && (err != nil || !p.terminal) {
		delay, until := p.retryWindow(f)
		// The buffered adapters synthesize a local 502 for a missing terminal
		// frame. Only an observed interruption can override that translation.
		missingEnd := p.buffered && p.code == "stream_interrupted" && w.status == http.StatusBadGateway
		if (w.status >= 400 && !missingEnd) || errors.Is(err, context.Canceled) {
			delay = 0
		}
		return &intelligenceAttemptFailure{code: p.code, limit: p.limit, delay: delay, until: until}
	}
	if f != nil && f.StatusCode >= 400 {
		d := &intelligenceAttemptFailure{code: "http_error", status: f.StatusCode, limit: intelligenceLimitReason(f), until: f.SameAccountRetryDeadline}
		if beforeOutput && !p.started && !p.terminal {
			d.delay = intelligenceRetryDelay(f, p.retries)
			if hint, ok := parseUpstreamRetryAfterDelay(f.ResponseHeaders, f.ResponseBody); ok && (hint <= 0 || hint > intelligenceMaxRetryWait) {
				d.stop = "cooldown"
			}
		}
		return d
	}
	if w.status >= 400 {
		return &intelligenceAttemptFailure{code: "http_error", status: w.status}
	}
	if err != nil || w.status < 200 || w.status >= 300 {
		return &intelligenceAttemptFailure{code: "request_failed"}
	}
	return nil
}
