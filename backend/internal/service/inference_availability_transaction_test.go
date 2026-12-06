package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestInferenceAvailabilityTransaction(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	group := &Group{ID: 98, Name: "不降智-特价", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	model := "gpt-6.2-sol"
	xiaobai, qiao := cacheRateTestAccount(1), cacheRateTestAccount(2)
	for _, account := range []*Account{xiaobai, qiao} {
		account.GroupIDs = []int64{98}
		account.Groups = []*Group{group}
	}
	generation := time.Now().Add(20 * time.Minute).Format(time.RFC3339Nano)
	xiaobai.Extra = map[string]any{intelligencePauseUntilKey: generation, intelligenceRecoveryRequiredKey: true, intelligenceProtectedGroupsKey: []int64{98}}
	repo := &schedulerTestOpenAIAccountRepo{accounts: []Account{*xiaobai, *qiao}}
	cache := &openAISnapshotCacheStub{snapshotAccounts: []*Account{xiaobai, qiao}, accountsByID: map[int64]*Account{1: xiaobai, 2: qiao}}
	settings := &fastPoolPrioritySettingsRepo{openAIAdvancedSchedulerSettingRepoStub: openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyTotalDurationPriorityEnabled: "true"}}}
	gateway := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, schedulerSnapshot: NewSchedulerSnapshotService(cache, nil, repo, nil, nil), rateLimitService: &RateLimitService{settingService: NewSettingService(settings, nil)}}
	failedAt := time.Now().Add(-90 * time.Second)
	for i := 0; i < 3; i++ {
		gateway.recordOpenAIAccountModelTransientFailure(qiao, model, failedAt.Add(time.Duration(i)*time.Second))
	}
	result, _, err := gateway.SelectAccountWithSchedulerForCapability(ctx, &group.ID, "", "", model, nil, OpenAIUpstreamTransportHTTPSSE, OpenAIEndpointCapabilityResponses, false, false, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	defer result.ReleaseFunc()
	t.Logf("group=98 selected_account=%d qiao_runtime_blocked=%v xiaobai_still_isolated=%v", result.Account.ID, gateway.isOpenAIAccountModelRuntimeBlocked(qiao, model), intelligenceIsolationActive(xiaobai, time.Now()))
	require.Equal(t, xiaobai.ID, result.Account.ID, "a failed upstream must not regain capacity merely because 45 seconds elapsed")
	require.Equal(t, generation, xiaobai.GetExtraString(intelligencePauseUntilKey))
	require.True(t, gateway.intelligenceAccountBlockedForGroup(ctx, xiaobai, &group.ID, time.Now()), "fallback must not clear shared intelligence isolation")
}
