//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCustomModelPlazaGroupOffersRoundTripAndBillingIsolation(t *testing.T) {
	ctx := context.Background()
	settings := customPlazaSettingsStub{values: map[string]string{}}
	billing := newTestBillingService()
	plaza := NewCustomModelPlazaService(settings, billing)
	before, err := billing.CalculateCost("deepseek-v4-pro", UsageTokens{InputTokens: 1000, OutputTokens: 200}, 1)
	require.NoError(t, err)
	raw := `{"id":"deepseek-v4-pro","family":"deepseek","tiers":[{"min_tokens":0,"max_tokens":0,"input":9,"output":27}],"group_offers":[{"group_id":128,"group_name":"官Key峰谷","unit":"tokens","tiers":[{"min_tokens":0,"max_tokens":0,"input":4.5,"output":13.5,"cache_read":0.15,"cache_write":0,"cache_write_1h":0}],"time_pricing":{"timezone":"Asia/Shanghai","weekdays_only":true,"excluded_dates":["10-01"],"periods":[{"start_time":"09:00","end_time":"12:00","multiplier":2}]}}]}`
	var config CustomPlazaConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &config))
	saved, err := plaza.Configure(ctx, config, false)
	require.NoError(t, err)
	require.Len(t, saved.GroupOffers, 1)
	// Both legacy full-config edits and old price patches preserve scoped offers.
	legacy := config
	legacy.GroupOffers = nil
	_, err = plaza.Configure(ctx, legacy, false)
	require.NoError(t, err)
	_, err = plaza.PatchPrices(ctx, CustomPlazaPricePatch{ID: config.ID, Rates: map[string]*float64{"input": config.Tiers[0].Input}})
	require.NoError(t, err)
	read, err := NewCustomModelPlazaService(settings, billing).GetAdminModel(ctx, config.ID)
	require.NoError(t, err)
	require.Equal(t, config.GroupOffers, read.GroupOffers)
	public, err := plaza.List(ctx)
	require.NoError(t, err)
	for _, model := range public {
		if model.ID == config.ID {
			require.Equal(t, 9.0, *model.Tiers[0].Input)
			require.Equal(t, 4.5, *model.GroupOffers[0].Tiers[0].Input)
			require.Zero(t, *model.GroupOffers[0].Tiers[0].CacheWrite)
			pricing := model.GroupOffers[0].TimePricing
			require.Equal(t, 2.0, pricing.MultiplierAt(time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)))
			require.Equal(t, 1.0, pricing.MultiplierAt(time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)))
			require.Equal(t, 1.0, pricing.MultiplierAt(time.Date(2026, 10, 1, 2, 0, 0, 0, time.UTC)))
		}
	}
	after, err := billing.CalculateCost("deepseek-v4-pro", UsageTokens{InputTokens: 1000, OutputTokens: 200}, 1)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestCustomModelPlazaGroupUnitPricesAndValidation(t *testing.T) {
	for _, unit := range []string{"requests", "pages", "characters", "seconds", "images"} {
		t.Run(unit, func(t *testing.T) {
			zero := 0.0
			offer := CustomPlazaGroupOffer{GroupID: 128, GroupName: "官Key", Unit: unit, UnitPrice: &zero}
			require.NoError(t, validatePlazaGroupOffers([]CustomPlazaGroupOffer{offer}, true))
			offer.UnitPrice = nil
			require.Error(t, validatePlazaGroupOffers([]CustomPlazaGroupOffer{offer}, true))
		})
	}
	for _, raw := range []string{
		`[]`,
		`[{"group_id":0,"group_name":"bad","unit":"requests","unit_price":1}]`,
		`[{"group_id":1,"group_name":"","unit":"requests","unit_price":1}]`,
		`[{"group_id":1,"group_name":"bad","unit":"token","unit_price":1}]`,
		`[{"group_id":1,"group_name":"bad","unit":"pages","unit_price":-1}]`,
		`[{"group_id":1,"group_name":"bad","unit":"pages","unit_price":1,"rounding":"ceil"}]`,
		`[{"group_id":1,"group_name":"bad","unit":"tokens","tiers":[{"min_tokens":0,"max_tokens":100,"input":1,"output":2}]}]`,
		`[{"group_id":1,"group_name":"bad","unit":"tokens","tiers":[{"min_tokens":0,"max_tokens":0,"input":1,"output":2}],"time_pricing":{"timezone":"Asia/Shanghai","periods":[{"start_time":"09:00","end_time":"12:00","multiplier":2}],"excluded_dates":["02-30"]}}]`,
	} {
		var offers []CustomPlazaGroupOffer
		require.NoError(t, json.Unmarshal([]byte(raw), &offers))
		require.Error(t, validatePlazaGroupOffers(offers, true), raw)
	}
}

func TestCustomModelPlazaDynamicNewFamilyAndGroupModel(t *testing.T) {
	ctx := context.Background()
	settings := customPlazaSettingsStub{values: map[string]string{}}
	plaza := NewCustomModelPlazaService(settings, newTestBillingService())
	const id = "future-vendor/new-model-2027"
	price := 0.0015
	config := CustomPlazaConfig{ID: id, Family: "Future Models", GroupOnly: true, Tiers: []CustomPlazaTier{}, GroupOffers: []CustomPlazaGroupOffer{{GroupID: 128, GroupName: "独立分组", Unit: "pages", UnitPrice: &price}}}
	_, err := plaza.Configure(ctx, config, true)
	require.NoError(t, err)
	price = 0.0025
	_, err = plaza.Configure(ctx, config, false)
	require.NoError(t, err)
	public, err := NewCustomModelPlazaService(settings, newTestBillingService()).List(ctx)
	require.NoError(t, err)
	found := false
	for _, model := range public {
		if model.ID == id {
			found = true
			require.Equal(t, "Future Models", model.Family)
			require.True(t, model.GroupOnly)
			require.Equal(t, 0.0025, *model.GroupOffers[0].UnitPrice)
		}
	}
	require.True(t, found)
	config.Hidden = true
	_, err = plaza.Configure(ctx, config, false)
	require.NoError(t, err)
	public, err = plaza.List(ctx)
	require.NoError(t, err)
	for _, model := range public {
		require.NotEqual(t, id, model.ID)
	}
	require.NoError(t, plaza.DeleteModel(ctx, id))
	_, err = plaza.GetAdminModel(ctx, id)
	require.Error(t, err)
}
