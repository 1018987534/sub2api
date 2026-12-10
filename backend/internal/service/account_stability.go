package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

type AccountStabilityOutcome string

const (
	AccountStabilitySuccess  AccountStabilityOutcome = "success"
	AccountStabilityFailure  AccountStabilityOutcome = "failure"
	AccountStabilityExcluded AccountStabilityOutcome = "excluded"
)

type AccountStabilityCache interface {
	RecordAccountStability(context.Context, int64, string, AccountStabilityOutcome) error
	GetAccountStabilityBatch(context.Context, []int64) (map[int64]AccountStabilityStats, error)
}
type AccountStabilityStats struct {
	SuccessCount  int64
	FailureCount  int64
	ExcludedCount int64
	WindowHours   int
}

type accountStabilityWSError struct {
	accountID     int64
	turn          int
	status        int
	message       string
	compatibility bool
}

// The passthrough relay completes a turn before the downstream-write callback.
// Freeze only error-envelope evidence before completion; do not mark it visible.
func rememberAccountStabilityWSError(c *gin.Context, account *Account, payload []byte) {
	if c == nil || account == nil {
		return
	}
	event, _, _ := parseOpenAIWSEventEnvelope(payload)
	if event != "error" && event != "response.failed" {
		return
	}
	code, kind, message := parseOpenAIWSErrorEventFields(payload)
	if event == "response.failed" {
		code = strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String())
		kind = strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String())
		message = strings.TrimSpace(gjson.GetBytes(payload, "response.error.message").String())
	}
	status := openAIWSErrorHTTPStatusFromRaw(code, kind)
	for _, path := range []string{"response.error.status_code", "response.error.status", "error.status_code", "error.status", "status"} {
		if explicit := int(gjson.GetBytes(payload, path).Int()); explicit >= 400 && explicit < 600 {
			status = explicit
			break
		}
	}
	turn, _ := c.Get("account_stability_turn")
	number, _ := turn.(int)
	c.Set("account_stability_ws_error", accountStabilityWSError{account.ID, number, status, code + " " + kind + " " + message, accountStabilityModelIncompatible(payload)})
}

func (s AccountStabilityStats) Rate() *float64 {
	n := s.SuccessCount + s.FailureCount
	if n <= 0 {
		return nil
	}
	rate := float64(s.SuccessCount) / float64(n)
	return &rate
}
func (s AccountStabilityStats) Reliable() bool { return s.SuccessCount+s.FailureCount >= 20 }
func BeginAccountStabilityTurn(c *gin.Context, turn int) {
	if c != nil {
		c.Set("account_stability_turn", turn)
		c.Set("account_stability_event_start", 0)
		c.Set("account_stability_ws_error", nil)
		if raw, ok := c.Get(OpsUpstreamErrorsKey); ok {
			if events, valid := raw.([]*OpsUpstreamErrorEvent); valid {
				c.Set("account_stability_event_start", len(events))
			}
		}
	}
}

// Completion callbacks supply their actual turn even when the connection ends
// while waiting for a new client frame. Never correct a previous successful turn.
func FinishAccountStabilityTurn(c *gin.Context, turn int) {
	if c != nil {
		c.Set("account_stability_turn", turn)
	}
}

func accountStabilityClientError(err error) bool {
	var turn *openAIWSIngressTurnError
	if errors.As(err, &turn) {
		switch turn.stage {
		case "read_client", "write_client", "idle_timeout":
			return true
		}
	}
	return false
}

// Request incompatibility is excluded even when a relay wraps it in HTTP500.
func classifyAccountStability(status int, message string, transport bool) (AccountStabilityOutcome, string) {
	text := strings.ToLower(message)
	has := func(words ...string) bool { return channelMonitorV2ContainsAny(text, words...) }
	if transport {
		return AccountStabilityFailure, "upstream_transport"
	}
	if status == 408 || status == 429 {
		return AccountStabilityFailure, "upstream_capacity"
	}
	if has("overloaded", "temporarily unavailable", "service unavailable", "capacity_exhausted", "rate_limit_exceeded", "server_is_overloaded") {
		return AccountStabilityFailure, "upstream_capacity"
	}
	if openAIModelCapabilityMessage.MatchString(strings.TrimSpace(message)) && !openAIModelCapabilityTemporary.MatchString(message) {
		return AccountStabilityExcluded, "request_compatibility"
	}
	if has("unsupported_model", "model_not_found", "model_not_supported", "unsupported model", "model not supported", "does not support the requested model", "model is not supported", "model does not exist", "model not found", "模型不支持", "不支持该模型", "requires responses for tool calls", "only supports chat completions", "unsupported endpoint", "endpoint not supported", "unsupported parameter", "unsupported_value", "unsupported reasoning", "invalid reasoning", "previous_response_not_found", "invalid_encrypted_content") {
		return AccountStabilityExcluded, "request_compatibility"
	}
	if has("content_policy", "content policy", "safety policy", "moderation", "blocked keyword", "content_filter", "policy_violation") {
		return AccountStabilityExcluded, "content_policy"
	}
	if has("context_length_exceeded", "context length", "context window", "maximum prompt length", "too many tokens", "missing required parameter", "invalid parameter", "failed to deserialize") {
		return AccountStabilityExcluded, "request_input"
	}
	if status == 499 || has("context canceled", "client canceled", "client cancelled", "downstream write", "client disconnected") {
		return AccountStabilityExcluded, "client_cancelled"
	}
	if transport || status == 408 || status == 429 || status >= 500 || status == 401 || status == 403 || has("temporarily unavailable", "rate_limit", "rate limit", "overloaded", "upstream_http2_stream_error", "stream_read_error", "stream_truncated", "unexpected eof", "missing terminal", "connection reset", "connection refused", "timeout", "deadline exceeded", "insufficient_quota", "insufficient balance", "invalid api key") {
		return AccountStabilityFailure, "upstream_failure"
	}
	return AccountStabilityExcluded, "request_or_unattributed"
}

func (s *RateLimitService) accountStabilityStats(ctx context.Context, ids []int64) map[int64]AccountStabilityStats {
	if s == nil {
		return nil
	}
	cache, ok := s.firstTokenLatencyStatsCache.(AccountStabilityCache)
	if !ok {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	stats, err := cache.GetAccountStabilityBatch(readCtx, ids)
	if err != nil {
		logger.L().Warn("account.stability_read_failed", zap.Error(err))
		return nil
	}
	return stats
}

// An actual forwarding result, not HTTP status or billing, determines success.
func (s *OpenAIGatewayService) recordAccountStability(c *gin.Context, account *Account, result *OpenAIForwardResult, err error) {
	if s == nil || s.rateLimitService == nil || c == nil || c.Request == nil || account == nil || !account.IsOpenAI() {
		return
	}
	cache, ok := s.rateLimitService.firstTokenLatencyStatsCache.(AccountStabilityCache)
	if !ok {
		return
	}
	outcome := AccountStabilityExcluded
	status, message, transport := 0, "", false
	compatibility, inBandFailure, requestScoped := false, false, false
	if errors.Is(c.Request.Context().Err(), context.Canceled) || errors.Is(err, context.Canceled) || accountStabilityClientError(err) || (result != nil && result.ClientDisconnect) {
		message = "client canceled"
	} else if GetOpsCyberPolicy(c) != nil {
		message = "content policy"
	} else {
		var failover *UpstreamFailoverError
		if errors.As(err, &failover) {
			status, message = failover.StatusCode, accountStabilityErrorText(failover.ResponseBody)
			compatibility = accountStabilityModelIncompatible(failover.ResponseBody)
			transport = failover.ConnectionResetBeforeOutput || openAIStreamTransportFailure(failover.ResponseBody)
			if failover.Stage == GatewayFailureStageRequestCompatibility {
				compatibility = true
			}
		}
		var image *OpenAIImagesUpstreamError
		if errors.As(err, &image) {
			status, message = image.StatusCode, image.ErrorType+" "+image.Code+" "+image.Message
			compatibility = image.Code == "model_not_found" || image.Code == "model_not_supported" || image.Code == "unsupported_model"
		}
		if _, _, found := OpenAIUpstreamStreamReadErrorDetails(err); found {
			transport = true
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			transport = true
		}
		var network net.Error
		if errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) {
			transport = true
		}
		var turnErr *openAIWSIngressTurnError
		if errors.As(err, &turnErr) && (turnErr.stage == "read_upstream" || turnErr.stage == "write_upstream") {
			transport = true
		}
		if value, found := c.Get(OpsUpstreamErrorsKey); found {
			if events, valid := value.([]*OpsUpstreamErrorEvent); valid {
				floor, _ := c.Get("account_stability_event_start")
				start, _ := floor.(int)
				for i := len(events) - 1; i >= start; i-- {
					event := events[i]
					if event == nil || event.AccountID != account.ID {
						continue
					}
					status = event.UpstreamStatusCode
					message += " " + event.Message + " " + accountStabilityErrorText([]byte(event.UpstreamResponseBody))
					compatibility = compatibility || accountStabilityModelIncompatible([]byte(event.UpstreamResponseBody))
					if event.Kind == openAIStreamFailedAfterOutputKind && status < 400 {
						status = 502
					}
					inBandFailure = true
					transport = transport || openAIStreamTransportFailure([]byte(event.UpstreamResponseBody))
					break
				}
			}
		}
		turn, _ := c.Get("account_stability_turn")
		turnNumber, _ := turn.(int)
		if value, ok := c.Get("account_stability_ws_error"); ok {
			if ws, ok := value.(accountStabilityWSError); ok && ws.accountID == account.ID && ws.turn == turnNumber {
				inBandFailure, status, message, compatibility = true, ws.status, ws.message, ws.compatibility
			}
		}
		for _, streamErr := range GetOpsStreamErrors(c) {
			if streamErr.Turn != turnNumber || (streamErr.AccountID != account.ID && !streamErr.RequestScoped) {
				continue
			}
			inBandFailure = true
			status = streamErr.IntendedStatus
			if status < 400 && !streamErr.RequestScoped {
				status = 502
			}
			message = streamErr.ErrType + " " + streamErr.Code + " " + streamErr.Message
			if streamErr.RequestScoped {
				// Policy/input rejection must not inherit a prior account's outage.
				transport, compatibility = false, false
				requestScoped = true
			}
		}
		if err != nil && strings.TrimSpace(message) == "" {
			message = err.Error()
		}
		completed := result != nil && result.SucceededForScheduling() && (!result.OpenAIWSMode || result.UpstreamTerminalEvent != "")
		if err == nil && completed && !inBandFailure && !transport && status < 400 {
			outcome = AccountStabilitySuccess
		} else if requestScoped || (compatibility && !transport && status != 408 && status != 429) {
			outcome = AccountStabilityExcluded
		} else {
			if result != nil && !completed && status == 0 {
				status = 502
			}
			outcome, _ = classifyAccountStability(status, message, transport)
		}
	}
	token, _ := c.Request.Context().Value(ctxkey.RequestID).(string)
	if token == "" {
		token = c.GetString("account_stability_request_token")
	}
	if token == "" {
		token = fmt.Sprint(time.Now().UnixNano())
		c.Set("account_stability_request_token", token)
	}
	turn, _ := c.Get("account_stability_turn")
	token = HashUsageRequestPayload([]byte(fmt.Sprint(token, ":", account.ID, ":", turn)))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), time.Second)
	defer cancel()
	if err := cache.RecordAccountStability(ctx, account.ID, token, outcome); err != nil {
		logger.L().Warn("account.stability_record_failed", zap.Int64("account_id", account.ID), zap.Error(err))
	}
}

// Read only structured error fields, including model-access 401/403 responses.
// Echoed request/prompt fields and temporary-capacity conflicts are not evidence.
func accountStabilityModelIncompatible(body []byte) bool {
	if len(body) == 0 || len(body) > 64<<10 {
		return false
	}
	capability, conflict := openAIModelCapabilityEvidence(body, 0, false)
	return capability && !conflict
}

func accountStabilityErrorText(body []byte) string {
	text := ExtractUpstreamErrorMessage(body)
	for _, path := range []string{"error.code", "error.type", "response.error.code", "response.error.type", "response.error.message"} {
		text += " " + gjson.GetBytes(body, path).String()
	}
	return strings.TrimSpace(text)
}
