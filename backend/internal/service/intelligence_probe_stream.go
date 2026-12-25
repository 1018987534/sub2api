package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

// Only the internal tool-free Responses request installs this observer. It sees
// the original frames before client sanitization. No payload survives the call.
type intelligenceStreamKey struct{}
type intelligenceProbeStream struct {
	started     bool
	buffered    bool
	transport   string
	requestID   string
	retries     int
	code, limit string
	delay       time.Duration
	terminal    bool
}

func startIntelligenceStream(c *gin.Context, h http.Header) *intelligenceProbeStream {
	if c == nil || c.Request == nil {
		return nil
	}
	p, _ := c.Request.Context().Value(intelligenceStreamKey{}).(*intelligenceProbeStream)
	if p != nil {
		// Forward may itself reconnect before any output. Keep only the last stream.
		*p = intelligenceProbeStream{started: true, retries: p.retries}
		p.requestID = intelligenceRequestID(h.Get("x-request-id"))
	}
	return p
}

// Only token-shaped IDs belong in administrator history. Never log the raw header.
func intelligenceRequestID(id string) string {
	id = strings.TrimSpace(id)
	if id != sanitizeHeaderOverrideRequestID(id) || strings.HasPrefix(strings.ToLower(id), "sk-") {
		return ""
	}
	return id
}

func intelligenceAttemptTrace(id *string) string {
	if *id == "" {
		*id = "probe:" + uuid.NewString()
	}
	sum := sha256.Sum256([]byte(*id))
	return hex.EncodeToString(sum[:12])
}

func (p *intelligenceProbeStream) observe(kind string, data []byte, h http.Header) {
	if p == nil || p.terminal {
		return
	}
	// [DONE] without a preceding completed response carries no usable answer.
	if len(data) <= 16 && strings.TrimSpace(string(data)) == "[DONE]" {
		p.interrupted(nil, h)
		return
	}
	switch kind {
	case "response.completed", "response.done", "response.incomplete", "response.cancelled", "response.canceled":
		p.terminal = true
		p.code, p.delay = "", 0
	case "response.refusal.delta", "response.refusal.done":
		p.terminal = true
		p.code, p.delay = "stream_rejected", 0
	case "response.content_part.added", "response.content_part.done":
		if gjson.GetBytes(data, "part.type").String() == "refusal" {
			p.terminal = true
			p.code, p.delay = "stream_rejected", 0
		}
	case "response.output_item.added", "response.output_item.done":
		// Internal questions never request tools. Do not retry an unexpected action.
		if gjson.GetBytes(data, "item.content.#(type==\"refusal\")").Exists() {
			p.terminal, p.code, p.delay = true, "stream_rejected", 0
		} else if k := gjson.GetBytes(data, "item.type").String(); k != "" && k != "message" && k != "reasoning" {
			p.terminal = true
			p.code, p.delay = "stream_failed", 0
		}
	case "response.failed", "error":
		p.terminal = kind == "response.failed"
		code, status := intelligenceStreamFailure(data)
		// An explicit denial on either frame takes precedence over a later generic error.
		if p.code != "" && p.delay == 0 && p.code != "stream_failed" {
			return
		}
		if code == "stream_failed" && p.code != "" {
			return
		}
		previous := p.delay
		p.code, p.limit, p.delay = code, "", 0
		if status != 0 {
			p.temporary(status, h, data)
			if p.delay > 0 && previous > p.delay {
				p.delay = previous
			}
		}
	}
}

// An HTTP 200 stream with an error frame is not automatically a 502. Require
// positive evidence that retrying this exact synthetic question can help.
func intelligenceStreamFailure(data []byte) (string, int) {
	if !gjson.ValidBytes(data) {
		return "stream_failed", 0
	}
	msg := extractOpenAISSEErrorMessage(data)
	if inferencePolicyRefusal(http.StatusOK, data) || IsOpenAISilentRefusalErrorBody(data) ||
		isOpenAIUpstreamAccessStateError(msg, data) || openAIStreamCredentialAuthFailure(data) {
		return "stream_rejected", 0
	}
	typ, code, _ := extractOpenAISSETerminalErrorFields(nil, data)
	for _, value := range []string{strings.ToLower(typ), strings.ToLower(code)} {
		switch value {
		case "content_filter", "content_policy_violation", "refusal", "safety_violation", "quota", "moderation_blocked":
			return "stream_rejected", 0
		}
		if isOpenAIStreamDeterministicClientErrorCode(value) {
			return "stream_invalid_request", 0
		}
		if isOpenAIStreamNonClientProviderCode(value) && value != "rate_limit_exceeded" && value != "rate_limit_error" {
			return "stream_rejected", 0
		}
	}
	if isOpenAIStreamDeterministicClientError(data, msg) || isOpenAIContextWindowError(msg, data) {
		return "stream_invalid_request", 0
	}
	if isInferenceStreamRejection(data) || IsOpenAIAccountRequestRejection(http.StatusBadRequest, data) {
		return "stream_rejected", 0
	}
	semantic := openAIStreamFailedEventSemanticStatus(data, msg)
	explicit := openAIStreamUpstreamErrorStatus(data)
	if semantic == http.StatusUnauthorized || semantic == http.StatusForbidden ||
		(explicit >= 400 && explicit < 500 && !intelligenceTransientResponse(explicit, data)) ||
		!openAIStreamFailedEventShouldFailover(data, msg) {
		return "stream_rejected", 0
	}
	if semantic == 429 || explicit == 429 {
		return "stream_limited", 429
	}
	if openAIStreamTransportFailure(data) {
		return "stream_interrupted", 502
	}
	if intelligenceTransientResponse(explicit, data) {
		return "stream_temporary", http.StatusServiceUnavailable
	}
	if explicit != 0 {
		return "stream_failed", 0
	}
	// Some streams only provide a typed error, without a numeric status.
	if isOpenAIUpstreamCapacityShedEvent(data) || openAIStreamStructuredServerFailure(data) ||
		isOpenAIStreamGenericServerCodeOrType(strings.ToLower(code)) || isOpenAIStreamGenericServerCodeOrType(strings.ToLower(typ)) ||
		isOpenAITransientProcessingError(http.StatusBadRequest, msg, data) {
		return "stream_temporary", 503
	}
	return "stream_failed", 0
}

func (p *intelligenceProbeStream) temporary(status int, h http.Header, data []byte) {
	// This status selects a backoff, never a purported HTTP response in history.
	f := &UpstreamFailoverError{StatusCode: status, ResponseHeaders: h, ResponseBody: data}
	p.limit = intelligenceLimitReason(f)
	p.delay = intelligenceRetryDelay(f, p.retries)
}

// Called only by the upstream reader on an established stream. A dial error,
// policy failure, malformed frame or local cancellation does not qualify.
func (p *intelligenceProbeStream) interrupted(err error, h http.Header) {
	if p == nil || p.terminal || p.code != "" || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if err != nil {
		var netErr net.Error
		code, _ := classifyOpenAIUpstreamStreamReadError(err)
		if !intelligenceConnectionClosed(err) && !(errors.As(err, &netErr) && netErr.Timeout()) &&
			code != OpenAIUpstreamHTTP2StreamErrorCode && code != OpenAIUpstreamStreamTruncatedCode {
			return
		}
	}
	p.code = "stream_interrupted"
	p.temporary(http.StatusBadGateway, h, nil)
}

// A stream classification never overrides an account veto or a longer cooldown.
func (p *intelligenceProbeStream) retryWindow(f *UpstreamFailoverError) (time.Duration, time.Time) {
	if f == nil || p.delay <= 0 {
		return p.delay, time.Time{}
	}
	if intelligenceRetryBlocked(f, p.retries) {
		return 0, time.Time{}
	}
	return slices.Max([]time.Duration{p.delay, f.SameAccountRetryDelay, f.UpstreamRetryAfter}), f.SameAccountRetryDeadline
}
