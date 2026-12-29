//go:build unit

package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type defaultModelRoutingHandlerRepo struct {
	*openAIWSFailoverHandlerAccountRepoStub
}

func (r defaultModelRoutingHandlerRepo) ListModelAvailabilityCandidates(ctx context.Context, _ *int64, platforms []string, _ bool) ([]service.Account, error) {
	return r.ListSchedulableByPlatform(ctx, platforms[0])
}

type defaultModelRoutingUpstream struct {
	service.HTTPUpstream
	mu               sync.Mutex
	models           []string
	fail             bool
	unavailableModel string
}

func (u *defaultModelRoutingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	u.models = append(u.models, gjson.GetBytes(body, "model").String())
	u.mu.Unlock()
	if u.fail {
		return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"Invalid request"}}`))}, nil
	}
	if u.unavailableModel != "" && strings.EqualFold(gjson.GetBytes(body, "model").String(), u.unavailableModel) {
		message := "Model \"" + u.unavailableModel + "\" is not available for this group"
		payload, _ := json.Marshal(map[string]any{"error": map[string]string{"type": "invalid_request_error", "code": "model_not_found", "message": message}})
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(payload))}, nil
	}
	if gjson.GetBytes(body, "stream").Bool() {
		return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
	}
	response := `{"id":"resp_fallback","object":"response","status":"completed","model":"gpt-6.1-sol","output":[],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`
	if strings.HasSuffix(req.URL.Path, "/input_tokens") {
		response = `{"object":"response.input_tokens","input_tokens":3}`
	}
	if strings.HasSuffix(req.URL.Path, "/chat/completions") {
		response = `{"id":"chatcmpl_fallback","object":"chat.completion","model":"gpt-6.1-sol","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`
	}
	response = strings.ReplaceAll(response, `"model":"gpt-6.1-sol"`, `"model":"`+gjson.GetBytes(body, "model").String()+`"`)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
}

func serveDefaultModelRoutingRequest(t *testing.T, path, requestedModel string, modelMapping map[string]any, fail bool, unavailableModel string, configure ...func(*[]service.Account)) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	groupID := int64(9101)
	accounts := preContentAccounts(1)
	// Native token-count forwarding is enabled for the official API address.
	// HTTP is still intercepted by defaultModelRoutingUpstream in every test.
	accounts[0].Credentials["base_url"] = "https://api.openai.com"
	accounts[0].Credentials["model_mapping"] = modelMapping
	for _, apply := range configure {
		apply(&accounts)
	}
	repo := defaultModelRoutingHandlerRepo{&openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}}
	upstream := &defaultModelRoutingUpstream{fail: fail, unavailableModel: unavailableModel}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	settings := service.NewSettingService(&contentModerationHandlerSettingRepo{values: map[string]string{
		"openai_model_fallback_enabled": "true",
	}}, cfg)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	gateway := service.NewOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, settings, nil,
	)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billingCache, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	apiKey := &service.APIKey{ID: 9102, GroupID: &groupID, User: &service.User{ID: 9103, Status: service.StatusActive}, Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true}}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	router.POST("/v1/responses", h.Responses)
	router.POST("/v1/chat/completions", h.ChatCompletions)
	router.POST("/v1/messages", h.Messages)
	router.POST("/v1/responses/input_tokens", h.ResponsesInputTokens)
	router.POST("/v1/messages/count_tokens", h.CountTokens)
	body := []byte(`{"model":"` + requestedModel + `","input":"hello","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":false}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	return rec, append([]string(nil), upstream.models...)
}

func configureScheduledDefaultModelRoutingAccount(account *service.Account, models ...string) {
	if account.Extra == nil {
		account.Extra = make(map[string]any)
	}
	account.Extra[service.UpstreamModelSyncEnabledKey] = true
	account.Extra["openai_passthrough"] = true
	identity, _ := json.Marshal([]any{account.ID, account.Platform, account.GetOpenAIProtocolAPIKey(), account.GetOpenAIFormatBaseURL(), account.ProxyID, account.Credentials["header_override_enabled"], account.Credentials["header_overrides"]})
	digest := sha256.Sum256(identity)
	now := time.Now().UTC()
	account.Extra[service.UpstreamModelSyncSnapshotKey] = service.UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now, ModelCount: len(models), ScheduledCatalog: &service.OpenAIInferenceCatalog{Binding: hex.EncodeToString(digest[:]), Models: models}}
}

func TestDefaultModelRoutingRejectsUnsupportedWithoutChangingModel(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages", "/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		t.Run(path, func(t *testing.T) {
			rec, models := serveDefaultModelRoutingRequest(t, path, "gpt-6-luna", map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"}, false, "")
			require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
			require.Empty(t, models, "a stale enabled global fallback must not dispatch the Sol model")
			t.Logf("status=%d outbound_models=%v", rec.Code, models)
		})
	}
}

func TestDefaultModelRoutingPreservesSupportedModelsAndExplicitAliases(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages", "/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		for _, target := range []string{"gpt-6-luna", "existing-alias-target"} {
			t.Run(path+"/"+target, func(t *testing.T) {
				rec, models := serveDefaultModelRoutingRequest(t, path, "gpt-6-luna", map[string]any{"gpt-6-luna": target, "gpt-6.1-sol": "gpt-6.1-sol"}, false, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, []string{target}, models)
			})
		}
	}
}

func TestDefaultModelRoutingDoesNotChangeModelAfterExplicitUnavailable(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
		t.Run(path, func(t *testing.T) {
			rec, models := serveDefaultModelRoutingRequest(t, path, "gpt-6-luna", map[string]any{"gpt-6-luna": "gpt-6-luna", "gpt-6.1-sol": "gpt-6.1-sol"}, false, "gpt-6-luna")
			require.GreaterOrEqual(t, rec.Code, http.StatusBadRequest, rec.Body.String())
			require.NotEmpty(t, models)
			for _, model := range models {
				require.Equal(t, "gpt-6-luna", model, "ordinary retries must preserve the requested model instead of switching to Sol")
			}
			t.Logf("status=%d outbound_models=%v", rec.Code, models)
		})
	}
}

func TestDefaultModelRoutingKeepsScheduledDirectoryChecks(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages", "/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		t.Run(path, func(t *testing.T) {
			rec, models := serveDefaultModelRoutingRequest(t, path, "gpt-6-luna", map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"}, false, "", func(accounts *[]service.Account) {
				configureScheduledDefaultModelRoutingAccount(&(*accounts)[0], "gpt-6.1-sol")
			})
			require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
			require.Empty(t, models)
		})
	}
}

func TestDefaultModelRoutingWebSocketPreservesEachTurn(t *testing.T) {
	for _, mode := range []string{service.OpenAIWSIngressModePassthrough, service.OpenAIWSIngressModeCtxPool} {
		t.Run(mode, func(t *testing.T) {
			got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
				firstPayload:        `{"type":"response.create","model":"gpt-6-luna","stream":false}`,
				secondPayload:       `{"type":"response.create","model":"gpt-6-terra","stream":false}`,
				accountModelMapping: map[string]any{"gpt-6-luna": "gpt-6-luna", "gpt-6-terra": "gpt-6-terra", "gpt-6.1-sol": "gpt-6.1-sol"},
				ingressMode:         mode,
			})
			require.Len(t, got.upstreamPayloads, 2)
			require.Equal(t, "gpt-6-luna", gjson.GetBytes(got.upstreamPayloads[0], "model").String())
			require.Equal(t, "gpt-6-terra", gjson.GetBytes(got.upstreamPayloads[1], "model").String())
		})
	}
}
