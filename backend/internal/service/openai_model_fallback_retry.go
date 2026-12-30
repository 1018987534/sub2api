package service

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const openAIConfiguredFallbackRetriedKey = "openai_configured_model_fallback_retried"

// prepareOpenAIConfiguredFallbackRetry returns one same-account retry only for
// an explicit model-availability response received before inference starts.
// It keeps the customer request and billing identity intact; the forwarded
// model and its price are checked again by the existing forward loop.
func (s *OpenAIGatewayService) prepareOpenAIConfiguredFallbackRetry(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	statusCode int,
	upstreamMessage string,
	responseBody []byte,
	alreadyRetried bool,
) ([]byte, string, bool) {
	if alreadyRetried || s == nil || s.settingService == nil || account == nil || account.Platform != PlatformOpenAI ||
		ctx == nil || ctx.Err() != nil ||
		openAICompositePoolActive(ctx) || isOpenAIResponsesCompactPath(c) || isOpenAINativeCompactionV2(c) {
		return body, "", false
	}
	if c != nil && (c.GetBool(openAIConfiguredFallbackRetriedKey) || OpenAICompactKeepaliveAdjustedWrittenSize(c) > 0) {
		return body, "", false
	}
	currentModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if !isOpenAIConfiguredFallbackGPTModel(currentModel) ||
		IsExplicitImageGenerationIntent(openAIResponsesEndpoint, currentModel, body) ||
		strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != "" ||
		!isOpenAIConfiguredModelUnavailable(statusCode, currentModel, upstreamMessage, responseBody) {
		return body, "", false
	}

	enabled, configuredFallback := s.settingService.GetOpenAIModelFallback(ctx)
	configuredFallback = strings.TrimSpace(configuredFallback)
	if !enabled || configuredFallback == "" || strings.EqualFold(configuredFallback, currentModel) || IsGPTImageGenerationModel(configuredFallback) {
		return body, "", false
	}
	capability := openAIModelSupportCapability(ctx)
	if capability == "" {
		capability = OpenAIEndpointCapabilityResponses
	}
	if !supportsOpenAIRequestModelForCapability(account, configuredFallback, false, capability) {
		return body, "", false
	}
	upstreamModel := strings.TrimSpace(resolveOpenAIAccountUpstreamModelForRequest(account, configuredFallback, false))
	if upstreamModel == "" || strings.EqualFold(upstreamModel, currentModel) {
		return body, "", false
	}

	retryBody := ReplaceModelInBody(body, upstreamModel)
	if err := validateGPT61RawEffort(retryBody, upstreamModel); err != nil {
		return body, "", false
	}
	retryBody, _, err := normalizeGPT6ResponsesSampling(retryBody, upstreamModel)
	if err != nil || strings.EqualFold(strings.TrimSpace(gjson.GetBytes(retryBody, "model").String()), currentModel) {
		return body, "", false
	}
	if c != nil {
		c.Set(openAIConfiguredFallbackRetriedKey, true)
	}
	return retryBody, upstreamModel, true
}

func isOpenAIConfiguredModelUnavailable(statusCode int, requestedModel, upstreamMessage string, body []byte) bool {
	if statusCode != http.StatusBadRequest && statusCode != http.StatusNotFound {
		return false
	}
	if inferencePolicyRefusal(statusCode, body) || isOpenAIContextWindowError(upstreamMessage, body) {
		return false
	}
	requestedModel = strings.ToLower(strings.TrimSpace(requestedModel))
	if requestedModel == "" {
		return false
	}
	for _, message := range []string{
		upstreamMessage,
		extractUpstreamErrorMessage(body),
		gjson.GetBytes(body, "response.error.message").String(),
	} {
		message = strings.ToLower(strings.TrimSpace(message))
		if strings.Contains(message, requestedModel) && isExplicitOpenAIModelAvailabilityMessage(message) {
			return true
		}
	}
	code := strings.ToLower(strings.TrimSpace(extractUpstreamErrorCode(body)))
	if code != "model_not_found" && code != "model_not_available" && code != "unsupported_model" && code != "invalid_model" {
		return false
	}
	return strings.Contains(strings.ToLower(string(body)), requestedModel) ||
		strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, "error.param").String()), "model") ||
		strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, "response.error.param").String()), "model")
}

func appendOpenAIConfiguredFallbackRetryOps(c *gin.Context, account *Account, resp *http.Response, message string) {
	if c == nil || account == nil {
		return
	}
	statusCode := http.StatusBadRequest
	requestID := ""
	if resp != nil {
		statusCode = resp.StatusCode
		requestID = resp.Header.Get("x-request-id")
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: statusCode,
		UpstreamRequestID:  requestID,
		Kind:               "retry",
		Reason:             "configured_model_fallback",
		Message:            sanitizeUpstreamErrorMessage(strings.TrimSpace(message)),
	})
}
