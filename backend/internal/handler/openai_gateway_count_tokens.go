package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// ResponsesInputTokens handles native OpenAI POST
// /v1/responses/input_tokens requests without routing them through the normal
// Responses generation and usage-recording pipeline.
func (h *OpenAIGatewayHandler) ResponsesInputTokens(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.openai_gateway.responses_input_tokens",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	body, err := readLenientJSONRequestBodyWithPrealloc(c.Request, h.cfg)
	if err != nil {
		if handleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		h.errorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 || !gjson.ValidBytes(body) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || strings.TrimSpace(modelResult.String()) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := strings.TrimSpace(modelResult.String())
	ensureCompositeTargetPlatform(c, apiKey, reqModel)
	if !openAICompatibleTextTargetAllowed(c, apiKey, reqModel) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Model is not supported by this OpenAI-compatible endpoint for composite groups")
		return
	}

	setOpsRequestContext(c, reqModel, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(false, false)))
	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.openAISecurityAuditError(c, decision)
		return
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("openai_input_tokens.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	channelMapping, _ := h.gatewayService.ResolveOpenAITextModelMapping(c.Request.Context(), apiKey.GroupID, reqModel, openAICompatibleRequestPlatform(c.Request.Context(), apiKey), false)
	if compositePoolAttemptPolicyApplies(c, apiKey) {
		channelMapping = service.ChannelMappingResult{MappedModel: reqModel}
	}
	routingModel := reqModel
	forwardBody := body
	if channelMapping.Mapped {
		routingModel = channelMapping.MappedModel
		forwardBody = h.gatewayService.ReplaceModelInBody(body, routingModel)
	}

	// Token counting is not billed, so it must not be excluded by the profit gate.
	c.Request = c.Request.WithContext(service.WithOpenAIProfitControlSuppressed(c.Request.Context()))
	requestPlatform := openAICompatibleRequestPlatform(c.Request.Context(), apiKey)
	sessionHash := h.gatewayService.GenerateSessionHash(c, body)
	h.runTokenCount(c, apiKey, sessionHash, routingModel, reqModel, requestPlatform, reqLog, false, func(account *service.Account) error {
		if rejectSelectedAccountIfModerated(c, account.ID, nil, h.openAISecurityAuditError) {
			return nil
		}
		attemptBody := forwardBody
		if compositePoolAttemptPolicyApplies(c, apiKey) {
			attemptMapping := h.gatewayService.CompositePoolAttemptChannelMapping(compositePoolAttemptContext(c.Request.Context(), account), apiKey.GroupID, reqModel)
			if attemptMapping.Mapped {
				attemptBody = h.gatewayService.ReplaceModelInBody(body, attemptMapping.MappedModel)
			}
		}
		return h.gatewayService.ForwardResponsesInputTokens(c.Request.Context(), c, account, attemptBody)
	})
}

// GrokCountTokens handles Anthropic-compatible count_tokens requests locally.
// The route middleware already authenticates the API key and resolves the
// group; this handler intentionally does not select an account or check billing.
func (h *OpenAIGatewayHandler) GrokCountTokens(c *gin.Context) {
	body, err := readLenientJSONRequestBodyWithPrealloc(c.Request, h.cfg)
	if err != nil {
		bodyLog := requestLogger(c, "handler.openai_gateway.grok_count_tokens")
		if handleRequestBodyReadError(c, bodyLog, err) {
			return
		}
		status, message := requestBodyReadFailure(bodyLog, c.Request, err)
		h.anthropicErrorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	bodyRef := service.NewRequestBodyRef(body)
	parsedReq, err := service.ParseGatewayRequest(bodyRef, domain.PlatformAnthropic)
	if err != nil {
		logRequestBodyParseFailure(requestLogger(c, "handler.openai_gateway.grok_count_tokens"), body, err)
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	if parsedReq.Model == "" {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	estimated, err := service.EstimateGrokCountTokens(parsedReq.Body.Bytes())
	if err != nil {
		requestLogger(c, "handler.openai_gateway.grok_count_tokens").Warn("grok_count_tokens.local_estimate_failed", zap.Error(err))
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}

	setOpsRequestContext(c, parsedReq.Model, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(false, false)))
	c.JSON(http.StatusOK, gin.H{"input_tokens": estimated})
}

// CountTokens handles Anthropic-compatible POST /v1/messages/count_tokens for OpenAI groups.
// It validates billing and routes to an OpenAI token-count bridge without recording usage.
func (h *OpenAIGatewayHandler) CountTokens(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.anthropicErrorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	service.BindErrorPassthroughService(c, h.errorPassthroughService)

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.anthropicErrorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.openai_gateway.count_tokens",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	if !allowOpenAICompatibleMessagesDispatch(c, apiKey) {
		h.anthropicErrorResponse(c, http.StatusForbidden, "permission_error",
			"This group does not allow /v1/messages dispatch")
		return
	}

	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	body, err := readLenientJSONRequestBodyWithPrealloc(c.Request, h.cfg)
	if err != nil {
		if handleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		h.anthropicErrorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	bodyRef := service.NewRequestBodyRef(body)
	parsedReq, err := service.ParseGatewayRequest(bodyRef, domain.PlatformAnthropic)
	if err != nil {
		logRequestBodyParseFailure(reqLog, body, err)
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	body = parsedReq.Body.Bytes()
	if parsedReq.Model == "" {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	reqModel := parsedReq.Model
	ensureCompositeTargetPlatform(c, apiKey, reqModel)
	// 单目标 composite+grok 在路由层已分流到 GrokCountTokens；兼容族账号池仍可能
	// 选中 grok 账号，与 CN 账号一样由 ForwardCountTokensAsAnthropic 本地估算。
	if !openAICompatibleTextTargetAllowed(c, apiKey, reqModel) {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Model is not supported by this OpenAI-compatible endpoint for composite groups")
		return
	}
	routingModel := service.NormalizeOpenAICompatRequestedModel(reqModel)
	preferredMappedModel := resolveOpenAIMessagesDispatchMappedModel(c, apiKey, reqModel)
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", parsedReq.Stream))

	setOpsRequestContext(c, reqModel, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(false, false)))

	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, reqModel)
	fallbackRoutingModel := openAIChannelForwardModel(channelMapping, reqModel)
	if preferredMappedModel != "" {
		fallbackRoutingModel = preferredMappedModel
	}
	c.Request = c.Request.WithContext(service.WithOpenAIModelSupportCapability(c.Request.Context(), service.OpenAIEndpointCapabilityChatCompletions))
	if mapped, applied := h.gatewayService.ApplyOpenAIModelFallback(c.Request.Context(), apiKey.GroupID, fallbackRoutingModel, openAICompatibleRequestPlatform(c.Request.Context(), apiKey), false, channelMapping); applied {
		channelMapping = mapped
		preferredMappedModel = ""
	}
	if compositePoolAttemptPolicyApplies(c, apiKey) {
		channelMapping = service.ChannelMappingResult{MappedModel: reqModel}
	}
	mappedBodyForMessages := newOpenAIModelMappedBodyCache(body, h.gatewayService.ReplaceModelInBody)

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("openai_count_tokens.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.anthropicErrorResponse(c, status, code, message)
		return
	}

	// count_tokens 不计费：显式豁免利润门，避免高倍率账号池被门排除后连
	// token 计数都返回 no available accounts。
	c.Request = c.Request.WithContext(service.WithOpenAIProfitControlSuppressed(c.Request.Context()))
	sessionHash := h.gatewayService.GenerateSessionHash(c, body)
	currentRoutingModel := routingModel
	if channelMapping.Mapped {
		currentRoutingModel = service.NormalizeOpenAICompatRequestedModel(channelMapping.MappedModel)
	}
	if preferredMappedModel != "" {
		currentRoutingModel = preferredMappedModel
	}
	h.runTokenCount(c, apiKey, sessionHash, currentRoutingModel, reqModel, openAICompatibleRequestPlatform(c.Request.Context(), apiKey), reqLog, true, func(account *service.Account) error {
		if rejectSelectedAccountIfModerated(c, account.ID, nil, h.anthropicSecurityAuditError) {
			return nil
		}
		attemptMapping := channelMapping
		if compositePoolAttemptPolicyApplies(c, apiKey) {
			attemptMapping = h.gatewayService.CompositePoolAttemptChannelMapping(
				compositePoolAttemptContext(c.Request.Context(), account), apiKey.GroupID, reqModel)
		}
		forwardBody := mappedBodyForMessages(attemptMapping.Mapped, attemptMapping.MappedModel)
		return h.gatewayService.ForwardCountTokensAsAnthropic(c.Request.Context(), c, account, forwardBody, preferredMappedModel)
	})
}

// Token counting is read-only. Keep generation slots, billing and usage
// recording out of the retry loop, and remap the original body on every pick.
func (h *OpenAIGatewayHandler) runTokenCount(c *gin.Context, apiKey *service.APIKey, sessionHash, routingModel, requestedModel, platform string, reqLog *zap.Logger, anthropic bool, forward func(*service.Account) error) {
	ctx := c.Request.Context()
	rotation := service.NewAccountRetryCycle(nil, nil)
	var last *service.UpstreamFailoverError
	for attempt := 0; ctx.Err() == nil; {
		start := time.Now()
		account, err := h.gatewayService.SelectAccountForTokenCountWithExclusions(ctx, apiKey.GroupID, sessionHash, routingModel, service.OpenAIEndpointCapabilityChatCompletions, platform, rotation.Excluded)
		service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(start).Milliseconds())
		if ctx.Err() != nil {
			return
		}
		if err != nil || account == nil {
			if last != nil {
				if rotation.RetrySelection(ctx, nil, err) {
					continue
				}
				break
			}
			if err != nil {
				reqLog.Warn("openai_count_tokens.account_select_failed", zap.Error(openAICompatibleSelectionErrorForLog(err, platform)))
			}
			cls := classifyOpenAICompatibleNoAccountSelectionErrorFromGin(c, h.gatewayService, apiKey, routingModel, requestedModel, err)
			if anthropic {
				cls = customizeCompositeNoAccountResponse(c, apiKey, err, cls)
			}
			if !cls.ModelNotFound {
				if err != nil {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				} else {
					markOpsRoutingCapacityLimited(c)
				}
			}
			if anthropic {
				h.anthropicErrorResponse(c, cls.Status, cls.ErrType, cls.Message)
			} else {
				h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
			}
			return
		}
		setOpsSelectedAccount(c, account.ID, account.Platform)
		err = forward(account)
		if err == nil || ctx.Err() != nil {
			return
		}
		if c.Writer.Written() || service.IsResponseCommitted(c) || !errors.As(err, &last) {
			reqLog.Error("openai_count_tokens.forward_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			return
		}
		if !last.ShouldRetryNextAccount() || attempt >= h.maxAccountSwitches {
			break
		}
		rotation.RecordFailure(account.ID, last)
		attempt++
	}
	if ctx.Err() != nil || last == nil {
		return
	}
	if anthropic {
		h.handleAnthropicFailoverExhausted(c, last, false)
	} else {
		h.handleFailoverExhausted(c, last, false)
	}
}
