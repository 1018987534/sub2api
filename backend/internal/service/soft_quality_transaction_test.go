//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestSoftQualitySchedulingTransaction(t *testing.T) {
	for _, cost := range []bool{false, true} {
		t.Run(fmt.Sprintf("cost_priority_%t", cost), func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			group := &Group{ID: 98, Name: "不降智-特价", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
			ctx := context.WithValue(context.Background(), ctxkey.Group, group)
			backup, normal := cacheRateTestAccount(1), cacheRateTestAccount(2)
			for _, a := range []*Account{backup, normal} {
				a.GroupIDs = []int64{98}
				a.Groups = []*Group{group}
			}
			generation := time.Now().Add(20 * time.Minute).Format(time.RFC3339Nano)
			backup.Extra = map[string]any{intelligencePauseUntilKey: generation, intelligenceRecoveryRequiredKey: true, intelligenceProtectedGroupsKey: []int64{98}}
			repo := &schedulerTestOpenAIAccountRepo{accounts: []Account{*backup, *normal}}
			snapshot := &openAISnapshotCacheStub{snapshotAccounts: []*Account{backup, normal}, accountsByID: map[int64]*Account{1: backup, 2: normal}}
			settings := &fastPoolPrioritySettingsRepo{openAIAdvancedSchedulerSettingRepoStub: openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyTotalDurationPriorityEnabled: "true"}}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, schedulerSnapshot: NewSchedulerSnapshotService(snapshot, nil, repo, nil, nil), rateLimitService: &RateLimitService{settingService: NewSettingService(settings, nil)}}
			if cost {
				_, err := svc.rateLimitService.settingService.UpdateFastPoolCostEffectivenessGroup(ctx, group.ID, true)
				require.NoError(t, err)
			}
			choose := func(label string, excluded map[int64]struct{}, want int64) {
				result, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &group.ID, "", "", "gpt-6.2-sol", excluded, OpenAIUpstreamTransportHTTPSSE, OpenAIEndpointCapabilityResponses, false, false, false)
				got := int64(0)
				if result != nil && result.Account != nil {
					got = result.Account.ID
					if result.ReleaseFunc != nil {
						result.ReleaseFunc()
					}
				}
				fmt.Printf("soft_quality cost=%t scenario=%s selected=%d error=%t\n", cost, label, got, err != nil)
				if want > 0 {
					require.NoError(t, err)
					require.Equal(t, want, got)
				} else {
					require.ErrorIs(t, err, ErrNoAvailableAccounts)
				}
			}
			choose("normal_available", nil, 2)
			choose("normal_failed", map[int64]struct{}{2: {}}, 1)
			choose("all_failed", map[int64]struct{}{1: {}, 2: {}}, 0)
			choose("normal_returns", nil, 2)
			backup.Extra[intelligenceAllowedGroupsKey] = []int64{group.ID}
			choose("legacy_sole_exemption", nil, 2)
			normal.Extra = map[string]any{intelligencePauseUntilKey: generation, intelligenceRecoveryRequiredKey: true, intelligenceProtectedGroupsKey: []int64{group.ID}}
			repo.accounts[1].Extra = normal.Extra
			result, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &group.ID, "", "", "gpt-6.2-sol", nil, OpenAIUpstreamTransportHTTPSSE, OpenAIEndpointCapabilityResponses, false, false, false)
			require.NoError(t, err, "an all-degraded group must still serve requests")
			require.NotNil(t, result)
			fmt.Printf("soft_quality cost=%t scenario=all_degraded selected=%d error=false\n", cost, result.Account.ID)
			if result.ReleaseFunc != nil {
				result.ReleaseFunc()
			}
			require.Equal(t, generation, backup.GetExtraString(intelligencePauseUntilKey))
			require.True(t, intelligenceIsolationActive(backup, time.Now()))
		})
	}
}

func TestSoftQualityNoAutomaticInferencePause(t *testing.T) {
	a := cacheRateTestAccount(3)
	limiter := NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: limiter}
	model := "gpt-6.2-sol"
	for range 4 {
		svc.handleOpenAIAccountUpstreamError(context.Background(), a, 503, nil, []byte(`{"error":{"type":"api_error","message":"Service temporarily unavailable"}}`), model)
	}
	scheduler := &defaultOpenAIAccountScheduler{service: svc}
	compatible, reason := scheduler.isAccountRequestCompatibleReason(context.Background(), a, OpenAIAccountScheduleRequest{RequestedModel: model, RequiredCapability: OpenAIEndpointCapabilityResponses})
	fmt.Printf("soft_quality repeated_503 compatible=%t reason=%s\n", compatible, reason)
	require.True(t, compatible, reason)
}

func TestSoftQualityPinnedContinuation(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		t.Run(fmt.Sprintf("advanced_%t", advanced), func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			if advanced {
				EnableOpenAIAdvancedSchedulerStickyWeightedForTest(t)
			}
			group := &Group{ID: 38110, Name: "不降智-会话", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
			ctx := context.WithValue(context.Background(), ctxkey.Group, group)
			accounts := newLegacySchedulerDecisionTestAccounts(group.ID, true)
			accounts[1].Extra[intelligencePauseUntilKey] = time.Now().Add(20 * time.Minute).Format(time.RFC3339Nano)
			accounts[1].Extra[intelligenceRecoveryRequiredKey] = true
			accounts[1].Extra[intelligenceProtectedGroupsKey] = []int64{group.ID}
			svc := newLegacySchedulerDecisionTestService(accounts, true, schedulerTestConcurrencyCache{})
			require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, group.ID, "resp_quality_owner", 38102, time.Hour))
			result, decision, err := svc.SelectAccountWithSchedulerForCapability(ctx, &group.ID, "resp_quality_owner", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, false, true)
			require.NoError(t, err)
			require.NotNil(t, result)
			defer releaseLegacySchedulerDecisionSelection(result)
			fmt.Printf("soft_quality pinned advanced=%t selected=%d owner_hit=%t\n", advanced, result.Account.ID, decision.StickyPreviousHit)
			require.Equal(t, int64(38102), result.Account.ID)
			require.True(t, decision.StickyPreviousHit)
		})
	}
}
