//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/stretchr/testify/require"
	"testing"
)

func pinnedPlazaFixture(t *testing.T, id string) (*BillingService, *CustomModelPlazaService, customPlazaSettingsStub, CustomPlazaConfig) {
	t.Helper()
	settings := customPlazaSettingsStub{values: map[string]string{}}
	billing := newTestBillingService()
	plaza := NewCustomModelPlazaService(settings, billing)
	var c CustomPlazaConfig
	require.NoError(t, json.Unmarshal([]byte(`{"family":"pilot","billing_enabled":true,"context_limits":[100],"fast_multiplier":1.5,"flex_multiplier":0.8,"ultrafast_multiplier":3,"tiers":[{"min_tokens":0,"max_tokens":100,"input":2,"output":8,"cache_read":0.04,"cache_write":0,"cache_write_1h":0,"cache_write_12h":0},{"min_tokens":100,"max_tokens":0,"input":4,"output":16,"cache_read":0.08,"cache_write":1,"cache_write_1h":2,"cache_write_12h":3}]}`), &c))
	c.ID = id
	_, err := plaza.Configure(context.Background(), c, true)
	require.NoError(t, err)
	var saved plazaRecord
	require.NoError(t, json.Unmarshal([]byte(settings.values[plazaRecordKey(c.ID)]), &saved))
	c = saved.CustomPlazaConfig
	return billing, plaza, settings, c
}

func TestPlazaBillingOneGlobalSource(t *testing.T) {
	ctx := context.Background()
	b, p, _, _ := pinnedPlazaFixture(t, "pilot-text-sku")
	require.True(t, b.HasIdentifiedTokenPricing("PILOT-TEXT-SKU"))
	require.True(t, b.HasIdentifiedPositiveTokenPricing("pilot-text-sku"))
	// A changing official/fallback source must never overwrite the pinned retail record.
	b.fallbackPrices["pilot-text-sku"] = &ModelPricing{InputPricePerToken: 99, OutputPricePerToken: 99}
	rate := 9.0
	group := &Group{ID: 7, LongContextPricingEnabled: false, ModelPricing: []ChannelModelPricing{{Models: []string{"pilot-text-sku"}, BillingMode: BillingModeToken, InputPrice: &rate, OutputPrice: &rate}}}
	resolver := NewModelPricingResolver(nil, b)
	resolved := resolver.Resolve(ctx, PricingInput{Model: "pilot-text-sku", Group: group})
	require.Equal(t, PricingSourcePlaza, resolved.Source)
	for _, in := range []int{100, 101} {
		tokens := UsageTokens{InputTokens: in, OutputTokens: 10}
		legacy, err := b.CalculateCost("pilot-text-sku", tokens, 0.5)
		require.NoError(t, err)
		unified, err := b.CalculateCostUnified(CostInput{Ctx: ctx, Model: "pilot-text-sku", Group: group, Resolver: resolver, Tokens: tokens, RateMultiplier: 0.5})
		require.NoError(t, err)
		require.InDelta(t, legacy.TotalCost, unified.TotalCost, 1e-12)
		base := float64(in)*2e-6 + 10*8e-6
		require.InDelta(t, base, unified.TotalCost, 1e-12)
		require.InDelta(t, base*0.5, unified.ActualCost, 1e-12)
	}
	quoted, err := p.GetAdminModel(ctx, "pilot-text-sku")
	require.NoError(t, err)
	require.Equal(t, 2.0, *quoted.DefaultTiers[0].Input)
	price, err := b.GetModelPricingWithChannel("pilot-text-sku", &group.ModelPricing[0])
	require.NoError(t, err)
	require.InDelta(t, 2e-6, price.InputPricePerToken, 1e-15)
	// Model plaza display must not retain a legacy per-request group override.
	group.ModelPricing[0].BillingMode = BillingModePerRequest
	svc := &ModelPlazaService{billingService: b, resolver: resolver}
	model := PlazaModel{Name: "pilot-text-sku", Platform: "deepseek"}
	svc.fillDisplayPricing(ctx, &model, group)
	require.NotNil(t, model.Pricing)
	require.InDelta(t, 2e-6, *model.Pricing.InputPrice, 1e-15)
}

func TestPlazaBillingExplicitServiceTiers(t *testing.T) {
	b, _, _, _ := pinnedPlazaFixture(t, "pilot-tier-sku")
	for tier, mult := range map[string]float64{"": 1, "priority": 1.5, "fast": 1.5, "flex": 0.8, "ultrafast": 3} {
		t.Run(tier, func(t *testing.T) {
			cost, err := b.CalculateCostWithServiceTier("pilot-tier-sku", UsageTokens{InputTokens: 100, OutputTokens: 10}, 1, tier)
			require.NoError(t, err)
			require.InDelta(t, 0.00028*mult, cost.TotalCost, 1e-12)
		})
	}
}

func TestPlazaBillingPinnedEditsAndDelete(t *testing.T) {
	ctx := context.Background()
	b, p, settings, c := pinnedPlazaFixture(t, "pilot-edit-sku")
	original := settings.values[plazaRecordKey(c.ID)]
	_, err := p.PatchPrices(ctx, CustomPlazaPricePatch{ID: c.ID, MinTokens: 0, MaxTokens: 0, Rates: map[string]*float64{"input": nil}})
	require.Error(t, err)
	require.Equal(t, original, settings.values[plazaRecordKey(c.ID)])
	require.Error(t, p.DeleteModel(ctx, c.ID))
	next := 3.0
	_, err = p.PatchPrices(ctx, CustomPlazaPricePatch{ID: c.ID, MinTokens: 0, MaxTokens: 0, Rates: map[string]*float64{"input": &next}})
	require.NoError(t, err)
	got, err := b.CalculateCost(c.ID, UsageTokens{InputTokens: 100}, 1)
	require.NoError(t, err)
	require.InDelta(t, 0.0003, got.TotalCost, 1e-12)
	// Older API clients omitting ownership/multiplier fields cannot silently disable it.
	c.BillingEnabled = nil
	c.FastMultiplier = nil
	c.FlexMultiplier = nil
	c.UltrafastMultiplier = nil
	_, err = p.Configure(ctx, c, false)
	require.NoError(t, err)
	quoted, err := p.GetAdminModel(ctx, c.ID)
	require.NoError(t, err)
	require.True(t, quoted.BillingEnabled)
	off := false
	c.BillingEnabled = &off
	_, err = p.Configure(ctx, c, false)
	require.NoError(t, err)
	require.NoError(t, p.DeleteModel(ctx, c.ID))
}

func TestPlazaBillingRejectsIncompleteActivation(t *testing.T) {
	for _, variant := range []string{"input", "output", "service_tier"} {
		t.Run(variant, func(t *testing.T) {
			_, p, settings, c := pinnedPlazaFixture(t, "pilot-incomplete-sku")
			before := settings.values[plazaRecordKey(c.ID)]
			switch variant {
			case "input":
				c.Tiers[0].Input = nil
			case "output":
				c.Tiers[0].Output = nil
			case "service_tier":
				neg := -1.0
				c.FastMultiplier = &neg
			}
			_, err := p.Configure(context.Background(), c, false)
			require.Error(t, err)
			require.Equal(t, before, settings.values[plazaRecordKey(c.ID)])
		})
	}
}

func TestPlazaBillingCorruptRecordDoesNotFallback(t *testing.T) {
	b, _, settings, c := pinnedPlazaFixture(t, "pilot-corrupt-sku")
	b.fallbackPrices[c.ID] = &ModelPricing{InputPricePerToken: 1}
	settings.values[plazaRecordKey(c.ID)] = "not-json"
	_, err := b.CalculateCost(c.ID, UsageTokens{InputTokens: 1}, 1)
	require.ErrorIs(t, err, ErrModelPricingUnavailable)
	require.False(t, b.HasIdentifiedTokenPricing(c.ID))
}

type plazaReadFailure struct{ customPlazaSettingsStub }

func (plazaReadFailure) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("unavailable")
}

func TestPlazaBillingStoreFailureDoesNotFallback(t *testing.T) {
	b := newTestBillingService()
	NewCustomModelPlazaService(plazaReadFailure{}, b)
	_, err := b.CalculateCost("deepseek-v4-flash", UsageTokens{InputTokens: 1}, 1)
	require.ErrorIs(t, err, ErrModelPricingUnavailable)
}

func TestPlazaBillingGPTZeroCache(t *testing.T) {
	b, p, _, c := pinnedPlazaFixture(t, "pilot-gpt-new")
	c.Family = "gpt"
	for i := range c.Tiers {
		zero := 0.0
		c.Tiers[i].CacheWrite = &zero
		c.Tiers[i].CacheWrite1h = &zero
		c.Tiers[i].CacheWrite12h = &zero
	}
	_, err := p.Configure(context.Background(), c, false)
	require.NoError(t, err)
	cost, err := b.CalculateCost(c.ID, UsageTokens{InputTokens: 1, CacheCreationTokens: 100}, 1)
	require.NoError(t, err)
	require.Zero(t, cost.CacheCreationCost)
}

func TestPlazaBillingIgnoresLongContextAndMissingCacheEvidence(t *testing.T) {
	b, p, _, c := pinnedPlazaFixture(t, "pilot-flat-free-cache")
	c.ContextLimits = nil
	c.Tiers[0].CacheRead = nil
	c.Tiers[0].CacheWrite = nil
	c.Tiers[0].CacheWrite1h = nil
	c.Tiers[0].CacheWrite12h = nil
	_, err := p.Configure(context.Background(), c, false)
	require.NoError(t, err)
	for _, tokens := range []int{100, 101, 200_001, 1_000_000} {
		cost, err := b.CalculateCost(c.ID, UsageTokens{InputTokens: tokens, OutputTokens: 10, CacheReadTokens: 9999, CacheCreationTokens: 8888}, 1)
		require.NoError(t, err)
		require.InDelta(t, float64(tokens)*2e-6+10*8e-6, cost.TotalCost, 1e-12)
		require.Zero(t, cost.CacheReadCost)
		require.Zero(t, cost.CacheCreationCost)
	}
	quoted, err := p.GetAdminModel(context.Background(), c.ID)
	require.NoError(t, err)
	require.Len(t, quoted.DefaultTiers, 1)
	require.Equal(t, 0, quoted.DefaultTiers[0].MaxTokens)
	require.Zero(t, *quoted.DefaultTiers[0].CacheRead)
	require.Zero(t, b.CacheStoragePricePerTokenHour(c.ID))
}
