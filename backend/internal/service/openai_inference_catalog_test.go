package service

import (
	"context"
	"encoding/json"
	"fmt"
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
	const unavailable = `{"error":{"type":"api_error","message":"Service temporarily unavailable"}}`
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
			key := InferenceHealthKey{AccountID: account.ID, Model: luna, Protocol: "responses"}
			claim := InferenceHealthState{InferenceHealthKey: key, FailureStreak: 3, Open: true, StatusCode: tc.status}
			cache := &inferenceHealthTestCache{states: map[int64][]InferenceHealthState{account.ID: {claim}}}
			rate := &RateLimitService{firstTokenLatencyStatsCache: cache}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: tc.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(unavailable))}}
			gateway := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, rateLimitService: rate, httpUpstream: upstream}
			scheduler := &defaultOpenAIAccountScheduler{service: gateway}
			req := OpenAIAccountScheduleRequest{RequestedModel: luna, RequiredCapability: OpenAIEndpointCapabilityResponses}
			_, reason := scheduler.isAccountRequestCompatibleReason(ctx, account, req)
			req.RequestedModel = sol
			solOK, _ := scheduler.isAccountRequestCompatibleReason(ctx, account, req)
			gateway.observeInferenceHealth(ctx, nil, account, luna, "responses", nil, &UpstreamFailoverError{StatusCode: tc.status, ResponseBody: []byte(unavailable)})
			outcome := gateway.runInferenceHealthProbe(ctx, claim)
			metrics := []AccountFirstTokenLatencyMetric{{AccountID: account.ID}}
			require.NoError(t, rate.annotateInferenceHealth(ctx, metrics, map[int64]*Account{account.ID: account}))
			fmt.Printf("catalog_case=%s status=%d luna=%s sol=%t failures=%d probe=%s inference_post=%t dashboard=%t stored_open=%t\n",
				tc.name, tc.status, reason, solOK, cache.failures, outcome, upstream.lastReq != nil, metrics[0].InferenceUnhealthy, cache.states[account.ID][0].Open)
			require.True(t, solOK)
			require.True(t, cache.states[account.ID][0].Open, "no synthetic recovery")
			if tc.wantAbsent {
				require.Equal(t, "upstream_model_not_listed", reason)
				require.Zero(t, cache.failures)
				require.Equal(t, "model_not_listed", outcome)
				require.Nil(t, upstream.lastReq)
				require.False(t, metrics[0].InferenceUnhealthy)
			} else {
				require.Equal(t, "inference_unhealthy", reason)
				require.Equal(t, 1, cache.failures)
				require.Equal(t, "failure", outcome)
				require.NotNil(t, upstream.lastReq)
				require.True(t, metrics[0].InferenceUnhealthy)
			}
		})
	}
}
