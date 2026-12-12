package service

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
)

const ModelPricingUnavailableCode = "model_pricing_unavailable"
const ModelPricingUnavailableMessage = "Billing price is not configured for this model. Please contact the administrator."

func hasConfiguredUnitPrice(values ...*float64) bool {
	for _, price := range values {
		if price != nil && *price >= 0 && !math.IsInf(*price, 0) {
			return true
		}
	}
	return false
}

func intervalHasTokenPrice(interval *PricingInterval) bool {
	return hasConfiguredUnitPrice(interval.InputPrice, interval.OutputPrice, interval.CacheReadPrice,
		interval.CacheWritePrice, interval.CacheWrite1hPrice, interval.CacheWrite12hPrice)
}

// hasUsablePrice distinguishes explicit zero from missing prices. Interval-only
// cards must cover every possible context size. A base card can legitimately
// charge just one kind of token, as in input-only embedding models.
func (p *ResolvedPricing) hasUsablePrice(longContextEnabled bool) bool {
	if p == nil {
		return false
	}
	if p.Mode == BillingModeToken || p.Mode == "" {
		if p.BasePricing != nil {
			return true
		}
		if !longContextEnabled {
			interval := FindMatchingInterval(p.Intervals, 1)
			return interval != nil && intervalHasTokenPrice(interval)
		}
		return pricingIntervalsCoverAllTokens(p.Intervals, intervalHasTokenPrice)
	}
	if p.channelPricing != nil && hasConfiguredUnitPrice(p.channelPricing.PerRequestPrice) {
		return true
	}
	if p.Mode == BillingModePerRequest {
		return pricingIntervalsCoverAllTokens(p.RequestTiers, func(interval *PricingInterval) bool {
			return hasConfiguredUnitPrice(interval.PerRequestPrice)
		})
	}
	return false
}

// FindMatchingInterval uses (min, max]. Zero-usage records have no tokens to charge.
func pricingIntervalsCoverAllTokens(intervals []PricingInterval, priced func(*PricingInterval) bool) bool {
	end := 0
	sorted := slices.Clone(intervals)
	slices.SortFunc(sorted, func(a, b PricingInterval) int { return cmp.Compare(a.MinTokens, b.MinTokens) })
	for _, interval := range sorted {
		if interval.MinTokens != end || !priced(&interval) {
			return false
		}
		if interval.MaxTokens == nil {
			return true
		}
		if *interval.MaxTokens <= end {
			return false
		}
		end = *interval.MaxTokens
	}
	return false
}

func (r *ModelPricingResolver) hasUsablePrice(ctx context.Context, apiKey *APIKey, account *Account, model string) bool {
	if strings.TrimSpace(model) == "" {
		return false
	}
	input := PricingInput{Model: model}
	if apiKey != nil && apiKey.Group != nil {
		input.Group = apiKey.Group
		if input.Group.ID > 0 {
			input.GroupID = &input.Group.ID
		}
	}
	longContextEnabled := input.Group == nil || input.Group.LongContextPricingEnabled
	if gate := openAILongContextBillingGate(account); gate != nil && *gate {
		longContextEnabled = true
	}
	return r.Resolve(ctx, input).hasUsablePrice(longContextEnabled)
}

// Compatibility methods retained for integrations compiled against older releases.
// Ordinary forwarding uses official balance/quota admission; prices are resolved at settlement.
func checkForwardModelPricing(context.Context, *Account, string, string, string) error { return nil }
func (s *GatewayService) WithModelPricingAdmission(ctx context.Context, _ *APIKey, _ ChannelUsageFields) context.Context {
	return ctx
}
func (s *OpenAIGatewayService) WithModelPricingAdmission(ctx context.Context, _ *APIKey, _ ChannelUsageFields) context.Context {
	return ctx
}
func (s *OpenAIGatewayService) CheckModelPricingAdmission(context.Context, *APIKey, *Account, ChannelUsageFields, string, string, string) error {
	return nil
}
