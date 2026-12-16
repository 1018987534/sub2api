package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type pickerModelsUpstream struct {
	respond func(*http.Request) (*http.Response, error)
}

func (u *pickerModelsUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.respond(req)
}

func (u *pickerModelsUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func pickerModelsRouter(account service.Account, upstream service.HTTPUpstream) *gin.Engine {
	gin.SetMode(gin.TestMode)
	svc := &availableModelsAdminService{stubAdminService: newStubAdminService(), account: account}
	testService := service.NewAccountTestService(nil, nil, nil, nil, nil, upstream,
		&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}}, nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, testService, nil, nil, nil, nil, nil)
	handler.SetAccountModelSyncService(service.NewAccountModelSyncService(nil, testService))
	router := gin.New()
	router.GET("/api/v1/admin/accounts/:id/models", handler.GetAvailableModels)
	return router
}

func livePickerAccount(platform string) service.Account {
	return service.Account{
		ID: 44, Name: "ds-mdkj-官key", Platform: platform, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://models.example/v1", "api_key": "test-key"},
		Extra:       map[string]any{service.UpstreamModelSyncEnabledKey: true},
	}
}

func pickerModelIDs(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var response struct {
		Data []claude.Model `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	ids := make([]string, 0, len(response.Data))
	for _, model := range response.Data {
		require.NotEmpty(t, model.DisplayName)
		ids = append(ids, model.ID)
	}
	return ids
}

func TestAccountHandlerGetAvailableModels_FollowUpstream(t *testing.T) {
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformAnthropic, service.PlatformGemini,
		service.PlatformGrok, service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepseek, service.PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			calls := 0
			upstream := &pickerModelsUpstream{respond: func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodGet, req.Method)
				require.Equal(t, "models.example", req.URL.Host)
				deadline, ok := req.Context().Deadline()
				require.True(t, ok)
				require.LessOrEqual(t, time.Until(deadline), 5*time.Second)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"deepseek-chat"},{"id":"deepseek-reasoner"}]}`))}, nil
			}}
			router := pickerModelsRouter(livePickerAccount(platform), upstream)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/44/models", nil))
			require.Equal(t, http.StatusOK, rec.Code)
			ids := pickerModelIDs(t, rec)
			t.Logf("platform=%s upstream_calls=%d model_count=%d first_models=%v", platform, calls, len(ids), ids[:min(3, len(ids))])
			require.Equal(t, []string{"deepseek-chat", "deepseek-reasoner"}, ids)
			require.Equal(t, 1, calls)
		})
	}
}

func TestAccountHandlerGetAvailableModels_FollowUpstreamRefreshesAndPreservesAliases(t *testing.T) {
	account := livePickerAccount(service.PlatformDeepseek)
	account.Credentials["model_mapping"] = map[string]any{"my-deepseek": "deepseek-chat", "old-model": "old-model"}
	before, err := json.Marshal(account)
	require.NoError(t, err)
	calls := 0
	upstream := &pickerModelsUpstream{respond: func(_ *http.Request) (*http.Response, error) {
		calls++
		body := `{"data":[{"id":"deepseek-chat"}]}`
		if calls == 2 {
			body = `{"data":[{"id":"deepseek-reasoner"}]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	router := pickerModelsRouter(account, upstream)
	for _, expected := range [][]string{{"deepseek-chat", "my-deepseek"}, {"deepseek-reasoner", "my-deepseek"}} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/44/models", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, expected, pickerModelIDs(t, rec))
	}
	require.Equal(t, 2, calls)
	after, err := json.Marshal(account)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after), "listing must not change stored credentials or model state")
}

func TestAccountHandlerGetAvailableModels_FollowUpstreamFailureDoesNotReturnDefaults(t *testing.T) {
	for _, body := range []string{`{"data":[]}`, `not-json`, `private-upstream-error-body`} {
		t.Run(body, func(t *testing.T) {
			upstream := &pickerModelsUpstream{respond: func(_ *http.Request) (*http.Response, error) {
				status := http.StatusOK
				if body == "private-upstream-error-body" {
					status = http.StatusUnauthorized
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			}}
			router := pickerModelsRouter(livePickerAccount(service.PlatformDeepseek), upstream)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/44/models", nil))
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.NotContains(t, rec.Body.String(), "private-upstream-error-body")
			require.NotContains(t, rec.Body.String(), "claude")
		})
	}
}

func TestAccountHandlerGetAvailableModels_FollowUpstreamDisabledUsesManualList(t *testing.T) {
	account := livePickerAccount(service.PlatformDeepseek)
	account.Extra[service.UpstreamModelSyncEnabledKey] = false
	account.Credentials["model_mapping"] = map[string]any{"manual-model": "manual-model"}
	router := pickerModelsRouter(account, &pickerModelsUpstream{respond: func(_ *http.Request) (*http.Response, error) {
		t.Fatal("disabled following must not query upstream")
		return nil, nil
	}})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/44/models", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []string{"manual-model"}, pickerModelIDs(t, rec))
}
