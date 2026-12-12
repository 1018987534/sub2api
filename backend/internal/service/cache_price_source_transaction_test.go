//go:build unit

package service

import (
	"context"
	"fmt"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestPlazaCacheSourceBehavior(t *testing.T) {
	ctx := context.Background()
	settings := customPlazaSettingsStub{values: map[string]string{}}
	billing := newTestBillingService()
	billing.pricingService = newStubPricingServiceFromJSON(t, `{"gpt-source-fixture":{"input_cost_per_token":0.000004,"output_cost_per_token":0.000016,"cache_read_input_token_cost":0.0000004,"cache_creation_input_token_cost":0.00000125}}`)
	plaza := NewCustomModelPlazaService(settings, billing)
	_, err := plaza.Configure(ctx, CustomPlazaConfig{ID: "gpt-source-fixture", Family: "gpt"}, true)
	require.NoError(t, err)
	rows, err := plaza.List(ctx)
	require.NoError(t, err)
	for _, row := range rows {
		if row.ID == "gpt-source-fixture" {
			rate := row.Tiers[0]
			require.NotNil(t, rate.CacheRead)
			require.NotNil(t, rate.CacheWrite)
			fmt.Printf("CACHE_SOURCE official_read=0.4 display_read=%.2f official_write=1.25 display_write=%.2f\n", *rate.CacheRead, *rate.CacheWrite)
			return
		}
	}
	t.Fatal("fixture model absent")
}

// OAuth subscriptions normally omit write usage. Keep the remote Sub2API
// accounting contract: charge reads, do not synthesize writes from input.
func TestSubscriptionCacheMatchesRemoteUsageContract(t *testing.T) {
	for _, writes := range []int{0, 200} {
		t.Run(fmt.Sprintf("reported_writes_%d", writes), func(t *testing.T) {
			repo := &openAIRecordUsageLogRepoStub{inserted: true}
			svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			svc.billingService = NewBillingService(svc.cfg, &PricingService{pricingData: map[string]*LiteLLMModelPricing{
				"gpt-5.6-sol": {InputCostPerToken: 5e-6, OutputCostPerToken: 30e-6, CacheReadInputTokenCost: .5e-6},
			}})
			err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{RequestID: fmt.Sprintf("subscription-default-%d", writes), Model: "gpt-5.6-sol", Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 50, CacheReadInputTokens: 100, CacheCreationInputTokens: writes}},
				APIKey: &APIKey{ID: 1}, User: &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
			})
			require.NoError(t, err)
			require.Equal(t, writes, repo.lastLog.CacheCreationTokens)
			require.InDelta(t, 100*.5e-6, repo.lastLog.CacheReadCost, 1e-12)
			require.InDelta(t, float64(writes)*6.25e-6, repo.lastLog.CacheCreationCost, 1e-12)
			fmt.Printf("SUBSCRIPTION_CACHE reported_writes=%d input=%d write_cost=%.9f read_cost=%.9f\n", writes, repo.lastLog.InputTokens, repo.lastLog.CacheCreationCost, repo.lastLog.CacheReadCost)
		})
	}
}
