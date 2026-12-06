package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type inferenceHealthTestCache struct {
	staticFirstTokenLatencyStatsCache
	states    map[int64][]InferenceHealthState
	failures  int
	successes int
}

func (c *inferenceHealthTestCache) RecordInferenceFailure(_ context.Context, _ InferenceHealthKey, _ string, _ int, _ time.Duration) (InferenceHealthState, error) {
	c.failures++
	return InferenceHealthState{}, nil
}
func (c *inferenceHealthTestCache) RecordInferenceSuccess(context.Context, InferenceHealthKey) error {
	c.successes++
	return nil
}
func (c *inferenceHealthTestCache) GetInferenceHealth(context.Context, []int64) (map[int64][]InferenceHealthState, error) {
	return c.states, nil
}
func (c *inferenceHealthTestCache) ClaimInferenceHealthProbes(context.Context, int, time.Duration) ([]InferenceHealthState, error) {
	return nil, nil
}
func (c *inferenceHealthTestCache) CompleteInferenceHealthProbe(context.Context, InferenceHealthState, string) (InferenceHealthState, error) {
	return InferenceHealthState{}, nil
}

func TestInferenceHealthSharedCircuitDrivesGroupFallbackAndRecovery(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	group := &Group{ID: 98, Name: "不降智-特价", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	model := "gpt-6.2-sol"
	xiaobai, qiao := cacheRateTestAccount(1), cacheRateTestAccount(2)
	for _, a := range []*Account{xiaobai, qiao} {
		a.GroupIDs = []int64{98}
		a.Groups = []*Group{group}
		now := time.Now()
		a.LastUsedAt = &now
	}
	pause := time.Now().Add(20 * time.Minute).Format(time.RFC3339Nano)
	xiaobai.Extra = map[string]any{intelligencePauseUntilKey: pause, intelligenceRecoveryRequiredKey: true, intelligenceProtectedGroupsKey: []int64{98}}
	repo := &schedulerTestOpenAIAccountRepo{accounts: []Account{*xiaobai, *qiao}}
	snapshot := &openAISnapshotCacheStub{snapshotAccounts: []*Account{xiaobai, qiao}, accountsByID: map[int64]*Account{1: xiaobai, 2: qiao}}
	settings := &fastPoolPrioritySettingsRepo{openAIAdvancedSchedulerSettingRepoStub: openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyTotalDurationPriorityEnabled: "true"}}}
	health := &inferenceHealthTestCache{states: map[int64][]InferenceHealthState{}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, schedulerSnapshot: NewSchedulerSnapshotService(snapshot, nil, repo, nil, nil), rateLimitService: &RateLimitService{settingService: NewSettingService(settings, nil), firstTokenLatencyStatsCache: health}}
	choose := func(want int64) {
		t.Helper()
		result, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &group.ID, "", "", model, nil, OpenAIUpstreamTransportHTTPSSE, OpenAIEndpointCapabilityResponses, false, false, false)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, want, result.Account.ID)
		result.ReleaseFunc()
	}
	choose(2)
	health.states[2] = []InferenceHealthState{{InferenceHealthKey: InferenceHealthKey{AccountID: 2, Model: model, Protocol: "responses"}, Open: true, NextProbeAt: time.Now().Add(-time.Minute)}}
	choose(1)
	require.Equal(t, pause, xiaobai.GetExtraString(intelligencePauseUntilKey))
	require.True(t, intelligenceIsolationActive(xiaobai, time.Now()))
	alternative, err := svc.intelligenceGroupHasAlternative(ctx, group, 1, model, 0)
	require.NoError(t, err)
	require.False(t, alternative)
	health.states[2][0].Model = "gpt-6.1-sol"
	choose(2)
	health.states[2][0].Model = model
	health.states[2][0].Protocol = "chat_completions"
	choose(2)
	health.states[2] = nil
	choose(2)
	require.True(t, intelligenceIsolationActive(xiaobai, time.Now()), "health recovery must not release shared quality isolation")
}

func TestInferenceHealthFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"provider502", &UpstreamFailoverError{StatusCode: 502, Scope: GatewayFailureScopeProvider}, true},
		{"503", &UpstreamFailoverError{StatusCode: 503}, true},
		{"parameter", &UpstreamFailoverError{StatusCode: 400}, false},
		{"quota", &UpstreamFailoverError{StatusCode: 429}, false},
		{"request_capacity", &UpstreamFailoverError{StatusCode: 503, RequestScopedTransient: true}, false},
		{"cancel", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, got := classifyOpenAIInferenceHealthFailure(tc.err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestInferenceHealthRecoveryRequiresCompletedResponseAndPreservesQuality(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"completed", `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":1,"output_tokens":1}}}

`, "success", 200},
		{"partial", `data: {"type":"response.output_text.delta","delta":"OK"}

`, "failure", 200},
		{"upstream502", `{"error":{"message":"bad gateway"}}`, "failure", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pause := time.Now().Add(20 * time.Minute).Format(time.RFC3339Nano)
			account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "sk-fixture", "base_url": "https://example.com", "model_mapping": map[string]any{"gpt-6.2-sol": "wrong-double-mapping"}}, Extra: map[string]any{"use_responses_api": true, intelligencePauseUntilKey: pause, intelligenceRecoveryRequiredKey: true}}
			repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{account}}}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(tc.body))}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}
			result := svc.runInferenceHealthProbe(context.Background(), InferenceHealthState{InferenceHealthKey: InferenceHealthKey{AccountID: 1, Model: "gpt-6.2-sol", Protocol: "responses"}})
			require.Equal(t, tc.want, result)
			require.True(t, intelligenceIsolationActive(&repo.accounts[0], time.Now()))
			require.NotNil(t, upstream.lastReq)
			body, err := io.ReadAll(upstream.lastReq.Body)
			require.NoError(t, err)
			require.NotContains(t, string(body), "wrong-double-mapping")
		})
	}
}

func TestInferenceHealthMetricsExplainFallbackPerGroup(t *testing.T) {
	model := "gpt-6.2-sol"
	qiao, xiaobai := cacheRateTestAccount(2), cacheRateTestAccount(1)
	cache := &inferenceHealthTestCache{states: map[int64][]InferenceHealthState{2: {{InferenceHealthKey: InferenceHealthKey{AccountID: 2, Model: model, Protocol: "responses"}, Open: true}}}}
	svc := &RateLimitService{firstTokenLatencyStatsCache: cache}
	metrics := []AccountFirstTokenLatencyMetric{{AccountID: 1, Groups: []AccountFirstTokenLatencyGroup{{GroupID: 98, IntelligenceBlocked: true}, {GroupID: 103, IntelligenceBlocked: true, CostEffectivenessEnabled: true}}}, {AccountID: 2, Groups: []AccountFirstTokenLatencyGroup{{GroupID: 98}, {GroupID: 103}}}}
	require.NoError(t, svc.annotateInferenceHealth(context.Background(), metrics, map[int64]*Account{1: xiaobai, 2: qiao}))
	require.True(t, metrics[1].InferenceUnhealthy)
	require.True(t, metrics[0].Groups[0].IntelligenceFallback)
	require.Equal(t, []string{model}, metrics[0].Groups[0].FallbackModels)
	require.False(t, metrics[0].Groups[1].IntelligenceFallback)
}
