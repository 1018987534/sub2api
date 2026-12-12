//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"os"
	"testing"
	"time"
)

type plazaReadFailure struct{ customPlazaSettingsStub }

func (plazaReadFailure) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("unavailable")
}

func TestPlazaBillingRetiredStoreCannotBlockOfficialQuote(t *testing.T) {
	b := newTestBillingService()
	NewCustomModelPlazaService(plazaReadFailure{}, b)
	for _, model := range []string{"gpt-6.1-sol", "deepseek-v4-flash"} {
		quote, err := b.CalculateCost(model, UsageTokens{InputTokens: 100}, 1)
		require.NoError(t, err)
		require.Positive(t, quote.TotalCost)
	}
}

func TestPlazaBillingRetiredOwnershipCannotOverrideGroup(t *testing.T) {
	b := newTestBillingService()
	store := customPlazaSettingsStub{values: map[string]string{}}
	raw, _ := json.Marshal(plazaRecord{CustomPlazaConfig: CustomPlazaConfig{ID: "gpt-6.1-sol", Family: "gpt", BillingEnabled: boolPtr(true), Tiers: []CustomPlazaTier{{CustomPlazaRates: CustomPlazaRates{Input: ptr(99.), Output: ptr(99.)}}}}})
	store.values[plazaRecordKey("gpt-6.1-sol")] = string(raw)
	p := NewCustomModelPlazaService(store, b)
	group := &Group{ID: 7, LongContextPricingEnabled: true, ModelPricing: []ChannelModelPricing{{Models: []string{"gpt-6.1-sol"}, InputPrice: ptr(3e-6), OutputPrice: ptr(4e-6)}}}
	r := NewModelPricingResolver(nil, b)
	resolved := r.Resolve(context.Background(), PricingInput{Model: "gpt-6.1-sol", Group: group})
	require.Equal(t, PricingSourceGroup, resolved.Source)
	quote, err := b.CalculateCostUnified(CostInput{Ctx: context.Background(), Model: "gpt-6.1-sol", Group: group, Resolver: r, Tokens: UsageTokens{InputTokens: 100, OutputTokens: 10}, RateMultiplier: 1})
	require.NoError(t, err)
	require.InDelta(t, .00034, quote.TotalCost, 1e-12)
	require.NoError(t, p.DeleteModel(context.Background(), "gpt-6.1-sol"), "reference card deletion never changes official billing")
	after, err := b.CalculateCost("gpt-6.1-sol", UsageTokens{InputTokens: 100}, 1)
	require.NoError(t, err)
	require.InDelta(t, .0002, after.TotalCost, 1e-12)
}

func retainedOverrideBilling(t *testing.T) *BillingService {
	t.Helper()
	cfg := &config.Config{Pricing: config.PricingConfig{OverrideFile: "../../../ops/pricing-extensions/retained-prices.json"}}
	ps := NewPricingService(cfg, nil)
	raw, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	data, _, err := ps.buildPricingData(raw)
	require.NoError(t, err)
	ps.pricingData = data
	return NewBillingService(cfg, ps)
}

func TestPlazaBillingMigrationOfficialOverrideQuotes(t *testing.T) {
	b := retainedOverrideBilling(t)
	r := NewModelPricingResolver(nil, b)
	// A Monday peak instant also proves exact override fields avoid DeepSeek family/peak rewriting.
	at := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	for _, model := range []string{"gpt-6.3-astra", "deepseek-v4.1-flash-1017-ultrafast"} {
		for _, n := range []int{272000, 272001} {
			for tier, scale := range map[string]float64{"default": 1, "priority": 2, "flex": .5, "ultrafast": 1} {
				in, out, read := 8e-6, 40e-6, .4e-6
				if model != "gpt-6.3-astra" {
					in, out, read = 4e-6, 16e-6, .4e-6
					scale = 1
				} else if n > 272000 {
					in *= 2
					out *= 1.5
					read *= 2
				}
				tokens := UsageTokens{InputTokens: n - 3000, OutputTokens: 10, CacheReadTokens: 1000, CacheCreationTokens: 2000, CacheCreation12hTokens: 2000}
				q, err := b.CalculateCostUnified(CostInput{Ctx: context.Background(), Model: model, Resolver: r, Tokens: tokens, RateMultiplier: .27, PricingAt: at, ServiceTier: tier})
				require.NoError(t, err)
				require.InDelta(t, (float64(n-3000)*in+10*out+1000*read)*scale, q.TotalCost, 1e-10)
				require.InDelta(t, q.TotalCost*.27, q.ActualCost, 1e-10)
				require.Zero(t, q.CacheCreationCost)
				require.Equal(t, model == "gpt-6.3-astra" && n > 272000, q.LongContextBillingApplied)
			}
		}
	}
	// Official operator priorities remain above the global catalog override.
	card := &ChannelModelPricing{InputPrice: ptr(1e-6), OutputPrice: ptr(2e-6)}
	resolved := r.resolveConfiguredPricing(card, "gpt-6.3-astra", PricingSourceChannel)
	q, err := b.CalculateCostUnified(CostInput{Model: "gpt-6.3-astra", Resolver: r, Resolved: resolved, Tokens: UsageTokens{InputTokens: 100, OutputTokens: 10}, RateMultiplier: 1})
	require.NoError(t, err)
	require.InDelta(t, .00012, q.TotalCost, 1e-12)
}

func TestCatalogBillingExtensionsRejectInvalidQuotes(t *testing.T) {
	for _, field := range []string{"fast_multiplier", "flex_multiplier", "ultrafast_multiplier", "cache_creation_input_token_cost_above_12hr"} {
		raw, err := json.Marshal(map[string]any{"fixture": map[string]any{"input_cost_per_token": 1e-6, "output_cost_per_token": 2e-6, field: -1.}})
		require.NoError(t, err)
		_, err = (&PricingService{}).parsePricingData(raw)
		require.ErrorContains(t, err, "invalid catalog billing extension")
	}
}
