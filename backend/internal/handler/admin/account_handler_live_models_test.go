package admin

import (
	"context"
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

type pickerSyncRepo struct {
	service.AccountRepository
	account service.Account
}

func (r *pickerSyncRepo) GetByID(context.Context, int64) (*service.Account, error) {
	return &r.account, nil
}
func (r *pickerSyncRepo) ListDueModelSyncAccounts(context.Context, time.Time, int) ([]int64, error) {
	return nil, nil
}
func (r *pickerSyncRepo) ApplyModelSync(_ context.Context, _ *service.Account, _ map[string]string, s *service.UpstreamModelSyncSnapshot) (bool, error) {
	r.account.Extra[service.UpstreamModelSyncSnapshotKey] = *s
	return true, nil
}

func TestAccountHandlerGetAvailableModels_FollowUpstream(t *testing.T) {
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformAnthropic, service.PlatformGemini,
		service.PlatformGrok, service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepseek, service.PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			repo := &pickerSyncRepo{account: livePickerAccount(platform)}
			repo.account.Credentials["model_mapping"] = map[string]any{"alias": "grok-4.7", "stale": "gone", "old": "old"}
			calls := 0
			upstream := &pickerModelsUpstream{respond: func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodGet, req.Method)
				require.Equal(t, "models.example", req.URL.Host)
				data := "{\"data\":[{\"id\":\"grok-4.7\"}]}"
				if calls == 2 {
					data = "private-error"
				}
				if calls == 3 {
					data = "{\"data\":[{\"id\":\"grok-4.6\"}]}"
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data))}, nil
			}}
			test := service.NewAccountTestService(nil, nil, nil, nil, nil, upstream, &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}}, nil)
			syncer := service.NewAccountModelSyncService(repo, test)
			defer syncer.Stop()
			check := func(want []string) {
				before, err := json.Marshal(repo.account)
				require.NoError(t, err)
				count := calls
				router := pickerModelsRouter(repo.account, upstream)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/44/models", nil))
				require.Equal(t, http.StatusOK, rec.Code)
				require.NotContains(t, rec.Body.String(), "private-error")
				require.Equal(t, want, pickerModelIDs(t, rec))
				require.Equal(t, count, calls)
				after, err := json.Marshal(repo.account)
				require.NoError(t, err)
				require.Equal(t, before, after)
			}
			check([]string{})
			_, err := syncer.Sync(context.Background(), 44, true)
			require.NoError(t, err)
			check([]string{"alias", "grok-4.7"})
			_, err = syncer.Sync(context.Background(), 44, false)
			require.Error(t, err)
			check([]string{"alias", "grok-4.7"})
			_, err = syncer.Sync(context.Background(), 44, false)
			require.NoError(t, err)
			check([]string{"grok-4.6"})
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
