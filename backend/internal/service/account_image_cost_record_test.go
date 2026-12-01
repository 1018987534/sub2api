package service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Reproduce the production sample with an independently declared upstream
// image price. Token rate synchronization must not become an image discount.
func TestOpenAIGatewayRecordUsage_IndependentImageCost(t *testing.T) {
	for _, sale := range []float64{0.005, 0.02} {
		t.Run(strconv.FormatFloat(sale, 'f', -1, 64), func(t *testing.T) {
			usage := &openAIRecordUsageLogRepoStub{inserted: true}
			svc := newOpenAIRecordUsageServiceForTest(usage, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			billing := &openAIRecordUsageBillingRepoStub{}
			svc.usageBillingRepo = billing
			tokenRate := 0.004
			groupID := int64(85)
			err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{RequestID: "independent-image-cost", Model: "gpt-image-2", ImageCount: 1, ImageSize: "1K", Duration: time.Second},
				APIKey: &APIKey{ID: 2, GroupID: &groupID, Group: &Group{ID: groupID, RateMultiplier: 0.005, ImageRateIndependent: true, ImageRateMultiplier: 1, ImagePrice1K: &sale}},
				User:   &User{ID: 1},
				Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &tokenRate, Extra: map[string]any{
					"upstream_payment_fee_percent": 1.8,
					"quota_limit":                  10.0,
					"image_cost_pricing":           []any{map[string]any{"model": "gpt-image-2", "price_1k": 1.0, "price_2k": 2.0, "price_4k": 4.0, "rate_multiplier": 0.004}},
				}},
			})
			require.NoError(t, err)
			require.NotNil(t, usage.lastLog.AccountStatsCost)
			require.InDelta(t, 1.0, *usage.lastLog.AccountStatsCost, 1e-12)
			require.InDelta(t, 0.004072, *usage.lastLog.AccountRateMultiplier, 1e-12)
			require.InDelta(t, 0.004072, (*usage.lastLog.AccountStatsCost)*(*usage.lastLog.AccountRateMultiplier), 1e-12)
			require.InDelta(t, sale, usage.lastLog.ActualCost, 1e-12)
			require.InDelta(t, sale, billing.lastCmd.BalanceCost, 1e-12)
			require.InDelta(t, 0.004072, billing.lastCmd.AccountQuotaCost, 1e-12)
		})
	}
}
