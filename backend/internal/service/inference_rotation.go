package service

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// These statuses describe a failed attempt, regardless of the protocol used
// to reach the account. Request-level policy checks run before this decision.
func retryableInferenceStatus(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden,
		http.StatusMethodNotAllowed, http.StatusRequestTimeout, http.StatusMisdirectedRequest,
		http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	}
	return status >= 500 && status <= 599
}

// Match error fields only. A user's prompt or tool output may itself contain
// an example of an error and must never become a routing instruction.
func inferenceCompatibilityCode(body []byte) bool {
	for _, path := range []string{"response.error.code", "error.code", "code", "response.error.type", "error.type"} {
		switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, path).String())) {
		case "tool_call_duplicate_result", "tool_call_missing_result", "tool_call_not_found", "invalid_tool_call", "invalid_tool_result",
			"model_not_found", "unknown_model", "unknown_parameter", "thinking_signature_invalid", "invalid_encrypted_content", "unsupported_value", "unsupported_parameter", "unsupported_model", "codex_unsupported_capability", "no_input_after_filter", "validation_error":
			return true
		}
	}
	return false
}

func inferencePolicyRefusal(status int, body []byte) bool {
	if hit, _, _ := detectOpenAICyberPolicy(body); hit {
		return true
	}
	hit, _, _, _, _ := DetectOpenAIUpstreamSafetyRefusal(status, body)
	return hit
}

// An account can reject an otherwise well-formed request because its model,
// route, or validator differs. Try each eligible account at most once for
// these rejections. Never treat them as evidence that the account is sick.
func inferenceCompatibilityRejection(status int, body []byte) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusNotAcceptable,
		http.StatusRequestEntityTooLarge, http.StatusRequestURITooLong, http.StatusUnsupportedMediaType,
		http.StatusUnprocessableEntity, http.StatusRequestHeaderFieldsTooLarge:
	default:
		return false
	}
	if inferencePolicyRefusal(status, body) {
		return false
	}
	if isOpenAIContextWindowError("", body) || isGeminiCachedContentNotFound(status, body) {
		return false
	}
	for _, path := range []string{"response.error.code", "error.code", "code", "response.error.type", "error.type", "type", "error.status"} {
		v := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, path).String()))
		if strings.Contains(v, "policy") || strings.Contains(v, "safety") || strings.Contains(v, "content_filter") || strings.Contains(v, "moderation") {
			return false
		}
		switch v {
		case "invalid_prompt", "invalid_base64_image", "invalid_image_url", "invalid_image_format", "invalid_file", "invalid_json", "invalid_json_error", "json_invalid", "invalid_function_parameters", "invalid_json_schema", "missing_required_parameter",
			"previous_response_not_found", "response_not_found", "file_not_found", "conversation_not_found", "invalid_previous_response_id", "idempotency_error":
			return false
		}
	}
	return true
}

// InferenceUnavailableClientMessage omits internal account and credential details.
const InferenceUnavailableClientMessage = "The service is temporarily unavailable, please retry later"

const inferenceCompatibilityReason GatewayFailureReason = "inference_request_rejected"

func newInferenceCompatibilityFailure(status int, headers http.Header, body []byte) *UpstreamFailoverError {
	return &UpstreamFailoverError{StatusCode: status, ResponseBody: body, ResponseHeaders: headers.Clone(),
		Stage: GatewayFailureStageRequestCompatibility, Scope: GatewayFailureScopeRequest,
		Reason: inferenceCompatibilityReason, NextAccountAction: NextAccountRetry}
}

// Only ordinary inference requests with a selection loop may consume this
// fallback. Fixed-account diagnostics and owner-bound resources stay local.
func inferenceRejectionFailover(ctx context.Context, c *gin.Context, account *Account, status int, headers http.Header, body []byte, passthrough bool, models ...string) *UpstreamFailoverError {
	if !AccountRotationPreferred(ctx) || ctx.Err() != nil || c == nil || account == nil || IsResponseCommitted(c) || geminiCachedContentBoundFromContext(ctx) {
		return nil
	}
	if !inferenceCompatibilityRejection(status, body) || isClaudeSafeguardForAccount(account, status, body, models...) {
		return nil
	}
	if account.IsOpenAICompatible() && (isOpenAIHTTPUpstreamAccessStateError(status, "", body) || isOpenAITransientProcessingError(status, "", body) || isOpenAIRequestBodyTooLargeError(status, "", body) || openAIUpstreamResponsesToolsUnsupportedMessage(body) != "") {
		return nil
	}
	if account.Platform == PlatformGrok && (isGrokContentPolicyRejection(status, body) || classifyGrokUpstreamFailure(status, body, "").ShouldCooldown) {
		return nil
	}
	if account.Platform == PlatformGemini && status == http.StatusBadRequest && isGoogleProjectConfigError(strings.ToLower(strings.TrimSpace(extractUpstreamErrorMessage(body)))) {
		return nil
	}
	message := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(body))
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account), AccountID: account.ID, AccountName: account.Name, Platform: account.Platform,
		Kind: "failover", Passthrough: passthrough, UpstreamStatusCode: status, UpstreamRequestID: firstNonEmpty(headers.Get("x-request-id"), headers.Get("x-goog-request-id")), Message: message})
	return newInferenceCompatibilityFailure(status, headers, body)
}

func (e *UpstreamFailoverError) IsInferenceRejection() bool {
	return e != nil && e.Reason == inferenceCompatibilityReason
}

func inferenceStreamRejectionStatus(payload []byte) int {
	if status := openAIStreamUpstreamErrorStatus(payload); status != 0 {
		return status
	}
	return http.StatusBadRequest
}

func isInferenceStreamRejection(payload []byte) bool {
	if !inferenceCompatibilityCode(payload) && openAIStreamUpstreamErrorStatus(payload) == 0 {
		return false
	}
	return inferenceCompatibilityRejection(inferenceStreamRejectionStatus(payload), payload)
}

// The fixed-account paths have no selector to take over a failed turn. Keep
// their existing protocol recovery for errors such as invalid_encrypted_content.
func shouldRotateOpenAIEvent(c *gin.Context, payload []byte, message string, bare bool) bool {
	if c != nil && c.Request != nil && AccountRotationPreferred(c.Request.Context()) {
		if c.Request.Context().Err() != nil || inferencePolicyRefusal(http.StatusOK, payload) {
			return false
		}
		if isInferenceStreamRejection(payload) {
			return true
		}
	}
	if bare {
		return openAIStreamErrorEventShouldFailover(payload, message)
	}
	return openAIStreamFailedEventShouldFailover(payload, message)
}

// A nominal HTTP success can still contain an error object. Inspect only the
// response envelope, never data embedded inside a successful answer.
func (s *OpenAIGatewayService) preoutputJSONFailure(c *gin.Context, account *Account, resp *http.Response, body []byte, passthrough bool) *UpstreamFailoverError {
	if c == nil || c.Request == nil || !AccountRotationPreferred(c.Request.Context()) || c.Request.Context().Err() != nil || IsResponseCommitted(c) || account == nil {
		return nil
	}
	if !gjson.GetBytes(body, "error").IsObject() && !gjson.GetBytes(body, "response.error").IsObject() && gjson.GetBytes(body, "type").String() != "error" {
		return nil
	}
	if !gjson.ValidBytes(body) || gjson.GetBytes(body, "status").String() == "completed" {
		return nil
	}
	if inferencePolicyRefusal(http.StatusOK, body) {
		return nil
	}
	if isClaudeSafeguardForAccount(account, http.StatusOK, body) || isOpenAIContextWindowError("", body) || (account.IsGrok() && isGrokContentPolicyRejection(http.StatusForbidden, body)) {
		return nil
	}
	message := extractOpenAISSEErrorMessage(body)
	if shouldRotateOpenAIEvent(c, body, message, gjson.GetBytes(body, "type").String() != "response.failed") {
		return s.newOpenAIStreamFailoverError(c, account, passthrough, resp.Header.Get("x-request-id"), body, message, resp.Header)
	}
	status := openAIStreamUpstreamErrorStatus(body)
	if status == 0 {
		status = openAIStreamFailedEventSemanticStatus(body, message)
	}
	if status == http.StatusForbidden {
		return nil
	}
	if retryableInferenceStatus(status) {
		s.recordOpenAIStreamUpstreamError(c, account, passthrough, resp.Header.Get("x-request-id"), "failover", body, message)
		return &UpstreamFailoverError{StatusCode: status, ResponseHeaders: resp.Header.Clone(), ResponseBody: body}
	}
	return inferenceRejectionFailover(c.Request.Context(), c, account, status, resp.Header, body, passthrough)
}

func canRotateBufferedFailure(c *gin.Context) bool {
	return c != nil && c.Request != nil && AccountRotationPreferred(c.Request.Context()) && c.Request.Context().Err() == nil && !IsResponseCommitted(c) && !c.Writer.Written()
}

// Preserve the original diagnostic error on fixed-account paths.
func inferenceAccountPreparationError(ctx context.Context, err error) error {
	if failure := inferenceAccountUnavailable(ctx, err); failure != nil {
		return failure
	}
	return err
}

// Failed preparation happens before dispatch. Retry only for a selected
// account, and never override an existing provider-wide stop or cancellation.
func inferenceAccountUnavailable(ctx context.Context, err error) *UpstreamFailoverError {
	if err == nil || !AccountRotationPreferred(ctx) || ctx.Err() != nil || errors.Is(err, context.Canceled) || geminiCachedContentBoundFromContext(ctx) {
		return nil
	}
	var failure *UpstreamFailoverError
	if errors.As(err, &failure) {
		return failure
	}
	return &UpstreamFailoverError{StatusCode: http.StatusBadGateway, Stage: GatewayFailureStageAccountAuth, Scope: GatewayFailureScopeAccount, NextAccountAction: NextAccountRetry, Reason: "inference_account_unavailable"}
}
