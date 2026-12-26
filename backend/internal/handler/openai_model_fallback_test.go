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

type modelFallbackHandlerRepo struct {
	*openAIWSFailoverHandlerAccountRepoStub
}

type modelFallbackWSHandlerRepo struct {
	service.AccountRepository
	account service.Account
}

func (r modelFallbackWSHandlerRepo) ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]service.Account, error) {
	return []service.Account{r.account}, nil
}

func (r modelFallbackHandlerRepo) ListModelAvailabilityCandidates(ctx context.Context, _ *int64, platforms []string, _ bool) ([]service.Account, error) {
	return r.ListSchedulableByPlatform(ctx, platforms[0])
}

type modelFallbackUpstream struct {
	service.HTTPUpstream
	mu               sync.Mutex
	models           []string
	fail             bool
	unavailableModel string
}

func (u *modelFallbackUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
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
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
}

func serveModelFallbackRequest(t *testing.T, path, requestedModel string, modelMapping map[string]any, fail bool, unavailableModel string, configure ...func(*[]service.Account)) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	groupID := int64(9101)
	accounts := preContentAccounts(1)
	// Native token-count forwarding is enabled for the official API address.
	// HTTP is still intercepted by modelFallbackUpstream in every test.
	accounts[0].Credentials["base_url"] = "https://api.openai.com"
	accounts[0].Credentials["model_mapping"] = modelMapping
	for _, apply := range configure {
		apply(&accounts)
	}
	repo := modelFallbackHandlerRepo{&openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}}
	upstream := &modelFallbackUpstream{fail: fail, unavailableModel: unavailableModel}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	settings := service.NewSettingService(&contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyOpenAIModelFallbackEnabled: "true",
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

func configureScheduledModelFallbackAccount(account *service.Account, models ...string) {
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

func TestOpenAIModelFallbackHandlerScheduledDirectory(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages", "/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		t.Run(path, func(t *testing.T) {
			rec, models := serveModelFallbackRequest(t, path, "gpt-6-luna", map[string]any{"gpt-6-luna": "gpt-6.1-sol"}, false, "", func(accounts *[]service.Account) {
				configureScheduledModelFallbackAccount(&(*accounts)[0], "gpt-6.1-sol")
			})
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []string{"gpt-6.1-sol"}, models, "the actual forwarded model must be the official fallback target")
		})
	}
}

func TestOpenAIModelFallbackHandlerSkipsUnsupportedAccountInSupportedGroup(t *testing.T) {
	rec, models := serveModelFallbackRequest(t, "/v1/responses", "gpt-6-luna", map[string]any{"gpt-6-luna": "gpt-6.1-sol"}, false, "", func(accounts *[]service.Account) {
		configureScheduledModelFallbackAccount(&(*accounts)[0], "gpt-6.1-sol")
		peer := preContentAccounts(2)[1]
		peer.Credentials["base_url"] = "https://api.openai.com"
		configureScheduledModelFallbackAccount(&peer, "gpt-6-luna")
		*accounts = append(*accounts, peer)
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []string{"gpt-6-luna"}, models, "a supporting peer should receive Luna without trying the unsupported account")
}

func TestOpenAIModelFallbackHandlerScheduledAliasUsesEndpointForwardSemantics(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens"} {
		t.Run(path, func(t *testing.T) {
			rec, models := serveModelFallbackRequest(t, path, "gpt-6-luna", map[string]any{"gpt-6-luna": "gpt-6.2-sol"}, false, "", func(accounts *[]service.Account) {
				configureScheduledModelFallbackAccount(&(*accounts)[0], "gpt-6.1-sol", "gpt-6.2-sol")
			})
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []string{"gpt-6.2-sol"}, models, "these endpoints apply the existing alias; group fallback must not replace it with Sol 6.1")
		})
	}
}

func TestOpenAIModelFallbackHandlerRetriesExplicitUnavailableModelOnce(t *testing.T) {
	rec, models := serveModelFallbackRequest(t, "/v1/responses", "gpt-6-luna", map[string]any{"gpt-6-luna": "gpt-6-luna", "gpt-6.1-sol": "gpt-6.1-sol"}, false, "gpt-6-luna")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []string{"gpt-6-luna", "gpt-6.1-sol"}, models, "only an explicit unavailable-model response may trigger one configured fallback retry")
}

func TestOpenAIModelFallbackHandlerDoesNotCrossVendorOnUnavailableModel(t *testing.T) {
	rec, models := serveModelFallbackRequest(t, "/v1/responses", "claude-opus-5-6", map[string]any{"claude-opus-5-6": "claude-opus-5-6", "gpt-6.1-sol": "gpt-6.1-sol"}, false, "claude-opus-5-6")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.NotEmpty(t, models)
	for _, model := range models {
		require.Equal(t, "claude-opus-5-6", model, "a non-GPT model must not retry as GPT-6.1 Sol")
	}
}

func TestOpenAIModelFallbackHandlerForwardsThroughExistingMapping(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages", "/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		for _, tc := range []struct {
			name    string
			mapping map[string]any
			want    string
		}{
			{"unsupported", map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"}, "gpt-6.1-sol"},
			{"supported", map[string]any{"gpt-6-luna": "gpt-6-luna", "gpt-6.1-sol": "gpt-6.1-sol"}, "gpt-6-luna"},
			{"account alias", map[string]any{"gpt-6-luna": "existing-alias-target", "gpt-6.1-sol": "gpt-6.1-sol"}, "existing-alias-target"},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				rec, models := serveModelFallbackRequest(t, path, "gpt-6-luna", tc.mapping, false, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, []string{tc.want}, models)
			})
		}
	}
}

func TestOpenAIModelFallbackHandlerDoesNotRemapAfterUpstreamError(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
		t.Run(path, func(t *testing.T) {
			rec, models := serveModelFallbackRequest(t, path, "gpt-6-luna", map[string]any{"gpt-6-luna": "gpt-6-luna", "gpt-6.1-sol": "gpt-6.1-sol"}, true, "")
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Equal(t, []string{"gpt-6-luna"}, models)
		})
	}
}

func TestOpenAIModelFallbackWebSocketEachTurnUsesOfficialMapping(t *testing.T) {
	for _, mode := range []string{service.OpenAIWSIngressModePassthrough, service.OpenAIWSIngressModeCtxPool} {
		t.Run(mode, func(t *testing.T) {
			got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
				firstPayload:         `{"type":"response.create","model":"gpt-6-luna","stream":false}`,
				secondPayload:        `{"type":"response.create","model":"gpt-6-terra","stream":false}`,
				accountModelMapping:  map[string]any{"gpt-6.1-sol": "gpt-6.1-sol", "gpt-6-terra": "gpt-6-terra"},
				modelFallbackEnabled: true,
				ingressMode:          mode,
			})
			require.Len(t, got.upstreamPayloads, 2)
			require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(got.upstreamPayloads[0], "model").String())
			require.Equal(t, "gpt-6-terra", gjson.GetBytes(got.upstreamPayloads[1], "model").String())
			require.Len(t, got.clientEvents, 2)
			require.Equal(t, "gpt-6-luna", gjson.GetBytes(got.clientEvents[0], "response.model").String())
			require.Equal(t, "gpt-6-terra", gjson.GetBytes(got.clientEvents[1], "response.model").String())
			require.Len(t, got.logs, 2)
			require.Equal(t, "gpt-6-luna", got.logs[0].RequestedModel)
			require.NotNil(t, got.logs[0].UpstreamModel)
			require.Equal(t, "gpt-6.1-sol", *got.logs[0].UpstreamModel)
			require.NotNil(t, got.logs[0].ModelMappingChain)
			require.Equal(t, "gpt-6-luna→gpt-6.1-sol", *got.logs[0].ModelMappingChain)
			require.Equal(t, "gpt-6-terra", got.logs[1].RequestedModel)
		})
	}
}
