package service

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAccountImageCostSyncedRate(t *testing.T) {
	for _, rate := range []float64{0, 0.004, 0.008} {
		account := &Account{RateMultiplier: &rate, Extra: map[string]any{
			UpstreamPaymentFeePercentExtraKey: 1.8,
			"image_cost_pricing":              []any{map[string]any{"model": "*", "price_1k": 999, "price_2k": 999, "price_4k": 999, "rate_multiplier": 100}},
		}}
		for _, size := range []string{"1K", "2K", "4K", "unknown"} {
			mode := string(BillingModeImage)
			log := &UsageLog{ImageCount: 2, ImageSize: &size, BillingMode: &mode, TotalCost: 0.01, ActualCost: 0.005,
				ImageSizeBreakdown: map[string]int{"4K": 100, "image_cache_read_tokens": 999}}
			require.True(t, applyAccountImageCost(log, account, true, withGroupImageBilling(&CostBreakdown{}, true)))
			require.Equal(t, 2.0, *log.AccountStatsCost)
			require.InDelta(t, rate*1.018, *log.AccountRateMultiplier, 1e-12)
			require.Equal(t, 0.01, log.TotalCost)
			require.Equal(t, 0.005, log.ActualCost)
		}
	}
}

func TestAccountImageCostBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, mode            string
		count, video          int
		endpoint, fixed, want bool
	}{
		{"image", "image", 2, 0, true, true, true},
		{"per request", "per_request", 2, 0, true, true, true},
		{"no output", "image", 0, 0, true, true, false},
		{"token image", "token", 2, 0, true, true, false},
		{"mixed request", "image", 2, 0, false, true, false},
		{"nonfixed group", "image", 2, 0, true, false, false},
		{"video", "image", 2, 1, true, true, false},
		{"unknown mode", "", 2, 0, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rate, previousBase, previousRate := 0.004, 7.0, 0.5
			account := &Account{RateMultiplier: &rate}
			log := &UsageLog{ImageCount: tc.count, VideoCount: tc.video, BillingMode: &tc.mode, AccountStatsCost: &previousBase, AccountRateMultiplier: &previousRate}
			require.Equal(t, tc.want, applyAccountImageCost(log, account, tc.endpoint, withGroupImageBilling(&CostBreakdown{}, tc.fixed)))
			if tc.want {
				require.Equal(t, 2.0, *log.AccountStatsCost)
				require.Equal(t, rate, *log.AccountRateMultiplier)
			} else {
				require.Equal(t, previousBase, *log.AccountStatsCost)
				require.Equal(t, previousRate, *log.AccountRateMultiplier)
			}
		})
	}
	require.False(t, applyAccountImageCost(nil, nil, true, nil))
	require.Nil(t, withGroupImageBilling(nil, true))
}

func TestAccountImageCostSnapshot(t *testing.T) {
	rate := 0.004
	account := &Account{RateMultiplier: &rate, Extra: map[string]any{UpstreamPaymentFeePercentExtraKey: 1.8}}
	snapshot := accountImageCostSnapshot(account, true)
	require.Equal(t, 1.0, snapshot.UnitPrice)
	require.InDelta(t, 0.004072, snapshot.RateMultiplier, 1e-12)
	require.Nil(t, accountImageCostSnapshot(account, false))
	require.Nil(t, accountImageCostSnapshot(nil, true))
}
