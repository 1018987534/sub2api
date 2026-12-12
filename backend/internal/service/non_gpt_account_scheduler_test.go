package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestNonGPTOfficialScorePrefersSpeedThenSupplierCost(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformDeepseek, PlatformGrok, PlatformKimi, PlatformAntigravity} {
		t.Run(platform, func(t *testing.T) {
			accounts := []*Account{
				{ID: 1, Platform: platform, Type: AccountTypeAPIKey, RateMultiplier: floatPtr(0.01)},
				{ID: 2, Platform: platform, Type: AccountTypeAPIKey, RateMultiplier: floatPtr(0.2)},
				{ID: 3, Platform: platform, Type: AccountTypeAPIKey, RateMultiplier: floatPtr(0.1)},
			}
			rl := &RateLimitService{}
			for i, ms := range []int{10000, 500, 500} {
				rl.nonGPTAccountRuntimeStats().report(accounts[i].ID, true, &ms)
			}
			order := rl.nonGPTAccountOrder(context.Background(), platform, accounts, nil)
			require.Equal(t, []int64{3, 2, 1}, []int64{order[0].ID, order[1].ID, order[2].ID})
		})
	}
}

func TestNonGPTCostUsesFreshSupplierRateThenSavedCostWithFees(t *testing.T) {
	now := time.Now()
	account := upstreamCostTestAccount(1, UpstreamBillingProbeStatusOK, 0.1, now.Add(-time.Minute), 30*time.Minute)
	account.Platform = PlatformDeepseek
	account.RateMultiplier = floatPtr(0.8)
	account.Extra["upstream_payment_fee_percent"] = 10.0
	want := account.ApplyUpstreamPaymentFee(0.1)
	rate, ok := nonGPTSchedulingRate(account, now)
	require.True(t, ok)
	require.Equal(t, want, rate)
	rate, ok = nonGPTSchedulingRate(account, now.Add(2*time.Hour))
	require.True(t, ok)
	require.Equal(t, account.BillingRateMultiplier(), rate)
	account.Extra = nil
	account.RateMultiplier = floatPtr(0)
	rate, ok = nonGPTSchedulingRate(account, now)
	require.True(t, ok)
	require.Zero(t, rate)
	account.Platform = PlatformOpenAI
	_, ok = nonGPTSchedulingRate(account, now)
	require.False(t, ok)
}

func TestNonGPTProfileIgnoresGPTSettingsAndKeepsOverflow(t *testing.T) {
	rl := newOpenAIAdvancedSchedulerRateLimitService("false")
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	repo := rl.settingService.settingRepo.(*openAIAdvancedSchedulerSettingRepoStub)
	repo.values[SettingKeyFirstTokenPriorityEnabled] = "true"
	repo.values[SettingKeyOpenAIAdvancedSchedulerWeightTTFT] = "0"
	repo.values[SettingKeyOpenAIAdvancedSchedulerWeightUpstreamCost] = "0"
	accounts := []*Account{
		{ID: 1, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, RateMultiplier: floatPtr(1)},
		{ID: 2, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, RateMultiplier: floatPtr(0.1)},
	}
	svc := &OpenAIGatewayService{rateLimitService: rl, cfg: &config.Config{}}
	scheduler := svc.accountSchedulerForPlatform(context.Background(), PlatformDeepseek).(*defaultOpenAIAccountScheduler)
	plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{Platform: PlatformDeepseek, UseUpstreamTokenCost: true}, accounts, nil)
	require.Equal(t, 1, plan.topK)
	require.Len(t, plan.selectionOrder, 2)
	require.Equal(t, int64(2), plan.selectionOrder[0].account.ID)
	require.NotSame(t, scheduler, svc.getOpenAIAccountScheduler(context.Background()))
	require.Nil(t, rl.nonGPTAccountOrder(context.Background(), PlatformOpenAI, accounts, nil))
}

func TestNonGPTForwardObservationDeduplicatesAndExcludesClientErrors(t *testing.T) {
	rl := &RateLimitService{}
	account := &Account{ID: 1, Platform: PlatformGemini}
	ctx, record := rl.trackNonGPTForward(context.Background(), nil, account)
	_, nested := rl.trackNonGPTForward(ctx, nil, account)
	ms := 300
	result := &ForwardResult{Stream: true, FirstTokenMs: &ms}
	nested(result, nil)
	_, _, sampled := rl.nonGPTAccountRuntimeStats().snapshot(1)
	require.False(t, sampled)
	record(result, nil)
	_, ttft, sampled := rl.nonGPTAccountRuntimeStats().snapshot(1)
	require.True(t, sampled)
	require.Equal(t, 300.0, ttft)
	_, record = rl.trackNonGPTForward(context.Background(), nil, account)
	record(nil, &UpstreamFailoverError{StatusCode: 500, ResponseBody: []byte(`{"error":{"code":"unsupported_model"}}`)})
	rate, _, _ := rl.nonGPTAccountRuntimeStats().snapshot(1)
	require.Zero(t, rate)
	record(nil, &UpstreamFailoverError{StatusCode: 503})
	rate, _, _ = rl.nonGPTAccountRuntimeStats().snapshot(1)
	require.InDelta(t, 0.2, rate, 0.00001)
	canceled, cancel := context.WithCancel(context.Background())
	_, record = rl.trackNonGPTForward(canceled, nil, &Account{ID: 2, Platform: PlatformGemini})
	cancel()
	record(result, context.Canceled)
	_, _, sampled = rl.nonGPTAccountRuntimeStats().snapshot(2)
	require.False(t, sampled)
}

func TestNonGPTDeepSeekActualSelectionAndFailover(t *testing.T) {
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	accounts := []Account{
		{ID: 1, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, RateMultiplier: floatPtr(1)},
		{ID: 2, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, RateMultiplier: floatPtr(0.1)},
	}
	rl := newOpenAIAdvancedSchedulerRateLimitService("false")
	svc := &OpenAIGatewayService{accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cfg: &config.Config{}, rateLimitService: rl}
	selectAccount := func(excluded map[int64]struct{}) int64 {
		result, _, err := svc.SelectAccountWithSchedulerForCapability(context.Background(), nil, "", "", "deepseek-flash", excluded, OpenAIUpstreamTransportAny, "", false, false, true, PlatformDeepseek)
		require.NoError(t, err)
		if result.ReleaseFunc != nil {
			defer result.ReleaseFunc()
		}
		return result.Account.ID
	}
	require.Equal(t, int64(2), selectAccount(nil))
	require.Equal(t, int64(1), selectAccount(map[int64]struct{}{2: {}}))
	// A very slow cheap account must lose to the fast account.
	for i, ms := range []int{300, 10000} {
		svc.ReportOpenAIAccountScheduleResult(&accounts[i], "deepseek-flash", true, &ms)
	}
	require.Equal(t, int64(1), selectAccount(nil))
	// Invalid requests and cancellations cannot penalize a supplier.
	svc.ReportOpenAIAccountScheduleResult(&accounts[0], "deepseek-flash", false, nil, context.Canceled)
	rate, _, _ := rl.nonGPTAccountRuntimeStats().snapshot(1)
	require.Zero(t, rate)
	require.Nil(t, svc.getOpenAIAccountScheduler(context.Background()), "GPT advanced scheduler remains disabled")
}

func TestNonGPTLegacyGatewayMetricsKeepSamplesIsolated(t *testing.T) {
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	rl := newOpenAIAdvancedSchedulerRateLimitService("true")
	svc := &OpenAIGatewayService{rateLimitService: rl, cfg: &config.Config{}}
	gpt := svc.getOpenAIAccountScheduler(context.Background()).(*defaultOpenAIAccountScheduler)
	nonGPT := svc.accountSchedulerForPlatform(context.Background(), PlatformDeepseek).(*defaultOpenAIAccountScheduler)
	ms := 500
	gpt.ReportResult(1, true, &ms)
	nonGPT.ReportResult(2, false, nil)
	_, _, sampled := gpt.stats.snapshot(2)
	require.False(t, sampled)
	require.Equal(t, 1, gpt.SnapshotMetrics().RuntimeStatsAccountCount)
	require.Equal(t, 1, nonGPT.SnapshotMetrics().RuntimeStatsAccountCount)
	require.Equal(t, 2, svc.SnapshotOpenAIAccountSchedulerMetrics().RuntimeStatsAccountCount)
}
