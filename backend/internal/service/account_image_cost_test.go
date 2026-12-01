package service

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func imageCostExtraForTest() map[string]any {
	return map[string]any{AccountImageCostPricingExtraKey: []any{map[string]any{
		"model": "gpt-image-2", "price_1k": 1.0, "price_2k": 2.0, "price_4k": 4.0, "rate_multiplier": 0.004,
	}}}
}

func TestAccountImageCostValidation(t *testing.T) {
	require.NoError(t, ValidateAccountImageCostExtra(nil))
	for _, value := range []any{nil, []any{}} {
		require.NoError(t, ValidateAccountImageCostExtra(map[string]any{AccountImageCostPricingExtraKey: value}))
	}
	for _, field := range []string{"price_1k", "price_2k", "price_4k", "rate_multiplier"} {
		for _, invalid := range []any{nil, -1.0, math.NaN(), math.Inf(1), true, "0.004"} {
			extra := imageCostExtraForTest()
			extra[AccountImageCostPricingExtraKey].([]any)[0].(map[string]any)[field] = invalid
			require.Error(t, ValidateAccountImageCostExtra(extra), "%s=%v", field, invalid)
		}
	}
	for _, model := range []string{"", "gpt-*"} {
		extra := imageCostExtraForTest()
		extra[AccountImageCostPricingExtraKey].([]any)[0].(map[string]any)["model"] = model
		require.Error(t, ValidateAccountImageCostExtra(extra))
	}
	extra := imageCostExtraForTest()
	rule := extra[AccountImageCostPricingExtraKey].([]any)[0].(map[string]any)
	for _, key := range []string{"price_1k", "price_2k", "price_4k", "rate_multiplier"} {
		rule[key] = 0.0
	}
	require.NoError(t, ValidateAccountImageCostExtra(extra), "explicit free images are allowed")
	extra[AccountImageCostPricingExtraKey] = []any{rule, rule}
	require.Error(t, ValidateAccountImageCostExtra(extra), "duplicate model")
	extra[AccountImageCostPricingExtraKey] = map[string]any{"model": "gpt-image-2"}
	require.Error(t, ValidateAccountImageCostExtra(extra), "wrong collection type")
}

func TestAccountImageCostResolution(t *testing.T) {
	account := &Account{Extra: imageCostExtraForTest()}
	account.Extra[UpstreamPaymentFeePercentExtraKey] = 1.8
	for _, tc := range []struct {
		name, size, mode string
		count, video     int
		breakdown        map[string]int
		wantBase         float64
		wantApplied      bool
	}{
		{name: "1K", size: "1K", mode: "image", count: 1, wantBase: 1, wantApplied: true},
		{name: "2K", size: "2K", mode: "image", count: 2, wantBase: 4, wantApplied: true},
		{name: "4K per request", size: "4K", mode: "per_request", count: 2, wantBase: 8, wantApplied: true},
		{name: "unknown size defaults to 2K", mode: "image", count: 1, wantBase: 2, wantApplied: true},
		{name: "mixed sizes ignore cache counters", size: "4K", mode: "image", count: 3, breakdown: map[string]int{"1K": 1, "2K": 1, "4K": 1, "image_cache_read_tokens": 100}, wantBase: 7, wantApplied: true},
		{name: "partial breakdown uses resolved size", size: "2K", mode: "image", count: 3, breakdown: map[string]int{"1K": 1}, wantBase: 5, wantApplied: true},
		{name: "overreported breakdown bounded", size: "2K", mode: "image", count: 1, breakdown: map[string]int{"4K": 2, "1K": 2}, wantBase: 4, wantApplied: true},
		{name: "failed image", mode: "image"},
		{name: "token images unchanged", mode: "token", count: 1},
		{name: "video unchanged", mode: "image", count: 1, video: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &UsageLog{ImageCount: tc.count, ImageSize: &tc.size, BillingMode: &tc.mode, VideoCount: tc.video, ImageSizeBreakdown: tc.breakdown, TotalCost: 0.005, ActualCost: 0.005}
			applied := applyAccountImageCost(log, account, "GPT-IMAGE-2")
			require.Equal(t, tc.wantApplied, applied)
			if applied {
				require.InDelta(t, tc.wantBase, *log.AccountStatsCost, 1e-12)
				require.InDelta(t, 0.004072, *log.AccountRateMultiplier, 1e-12)
			} else {
				require.Nil(t, log.AccountStatsCost)
			}
			require.Equal(t, 0.005, log.ActualCost)
			require.Equal(t, 0.005, log.TotalCost)
		})
	}
	rules := account.Extra[AccountImageCostPricingExtraKey].([]any)
	account.Extra[AccountImageCostPricingExtraKey] = append([]any{map[string]any{"model": "*", "price_1k": 99, "price_2k": 99, "price_4k": 99, "rate_multiplier": 1}}, rules...)
	require.Equal(t, 1.0, accountImageCostSnapshot(account, "gpt-image-2", "1K").UnitPrice, "exact model wins over default")
	require.Equal(t, 99.0, accountImageCostSnapshot(account, "other-image", "1K").UnitPrice)
	delete(account.Extra, AccountImageCostPricingExtraKey)
	require.Nil(t, accountImageCostSnapshot(account, "gpt-image-2", "1K"))
}

func TestAccountImageCostSavePreserveAndClear(t *testing.T) {
	created, err := buildAccountForCreate(&CreateAccountInput{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, imageCostExtraForTest())
	require.NoError(t, err)
	created.ID = 1
	repo := &accountBillingSettingsAdminRepo{upstreamBillingProbeAccountRepo: &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{1: created}}}
	svc := &adminServiceImpl{accountRepo: repo}
	updated, err := svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{Extra: map[string]any{"unrelated": true}})
	require.NoError(t, err)
	require.NotNil(t, accountImageCostSnapshot(updated, "gpt-image-2", "1K"))
	updated, err = svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{Extra: map[string]any{AccountImageCostPricingExtraKey: []any{}}})
	require.NoError(t, err)
	require.Nil(t, accountImageCostSnapshot(updated, "gpt-image-2", "1K"))
	for _, extra := range []map[string]any{{AccountImageCostPricingExtraKey: true}, {AccountImageCostPricingExtraKey: []any{map[string]any{"model": "x"}}}} {
		_, err := buildAccountForCreate(&CreateAccountInput{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, extra)
		require.Error(t, err)
		_, err = svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{Extra: extra})
		require.Error(t, err)
		require.Error(t, svc.UpdateAccountExtra(context.Background(), 1, extra))
		_, err = svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{Extra: extra})
		require.Error(t, err)
	}
}
