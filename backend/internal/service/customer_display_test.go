//go:build unit

package service

import (
	"context"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCustomerDisplaySourceIsolation(t *testing.T) {
	ctx := context.Background()
	settings := customPlazaSettingsStub{values: map[string]string{}}
	plaza := NewCustomModelPlazaService(settings, newTestBillingService())
	price := 0.005
	config := CustomPlazaConfig{ID: "deepseek-search", Family: "deepseek", GroupOnly: true, GroupOffers: []CustomPlazaGroupOffer{{GroupID: 128, GroupName: "DeepSeek 官key（峰谷）", Unit: "requests", UnitPrice: &price, Note: "按成功请求次数计价"}}}
	_, err := plaza.Configure(ctx, config, true)
	require.NoError(t, err)
	for _, text := range []string{"上游公开别名", "供应商账单", "upstream billing model", "https://mdkj.lol/v1", "api.example.net", "provider account 123"} {
		changed := config
		changed.GroupOffers = append([]CustomPlazaGroupOffer(nil), config.GroupOffers...)
		changed.GroupOffers[0].Note = text
		_, err = plaza.Configure(ctx, changed, false)
		require.Error(t, err, text)
		changed.GroupOffers[0].Note = ""
		changed.GroupOffers[0].GroupName = text
		_, err = plaza.Configure(ctx, changed, false)
		require.Error(t, err, text)
	}
	// Simulate a legacy record written before write validation existed.
	key := plazaRecordKey(config.ID)
	var legacy map[string]any
	require.NoError(t, json.Unmarshal([]byte(settings.values[key]), &legacy))
	offer := legacy["group_offers"].([]any)[0].(map[string]any)
	offer["note"] = "上游公开别名；账单型号为 deepseek-flash。"
	offer["group_name"] = "https://mdkj.lol/v1"
	raw, err := json.Marshal(legacy)
	require.NoError(t, err)
	settings.values[key] = string(raw)
	public, err := plaza.List(ctx)
	require.NoError(t, err)
	for _, model := range public {
		if model.ID == config.ID {
			b, err := json.Marshal(model)
			require.NoError(t, err)
			require.NotRegexp(t, "上游|mdkj|账单|upstream", string(b))
			require.Equal(t, price, *model.GroupOffers[0].UnitPrice)
		}
	}
	admin, err := plaza.GetAdminModel(ctx, config.ID)
	require.NoError(t, err)
	require.Contains(t, admin.GroupOffers[0].Note, "上游公开别名")
	require.Equal(t, string(raw), settings.values[key], "public reads must not rewrite admin diagnostics")
}

func TestCustomerErrorViewOmitsSourceDiagnostics(t *testing.T) {
	status := 503
	source := &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{Phase: "upstream", Type: "api_error", RequestedModel: "deepseek-v4.1-flash", Model: "internal-billed-model", Message: "MDKJ upstream https://mdkj.lol account 12540 failed"}, ErrorBody: "raw provider billing response", UpstreamStatusCode: &status}
	data, err := json.Marshal(ToUserErrorRequestDetail(source))
	require.NoError(t, err)
	raw := string(data)
	for _, term := range []string{"MDKJ", "mdkj.lol", "upstream", "12540", "internal-billed-model", "error_body", "raw provider"} {
		require.NotContains(t, raw, term)
	}
	require.Contains(t, raw, "deepseek-v4.1-flash")
	require.Contains(t, raw, "service")
	require.True(t, strings.Contains(source.Message, "MDKJ"), "admin source stays intact")
	phases, _ := CategoryToFilter("service")
	require.Equal(t, []string{"account_auth", "upstream", "network"}, phases)
}

func TestCustomerMonitorAndBatchErrorCopy(t *testing.T) {
	list := &ChannelMonitorV2List[ChannelMonitorV2ErrorRow]{Items: []ChannelMonitorV2ErrorRow{{Category: "upstream_5xx", Rate: 0.2, Ignored: true, Details: []ChannelMonitorV2ErrorDetail{{Message: "secret source"}}}, {Category: "upstream_forbidden", Rate: 0.1}}}
	RedactChannelMonitorV2Errors(list)
	raw, err := json.Marshal(list)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "upstream")
	require.NotContains(t, string(raw), "secret source")
	require.Equal(t, 0.2, list.Items[0].Rate)
	require.True(t, list.Items[0].Ignored)
	for _, text := range []string{"upstream failed", "provider response contained no image", "https://mdkj.lol/batch", "gs://internal/output", "供应商账号异常"} {
		require.Equal(t, "Image operation failed. Please try again later.", sanitizeBatchImagePublicMessage(text))
	}
}

func TestCustomerGatewayErrorWriters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, write := range map[string]func(*gin.Context, int, string, string){"gateway": writeGatewayErrorResponse, "chat": writeChatCompletionsError, "responses": writeResponsesError, "anthropic": writeAnthropicError, "embeddings": writeOpenAIEmbeddingsError} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			write(c, 502, "upstream_error", "MDKJ upstream https://mdkj.lol account 12540 failed")
			require.Equal(t, 502, w.Code)
			for _, term := range []string{"upstream", "MDKJ", "mdkj.lol", "12540"} {
				require.NotContains(t, w.Body.String(), term)
			}
			require.Contains(t, w.Body.String(), "service could not complete")
		})
	}
	t.Run("started SSE", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Header("Content-Type", "text/event-stream")
		c.Writer.WriteHeaderNow()
		writeGatewayErrorResponse(c, 502, "upstream_error", "upstream https://mdkj.lol unavailable")
		require.Contains(t, w.Body.String(), "event:error")
		require.NotContains(t, w.Body.String(), "upstream")
		require.NotContains(t, w.Body.String(), "mdkj.lol")
	})
	require.Equal(t, "max_tokens must be positive", CustomerFacingErrorMessage("max_tokens must be positive"))
	require.Equal(t, "rate_limit_error", CustomerFacingErrorType("rate_limit_error"))
	require.Equal(t, "invalid_parameter", CustomerFacingErrorCode("invalid_parameter"))
	for _, value := range []string{"[code=upstream_error] request failed", "UPSTREAM_REJECTED", "upstream-service unavailable"} {
		require.Equal(t, "The service could not complete this request. Please try again later.", CustomerFacingErrorMessage(value))
	}
}

func TestCustomerAnthropicErrorCodePreservesPublicCodeAndOmitsSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		if stream {
			c.Header("Content-Type", "text/event-stream")
			c.Writer.WriteHeaderNow()
		}
		writeAnthropicErrorWithCode(c, 400, "upstream_error", "MDKJ upstream https://mdkj.lol failed", "upstream_rejected")
		for _, term := range []string{"upstream", "MDKJ", "mdkj.lol"} {
			require.NotContains(t, w.Body.String(), term)
		}
		require.Contains(t, w.Body.String(), "service could not complete")
		if !stream {
			require.Contains(t, w.Body.String(), `"code":"service_error"`)
		}
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	writeAnthropicErrorWithCode(c, 400, "invalid_request_error", "max_tokens must be positive", "invalid_parameter")
	require.Contains(t, w.Body.String(), `"code":"invalid_parameter"`)
	require.Contains(t, w.Body.String(), "max_tokens must be positive")
}

func TestCustomerRequestScopedSSEErrorOmitsSourceDiagnostics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	message := "MDKJ upstream https://mdkj.lol account 12540 failed"
	writeOpenAICompactSSERequestScopedFailureEvent(c, 400, "upstream_error", "upstream_rejected", message)
	require.Contains(t, w.Body.String(), "event: response.failed")
	require.Contains(t, w.Body.String(), "service could not complete")
	for _, term := range []string{"upstream", "MDKJ", "mdkj.lol", "12540"} {
		require.NotContains(t, w.Body.String(), term)
	}
	internal, ok := GetOpsStreamError(c)
	require.True(t, ok)
	require.True(t, internal.RequestScoped)
	require.Equal(t, message, internal.Message)
	require.Equal(t, "upstream_rejected", internal.Code)
}
