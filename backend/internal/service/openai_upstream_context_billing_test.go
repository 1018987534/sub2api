//go:build unit

package service

import (
	"context"
	"fmt"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestAccountStatsLongContextDefaultsValidationAndLegacyRead(t *testing.T) {
	for _, kind := range []string{AccountTypeAPIKey, AccountTypeOAuth, AccountTypeSetupToken} {
		a := &Account{Platform: PlatformOpenAI, Type: kind}
		require.False(t, a.IsOpenAIAccountStatsLongContextExempt())
		a.Extra = map[string]any{openAIUpstreamLongContextBillingEnabledKey: false}
		require.True(t, a.IsOpenAIAccountStatsLongContextExempt())
		a.Extra[openAIAccountStatsLongContextExemptKey] = false
		require.False(t, a.IsOpenAIAccountStatsLongContextExempt(), "new positive choice has precedence")
		next, err := normalizeOpenAILongContextBillingUpdateExtra(a, &UpdateAccountInput{Extra: map[string]any{"other": true}})
		require.NoError(t, err)
		require.Equal(t, false, next[openAIAccountStatsLongContextExemptKey])
	}
	for _, v := range []any{"false", 0, nil} {
		require.Error(t, ValidateOpenAILongContextBillingExtra(PlatformOpenAI, map[string]any{openAIAccountStatsLongContextExemptKey: v}))
	}
	a := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{"openai_gpt61_sol_long_context_exempt": true}}
	require.True(t, a.IsOpenAIAccountStatsLongContextExempt())
	require.False(t, openAISubscriptionLongContextExempt(a, &OpenAIForwardResult{Model: "gpt-6.1-sol"}), "legacy preference never waives customer debit")
}

func TestAccountStatsLongContextNeverChangesDebitOrQuota(t *testing.T) {
	for _, model := range []string{"gpt-6.1-sol", "gpt-6.2-sol", "gpt-6.3-astra"} {
		for _, exempt := range []bool{false, true} {
			for _, tier := range []string{"default", "priority"} {
				for _, reuse := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/exempt=%t/%s/reuse=%t", model, exempt, tier, reuse), func(t *testing.T) {
						repo := &openAIRecordUsageLogRepoStub{inserted: true}
						bill := &openAIRecordUsageBillingRepoStub{}
						svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(repo, bill, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
						key := openAIRecordUsageAPIKeyWithGroup(svc, 1, true)
						key.GroupID = i64p(1)
						key.Group.Platform = PlatformOpenAI
						key.Group.RateMultiplier = 1.1
						svc.channelService = newTestChannelServiceForStats(t, &Channel{ID: 1, Status: StatusActive, ApplyPricingToAccountStats: reuse}, 1, PlatformOpenAI)
						result := &OpenAIForwardResult{RequestID: "stats-only", Model: model, UpstreamModel: model, ServiceTier: &tier, Usage: OpenAIUsage{InputTokens: 300000, OutputTokens: 2000}, Duration: time.Second}
						a := &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: f64p(.5), Extra: map[string]any{"quota_limit": 20., openAILongContextBillingEnabledKey: true, openAIAccountStatsLongContextExemptKey: exempt}}
						require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, APIKey: key, User: &User{ID: 2}, Account: a}))
						base, stats := 1.23, .62
						if model == "gpt-6.3-astra" {
							base, stats = 4.92, 2.48
						}
						if !exempt {
							stats = base
						}
						scale := 1.
						if tier == "priority" {
							scale = 2
						}
						require.InDelta(t, base*scale, repo.lastLog.TotalCost, 1e-10)
						require.InDelta(t, base*scale*1.1, bill.lastCmd.BalanceCost, 1e-10)
						require.InDelta(t, base*scale*.5, bill.lastCmd.AccountQuotaCost, 1e-10)
						require.NotNil(t, repo.lastLog.AccountStatsCost)
						require.InDelta(t, stats*scale, *repo.lastLog.AccountStatsCost, 1e-10)
						require.True(t, repo.lastLog.LongContextBillingApplied)
						require.True(t, key.Group.LongContextPricingEnabled)
					})
				}
			}
		}
	}
}
