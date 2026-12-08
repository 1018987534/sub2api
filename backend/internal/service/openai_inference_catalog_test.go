package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type inferenceCatalogSyncRepo struct {
	intelligenceProtectionRepo
}

func (r *inferenceCatalogSyncRepo) ListDueModelSyncAccounts(context.Context, time.Time, int) ([]int64, error) {
	return nil, nil
}

func (r *inferenceCatalogSyncRepo) ApplyModelSync(_ context.Context, _ *Account, mapping map[string]string, snapshot *UpstreamModelSyncSnapshot) (bool, error) {
	a := &r.accounts[0]
	if mapping != nil {
		dbMapping := make(map[string]any, len(mapping))
		for from, to := range mapping {
			dbMapping[from] = to
		}
		a.Credentials["model_mapping"] = dbMapping
	}
	// Match the JSON representation loaded by the account repository.
	body, err := json.Marshal(snapshot)
	if err != nil {
		return false, err
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return false, err
	}
	a.Extra[UpstreamModelSyncSnapshotKey] = raw
	return true, nil
}

func TestInferenceCatalogIncidentReplay(t *testing.T) {
	const luna, sol = "gpt-5.6-luna", "gpt-6.1-sol"
	for _, tc := range []struct {
		name       string
		models     []string
		status     int
		mutate     func(*Account)
		wantAbsent bool
	}{
		{name: "live_omission", models: []string{sol}, status: 503, wantAbsent: true},
		{name: "live_listed", models: []string{sol, luna}, status: 503},
		{name: "unknown_catalog", status: 503},
		{name: "listed_bad_gateway", models: []string{sol, luna}, status: 502},
		{name: "rotated_key", models: []string{sol}, status: 503, mutate: func(a *Account) { a.Credentials["api_key"] = "fixture-rotated" }},
		{name: "unconfigured_alias", models: []string{sol}, status: 503, wantAbsent: true, mutate: func(a *Account) {
			delete(a.Credentials["model_mapping"].(map[string]any), luna)
		}},
		{name: "stale_catalog", models: []string{sol}, status: 503, mutate: func(a *Account) {
			a.Extra[UpstreamModelSyncSnapshotKey].(map[string]any)["last_success_at"] = time.Now().Add(-time.Hour).Format(time.RFC3339)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://example.com", "model_mapping": map[string]any{luna: sol}},
				Extra:       map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses", "manual_supplier_id": "fixture"}}
			repo := &inferenceCatalogSyncRepo{intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{a}}}}
			ctx := context.Background()
			if len(tc.models) != 0 {
				data := make([]map[string]string, 0, len(tc.models))
				for _, model := range tc.models {
					data = append(data, map[string]string{"id": model, "object": "model"})
				}
				body, err := json.Marshal(map[string]any{"data": data, "object": "list"})
				require.NoError(t, err)
				discovery := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}}
				sync := NewAccountModelSyncService(repo, &AccountTestService{httpUpstream: discovery, cfg: &config.Config{}})
				t.Cleanup(sync.Stop)
				_, err = sync.Sync(ctx, a.ID, true)
				require.NoError(t, err)
				require.Equal(t, http.MethodGet, discovery.lastReq.Method)
				require.Equal(t, "/v1/models", discovery.lastReq.URL.Path)
			}
			account := &repo.accounts[0]
			if tc.mutate != nil {
				tc.mutate(account)
			}
			gateway := &OpenAIGatewayService{}
			scheduler := &defaultOpenAIAccountScheduler{service: gateway}
			compatible, reason := scheduler.isAccountRequestCompatibleReason(ctx, account, OpenAIAccountScheduleRequest{RequestedModel: luna, RequiredCapability: OpenAIEndpointCapabilityResponses})
			if tc.wantAbsent {
				require.False(t, compatible)
				require.Equal(t, "upstream_model_not_listed", reason)
			} else {
				require.True(t, compatible, reason)
			}
		})
	}
}
