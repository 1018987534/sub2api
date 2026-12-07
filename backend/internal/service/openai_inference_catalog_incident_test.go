package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// These credential-free fixtures retain the observed directory, mapping,
// actual Responses model, error body and pre-existing incident dimensions.
func TestInferenceCatalogCapturedIncidentReplay(t *testing.T) {
	var inputs []struct {
		AccountID     int64           `json:"account_id"`
		Model         string          `json:"model"`
		BaseURL       string          `json:"base_url"`
		Mapping       map[string]any  `json:"mapping"`
		Catalog       json.RawMessage `json:"catalog"`
		Error         json.RawMessage `json:"error"`
		FailureStreak int             `json:"failure_streak"`
		WantAbsent    bool            `json:"want_absent"`
	}
	fixture := os.Getenv("INFERENCE_CATALOG_INCIDENT_FIXTURE")
	if fixture == "" {
		fixture = "testdata/inference_catalog_incidents.json"
	}
	raw, err := os.ReadFile(fixture)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &inputs))
	require.Len(t, inputs, 2)
	for _, input := range inputs {
		t.Run(fmt.Sprint(input.AccountID), func(t *testing.T) {
			now := time.Now()
			account := &Account{ID: input.AccountID, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-key", "base_url": input.BaseURL, "model_mapping": input.Mapping},
				Extra:       map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses", UpstreamModelSyncEnabledKey: true}}
			models := verifiedOpenAIInferenceCatalogModels(input.Catalog)
			require.NotEmpty(t, models)
			account.Extra[UpstreamModelSyncSnapshotKey] = UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now, InferenceCatalog: &OpenAIInferenceCatalog{Binding: openAIInferenceCatalogBinding(account), Models: models}}
			key := InferenceHealthKey{AccountID: account.ID, Model: input.Model, Protocol: "responses"}
			incident := InferenceHealthState{InferenceHealthKey: key, FailureStreak: input.FailureStreak, Open: true, StatusCode: 503, Generation: "captured-incident"}
			cache := &modelCapabilityHealthCache{inferenceHealthTestCache: inferenceHealthTestCache{states: map[int64][]InferenceHealthState{account.ID: {incident}}}, seen: map[InferenceHealthKey]map[string]bool{}}
			rate := NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
			rate.firstTokenLatencyStatsCache = cache
			repo := &schedulerTestOpenAIAccountRepo{accounts: []Account{*account}}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(input.Error)))}}
			gateway := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, rateLimitService: rate, httpUpstream: upstream}
			scheduler := &defaultOpenAIAccountScheduler{service: gateway}
			ctx := context.Background()
			req := OpenAIAccountScheduleRequest{RequestedModel: input.Model, RequiredCapability: OpenAIEndpointCapabilityResponses}
			_, reason := scheduler.isAccountRequestCompatibleReason(ctx, account, req)
			req.RequestedModel = "gpt-6.1-sol"
			other, _ := scheduler.isAccountRequestCompatibleReason(ctx, account, req)
			for i := range 3 {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Set("inference_health_request_id", fmt.Sprintf("captured-request-%d", i))
				gateway.handleOpenAIAccountUpstreamError(ctx, account, 503, nil, input.Error, input.Model)
				gateway.observeInferenceHealth(ctx, c, account, input.Model, "responses", nil, &UpstreamFailoverError{StatusCode: 503, ResponseBody: input.Error})
			}
			local := gateway.isOpenAIAccountModelRuntimeBlocked(account, input.Model)
			outcome := gateway.runInferenceHealthProbe(ctx, incident)
			metrics := []AccountFirstTokenLatencyMetric{{AccountID: account.ID}}
			require.NoError(t, rate.annotateInferenceHealth(ctx, metrics, map[int64]*Account{account.ID: account}))
			fmt.Printf("captured account=%d model=%s selection=%s other_model=%t failures=%d local_cooldown=%t probe=%s inference_post=%t dashboard=%t stored_open=%t stored_streak=%d\n",
				account.ID, input.Model, reason, other, len(cache.seen[key]), local, outcome, upstream.lastReq != nil, metrics[0].InferenceUnhealthy, cache.get(key).Open, cache.get(key).FailureStreak)
			require.True(t, other)
			require.True(t, cache.get(key).Open, "no synthetic recovery")
			if input.WantAbsent {
				require.Equal(t, "upstream_model_not_listed", reason)
				require.Empty(t, cache.seen[key])
				require.False(t, local)
				require.Equal(t, "model_not_listed", outcome)
				require.Nil(t, upstream.lastReq)
				require.False(t, metrics[0].InferenceUnhealthy)
				require.Equal(t, incident, cache.get(key), "capability rejection must preserve the complete real incident")
			} else {
				require.Equal(t, "inference_unhealthy", reason)
				require.Len(t, cache.seen[key], 3)
				require.True(t, local)
				require.Equal(t, "failure", outcome)
				require.NotNil(t, upstream.lastReq)
				require.True(t, metrics[0].InferenceUnhealthy)
			}
		})
	}
}
