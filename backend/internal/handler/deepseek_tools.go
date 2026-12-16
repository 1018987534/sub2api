package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// DeepSeekTool is the native /tools API, separate from text-generation APIs.
func (h *OpenAIGatewayHandler) DeepSeekTool(c *gin.Context, endpoint string) {
	started := false
	defer h.recoverResponsesPanic(c, &started)
	model := service.DeepSeekToolModel(endpoint)
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformDeepseek || model == "" {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "DeepSeek tools require a DeepSeek group")
		return
	}
	// Native tools have an implicit model even when the body has no model field.
	if !apiKey.Group.ModelAllowlist.Allows(model) {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalModelConfiguration)
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Tool model is not available for this group")
		return
	}
	if !h.ensureResponsesDependencies(c, nil) {
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(c, "handler.openai_gateway.deepseek_tool", zap.String("model", model))
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if !handleRequestBodyReadError(c, reqLog, err) {
			status, msg := requestBodyReadFailure(reqLog, c.Request, err)
			h.errorResponse(c, status, "invalid_request_error", msg)
		}
		return
	}
	contentType := c.GetHeader("Content-Type")
	for _, declared := range requestmodel.FromBodyCandidates(c.FullPath(), contentType, body) {
		if declared != model {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model must match the native tool endpoint")
			return
		}
	}
	text, err := service.ValidateDeepSeekToolRequest(endpoint, contentType, body)
	if err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if text != "" {
		auditBody, _ := json.Marshal(map[string]any{"messages": []map[string]any{{"role": "user", "content": text}}})
		if d := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIChat, model, auditBody); d != nil && !d.AllowNextStage {
			h.openAISecurityAuditError(c, d)
			return
		}
	}
	mapping, restricted := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, model)
	if restricted {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Tool model is not enabled on this channel")
		return
	}
	if mapping.Mapped && mapping.MappedModel != model {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Native tool endpoints cannot be mapped to a different model")
		return
	}
	if err := h.gatewayService.ValidateDeepSeekToolPricing(c.Request.Context(), apiKey, model); err != nil {
		h.errorResponse(c, http.StatusServiceUnavailable, "pricing_unavailable", "Native DeepSeek tool pricing is not configured")
		return
	}
	setOpsRequestContext(c, model, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeSync))
	pricingCtx, _ := h.gatewayService.WithOpenAIRequestPricingContext(c.Request.Context(), apiKey.GroupID)
	c.Request = c.Request.WithContext(pricingCtx)
	releaseUser, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &started, reqLog)
	if !acquired {
		return
	}
	if releaseUser != nil {
		defer releaseUser()
	}
	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		status, code, msg, retry := billingErrorDetails(err)
		if retry > 0 {
			c.Header("Retry-After", strconv.Itoa(retry))
		}
		h.errorResponse(c, status, code, msg)
		return
	}
	units := 1
	if endpoint == "tts" {
		units = len([]rune(text))
	}
	inflightDone, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, service.InflightEstimateRequest{Model: model, Kind: service.InflightEstimatePerRequest, Units: units})
	if err != nil {
		status, code, msg, _ := billingErrorDetails(err)
		h.errorResponse(c, status, code, msg)
		return
	}
	defer inflightDone()
	selection, _, err := h.gatewayService.SelectAccountWithSchedulerForCapability(c.Request.Context(), apiKey.GroupID, "", "", model, nil, service.OpenAIUpstreamTransportHTTPSSE, service.OpenAIEndpointCapabilityChatCompletions, false, false, false, service.PlatformDeepseek)
	if err != nil || selection == nil || selection.Account == nil {
		h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available DeepSeek tool accounts")
		return
	}
	account := selection.Account
	if rejectSelectedAccountIfModerated(c, account.ID, selectionReleaseFunc(selection), h.openAISecurityAuditError) {
		return
	}
	setOpsSelectedAccount(c, account.ID, account.Platform)
	releaseAccount, status := h.acquireResponsesAccountSlot(c, apiKey.GroupID, "", selection, false, &started, reqLog)
	if status != openAISlotAcquireOK {
		return
	}
	defer releaseAccount()
	result, err := h.gatewayService.ForwardDeepSeekTool(c.Request.Context(), c, account, endpoint, body, contentType)
	if err != nil {
		reqLog.Warn("deepseek_tool.forward_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		if !c.Writer.Written() {
			h.errorResponse(c, http.StatusBadGateway, "upstream_error", fmt.Sprintf("DeepSeek %s failed", endpoint))
		}
		return
	}
	if result == nil {
		return
	}
	userAgent, clientIP := c.GetHeader("User-Agent"), ip.GetClientIP(c)
	inbound := GetInboundEndpoint(c)
	quota := service.QuotaPlatform(c.Request.Context(), apiKey)
	payloadHash := service.HashUsageRequestPayload(body)
	fields := clientRequestedUsageFields(c, mapping, model, model)
	h.submitMandatoryUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, &service.OpenAIRecordUsageInput{Result: result, APIKey: apiKey, User: apiKey.User, Account: account, Subscription: subscription, InboundEndpoint: inbound, UpstreamEndpoint: result.UpstreamEndpoint, UserAgent: userAgent, IPAddress: clientIP, RequestPayloadHash: payloadHash, APIKeyService: h.apiKeyService, QuotaPlatform: quota, ChannelUsageFields: fields}); err != nil {
			logger.L().Error("deepseek_tool.record_usage_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		}
	})
}
