package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Regression for usage 4482686: an unsolicited upstream priority response must
// not double the account's base quote while the customer pays the Standard quote.
func TestOpenAIGatewayServiceRecordUsage_AccountCostSharesCustomerQuote(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.resolver = NewModelPricingResolver(nil, svc.billingService)
	inputPrice, outputPrice, cacheReadPrice := 4e-6, 15e-6, 0.2e-6
	group := &Group{ID: 5, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 0.09,
		ModelPricing: []ChannelModelPricing{{Models: []string{"gpt-6.1-sol"}, BillingMode: BillingModeToken, InputPrice: &inputPrice, OutputPrice: &outputPrice, CacheReadPrice: &cacheReadPrice}},
	}
	accountMultiplier := 0.06
	account := &Account{ID: 12464, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &accountMultiplier, Extra: map[string]any{"quota_limit": 20.0}}
	ctx := withOpenAIFastPolicyContext(context.Background(), &OpenAIFastPolicySettings{BillingFollowUpstreamTier: true})
	err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{RequestID: "cost-alignment-4482686", Model: "gpt-6.1-sol", UpstreamResponseServiceTier: "priority",
			Usage: OpenAIUsage{InputTokens: 68525 + 387690, OutputTokens: 5514, CacheReadInputTokens: 387690}, Duration: time.Second},
		APIKey: &APIKey{ID: 1, GroupID: &group.ID, Group: group}, User: &User{ID: 790}, Account: account,
	})
	require.NoError(t, err)
	log := usageRepo.lastLog
	require.NotNil(t, log)
	accountBase := log.TotalCost
	if log.AccountStatsCost != nil {
		accountBase = *log.AccountStatsCost
	}
	t.Logf("customer_base=%.8f user_multiplier=%.2f user_charge=%.8f account_base=%.8f account_multiplier=%.2f account_estimate=%.8f quota_debit=%.8f",
		log.TotalCost, log.RateMultiplier, log.ActualCost, accountBase, accountMultiplier, accountBase*accountMultiplier, billingRepo.lastCmd.AccountQuotaCost)
	require.InDelta(t, 0.434348, log.TotalCost, 1e-12)
	require.InDelta(t, 0.03909132, log.ActualCost, 1e-12)
	require.InDelta(t, log.ActualCost, billingRepo.lastCmd.BalanceCost, 1e-12)
	require.InDelta(t, log.TotalCost, accountBase, 1e-12)
	require.InDelta(t, 0.02606088, billingRepo.lastCmd.AccountQuotaCost, 1e-12)
}

func TestOpenAIGatewayServiceRecordUsage_AccountStatsUsesCustomerTierAndKeepsExplicitRules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		applyPricing  bool
		freeFast      bool
		explicitPrice bool
	}{
		{name: "channel_customer_quote", applyPricing: true},
		{name: "catalog_customer_tier"},
		{name: "catalog_free_fast_customer_tier", freeFast: true},
		{name: "explicit_account_price", applyPricing: true, explicitPrice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			billingRepo := &openAIRecordUsageBillingRepoStub{}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			const groupID = int64(5)
			channel := &Channel{ID: 2, Status: StatusActive, ApplyPricingToAccountStats: tc.applyPricing}
			if tc.explicitPrice {
				inputPrice, outputPrice := 7e-6, 17e-6
				channel.AccountStatsPricingRules = []AccountStatsPricingRule{{AccountIDs: []int64{12464}, Pricing: []ChannelModelPricing{{
					Models: []string{"gpt-6.1-sol"}, BillingMode: BillingModeToken, InputPrice: &inputPrice, OutputPrice: &outputPrice,
				}}}}
			}
			cache := newEmptyChannelCache()
			cache.channelByGroupID[groupID] = channel
			cache.groupPlatform[groupID] = PlatformOpenAI
			cache.loadedAt = time.Now()
			svc.channelService = &ChannelService{}
			svc.channelService.cache.Store(cache)
			svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService)
			group := &Group{ID: groupID, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, RateMultiplier: 0.09, FreeOpenAIFast: tc.freeFast}
			accountMultiplier := 0.06
			account := &Account{ID: 12464, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &accountMultiplier, Extra: map[string]any{"quota_limit": 20.0}}
			var sentTier *string
			if tc.freeFast {
				tier := "priority"
				sentTier = &tier
			}
			ctx := withOpenAIFastPolicyContext(context.Background(), &OpenAIFastPolicySettings{BillingFollowUpstreamTier: true})
			err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{RequestID: "account-stats-alignment", Model: "gpt-6.1-sol", ServiceTier: sentTier, UpstreamResponseServiceTier: "priority", Usage: OpenAIUsage{InputTokens: 100, OutputTokens: 50}},
				APIKey: &APIKey{ID: 1, GroupID: &group.ID, Group: group}, User: &User{ID: 790}, Account: account,
			})
			require.NoError(t, err)
			customerQuote, err := svc.billingService.CalculateCost("gpt-6.1-sol", UsageTokens{InputTokens: 100, OutputTokens: 50}, 0.09)
			require.NoError(t, err)
			require.InDelta(t, customerQuote.TotalCost, usageRepo.lastLog.TotalCost, 1e-12)
			require.InDelta(t, customerQuote.ActualCost, billingRepo.lastCmd.BalanceCost, 1e-12)
			require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
			wantAccountBase := customerQuote.TotalCost
			if tc.explicitPrice {
				wantAccountBase = 100*7e-6 + 50*17e-6
			}
			require.InDelta(t, wantAccountBase, *usageRepo.lastLog.AccountStatsCost, 1e-12)
			require.InDelta(t, customerQuote.TotalCost*accountMultiplier, billingRepo.lastCmd.AccountQuotaCost, 1e-12)
		})
	}
}
