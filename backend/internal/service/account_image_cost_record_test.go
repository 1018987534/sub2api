package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Reproduce the live fixed-price group with its force-count switch disabled.
// Cost must follow the synced account rate without a manual image price table.
func TestOpenAIGatewayRecordUsage_SyncedImageCost(t *testing.T) {
	for _, size := range []string{"1K", "2K", "4K"} {
		for _, count := range []int{1, 2} {
			for _, sale := range []float64{0.005, 0.02} {
				t.Run(fmt.Sprintf("%s/count=%d/sale=%g", size, count, sale), func(t *testing.T) {
					usage := &openAIRecordUsageLogRepoStub{inserted: true}
					svc := newOpenAIRecordUsageServiceForTest(usage, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
					billing := &openAIRecordUsageBillingRepoStub{}
					svc.usageBillingRepo = billing
					rate, groupID := 0.004, int64(85)
					err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
						Result: &OpenAIForwardResult{RequestID: "synced-image-cost", Model: "gpt-image-2", ImageCount: count, ImageSize: size, ImageEndpoint: true, Duration: time.Second},
						APIKey: &APIKey{ID: 2, GroupID: &groupID, Group: &Group{ID: groupID, RateMultiplier: 0.005, ImageRateIndependent: true, ImageRateMultiplier: 1, ImagePrice1K: &sale, ImagePrice2K: &sale, ImagePrice4K: &sale}},
						User:   &User{ID: 1},
						Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &rate, Extra: map[string]any{
							UpstreamPaymentFeePercentExtraKey: 1.8, "quota_limit": 10.0,
						}},
					})
					require.NoError(t, err)
					require.NotNil(t, usage.lastLog.AccountStatsCost)
					require.Equal(t, float64(count), *usage.lastLog.AccountStatsCost)
					require.InDelta(t, 0.004072, *usage.lastLog.AccountRateMultiplier, 1e-12)
					require.InDelta(t, float64(count)*0.004072, (*usage.lastLog.AccountStatsCost)*(*usage.lastLog.AccountRateMultiplier), 1e-12)
					require.InDelta(t, float64(count)*sale, usage.lastLog.ActualCost, 1e-12)
					require.InDelta(t, float64(count)*sale, billing.lastCmd.BalanceCost, 1e-12)
					require.InDelta(t, float64(count)*0.004072, billing.lastCmd.AccountQuotaCost, 1e-12)
				})
			}
		}
	}
}
