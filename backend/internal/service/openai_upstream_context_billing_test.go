//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUpstreamContextBillingDefaultValidationAndPersistence(t *testing.T) {
	for _, kind := range []string{AccountTypeAPIKey, AccountTypeOAuth, AccountTypeSetupToken} {
		a := &Account{Platform: PlatformOpenAI, Type: kind}
		require.True(t, a.IsOpenAIUpstreamLongContextBillingEnabled())
		a.Extra = map[string]any{openAIUpstreamLongContextBillingEnabledKey: false}
		require.False(t, a.IsOpenAIUpstreamLongContextBillingEnabled())
		next, err := normalizeOpenAILongContextBillingUpdateExtra(a, &UpdateAccountInput{Extra: map[string]any{"other": true}})
		require.NoError(t, err)
		require.Equal(t, false, next[openAIUpstreamLongContextBillingEnabledKey])
	}
	for _, invalid := range []any{"false", 0, nil} {
		require.Error(t, ValidateOpenAILongContextBillingExtra(PlatformOpenAI, map[string]any{openAIUpstreamLongContextBillingEnabledKey: invalid}))
	}
	for _, enabled := range []bool{true, false} {
		require.NoError(t, ValidateOpenAILongContextBillingExtra(PlatformOpenAI, map[string]any{openAIUpstreamLongContextBillingEnabledKey: enabled}))
	}
}

func TestUpstreamContextBillingOnlyAccountCost(t *testing.T) {
	for _, model := range []string{"gpt-6.1-sol", "gpt-6.2-sol"} {
		for _, kind := range []string{AccountTypeAPIKey, AccountTypeOAuth, AccountTypeSetupToken} {
			for _, enabled := range []bool{true, false} {
				for _, tier := range []string{"default", "priority"} {
					for _, applyCustomerPricing := range []bool{false, true} {
						t.Run(fmt.Sprintf("%s/%s/%t/%s/reuse=%t", model, kind, enabled, tier, applyCustomerPricing), func(t *testing.T) {
							repo := &openAIRecordUsageLogRepoStub{inserted: true}
							user := &openAIRecordUsageUserRepoStub{}
							svc := newOpenAIRecordUsageServiceForTest(repo, user, &openAIRecordUsageSubRepoStub{}, nil)
							svc.channelService = newTestChannelServiceForStats(t, &Channel{ID: 1, Status: StatusActive, ApplyPricingToAccountStats: applyCustomerPricing}, 1, PlatformOpenAI)
							key := openAIRecordUsageAPIKeyWithGroup(svc, 1, true)
							key.GroupID = i64p(1)
							key.Group.Platform = PlatformOpenAI
							key.Group.RateMultiplier = 1.1
							err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "cost-split", Model: "public", UpstreamModel: model, BillingModel: model, ServiceTier: &tier, Usage: OpenAIUsage{InputTokens: 300000, OutputTokens: 2000}, Duration: time.Second}, APIKey: key, User: &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: kind, RateMultiplier: f64p(0.5), Extra: map[string]any{openAILongContextBillingEnabledKey: true, openAIUpstreamLongContextBillingEnabledKey: enabled}}})
							require.NoError(t, err)
							scale := 1.
							if tier == "priority" {
								scale = 2
							}
							require.InDelta(t, 1.23*scale, repo.lastLog.TotalCost, 1e-12)
							require.InDelta(t, 1.23*1.1*scale, repo.lastLog.ActualCost, 1e-12)
							require.InDelta(t, repo.lastLog.ActualCost, user.lastAmount, 1e-12)
							require.True(t, repo.lastLog.LongContextBillingApplied)
							require.NotNil(t, repo.lastLog.AccountStatsCost)
							want := 1.23
							if !enabled {
								want = .62
							}
							require.InDelta(t, want*scale, *repo.lastLog.AccountStatsCost, 1e-12)
							require.InDelta(t, .5, *repo.lastLog.AccountRateMultiplier, 1e-12)
							schedule, err := svc.billingService.ResolveContextPricingSchedule(context.Background(), svc.resolver, ContextPricingScheduleInput{Model: model})
							require.NoError(t, err)
							require.Greater(t, len(schedule.Tiers), 1)
						})
					}
				}
			}
		}
	}
}

func TestUpstreamContextBillingExactModelsAndParent(t *testing.T) {
	for _, tc := range []struct {
		upstream string
		want     bool
	}{{"gpt-6.1-sol", true}, {"gpt-6.2-sol-max", true}, {"openai/GPT_6.1_SOL-high", true}, {"gpt-6.2-astra", false}, {"gpt-6.3-astra", false}, {"gpt-6-sol", false}, {"gpt-6.1-sol-preview", false}} {
		require.Equal(t, tc.want, openAIUpstreamSolLongContextModel(&OpenAIForwardResult{Model: "gpt-6.1-sol", UpstreamModel: tc.upstream}))
	}
	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	parentID := int64(4)
	svc.accountRepo = &openAIRecordUsageAccountRepoStub{account: &Account{ID: parentID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{openAILongContextBillingEnabledKey: true, openAIUpstreamLongContextBillingEnabledKey: false}}}
	key := openAIRecordUsageAPIKeyWithGroup(svc, 1, true)
	key.GroupID = i64p(1)
	key.Group.RateMultiplier = 1
	key.Group.Platform = PlatformOpenAI
	svc.channelService = newTestChannelServiceForStats(t, &Channel{ID: 1, Status: StatusActive, ApplyPricingToAccountStats: true}, 1, PlatformOpenAI)
	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "shadow-cost", Model: "gpt-6.2-sol", UpstreamModel: "gpt-6.2-sol", Usage: OpenAIUsage{InputTokens: 300000, OutputTokens: 2000}, Duration: time.Second}, APIKey: key, User: &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: &parentID, QuotaDimension: QuotaDimensionSpark}})
	require.NoError(t, err)
	require.InDelta(t, 1.23, repo.lastLog.TotalCost, 1e-12)
	require.NotNil(t, repo.lastLog.AccountStatsCost)
	require.InDelta(t, .62, *repo.lastLog.AccountStatsCost, 1e-12)
}

func TestUpstreamContextBillingAtomicQuotaAndExplicitCustomerIntervals(t *testing.T) {
	for _, intervals := range []bool{false, true} {
		for _, enabled := range []bool{true, false} {
			repo := &openAIRecordUsageLogRepoStub{inserted: true}
			bill := &openAIRecordUsageBillingRepoStub{}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(repo, bill, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			key := openAIRecordUsageAPIKeyWithGroup(svc, 1, true)
			key.GroupID = i64p(1)
			key.Group.Platform = PlatformOpenAI
			key.Group.RateMultiplier = 1.1
			if intervals {
				lo := 272000
				input, output, longInput, longOutput := 2e-6, 10e-6, 4e-6, 15e-6
				key.Group.ModelPricing = []ChannelModelPricing{{Models: []string{"gpt-6.2-sol"}, BillingMode: BillingModeToken, InputPrice: &input, OutputPrice: &output, Intervals: []PricingInterval{{MinTokens: 0, MaxTokens: &lo, InputPrice: &input, OutputPrice: &output}, {MinTokens: lo, MaxTokens: nil, InputPrice: &longInput, OutputPrice: &longOutput}}}}
			}
			err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: fmt.Sprintf("quota-split-%t-%t", intervals, enabled), Model: "gpt-6.2-sol", UpstreamModel: "gpt-6.2-sol", Usage: OpenAIUsage{InputTokens: 300000, OutputTokens: 2000}, Duration: time.Second}, APIKey: key, User: &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: f64p(.5), Extra: map[string]any{"quota_limit": 20.0, openAILongContextBillingEnabledKey: true, openAIUpstreamLongContextBillingEnabledKey: enabled}}})
			require.NoError(t, err)
			require.InDelta(t, 1.23, repo.lastLog.TotalCost, 1e-12)
			want := 1.23
			if !enabled {
				want = .62
			}
			require.InDelta(t, want*.5, bill.lastCmd.AccountQuotaCost, 1e-12)
			if !enabled {
				require.NotNil(t, repo.lastLog.AccountStatsCost)
				require.InDelta(t, want, *repo.lastLog.AccountStatsCost, 1e-12)
			} else {
				require.Nil(t, repo.lastLog.AccountStatsCost)
			}
			require.InDelta(t, 1.23*1.1, bill.lastCmd.BalanceCost, 1e-12)
			require.True(t, key.Group.LongContextPricingEnabled)
		}
	}
}
