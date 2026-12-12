package service

import (
	"context"
	"encoding/json"
	"fmt"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"math"
	"strings"
	"time"
)

func plazaBillingOn(c CustomPlazaConfig) bool { return c.BillingEnabled != nil && *c.BillingEnabled }

// Missing cache fields inherit the exact official quote. An unknown quote stays
// unknown and fails validation instead of silently becoming a free-cache policy.
func (s *CustomModelPlazaService) completePlazaBillingConfig(ctx context.Context, c CustomPlazaConfig) CustomPlazaConfig {
	if c.ContextLimits == nil && len(c.Tiers) == 1 && c.Tiers[0].bounds() == [2]int{0, 0} {
		c.ContextLimits = []int{}
	}
	reference := s.quote(ctx, CustomPlazaConfig{ID: c.ID, Family: c.Family, ContextLimits: c.ContextLimits})
	for i := range c.Tiers {
		for _, tier := range reference.DefaultTiers {
			if tier.bounds() != c.Tiers[i].bounds() {
				continue
			}
			fields, defaults := c.Tiers[i].CustomPlazaRates.fields(), tier.CustomPlazaRates.fields()
			for j := 2; j < len(fields); j++ {
				if *fields[j] == nil {
					*fields[j] = *defaults[j]
				}
			}
			break
		}
	}
	return c
}

// A pinned card is complete, contiguous and shared by display and billing.
func validatePlazaBillingConfig(c CustomPlazaConfig) error {
	invalid := func() error {
		return infraerrors.BadRequest("PLAZA_BILLING_INCOMPLETE", "billing requires complete contiguous context tiers and explicit service-tier multipliers")
	}
	if c.ContextLimits == nil || len(c.Tiers) != len(c.ContextLimits)+1 {
		return invalid()
	}
	if validatePlazaLimits(c.ContextLimits) != nil {
		return invalid()
	}
	for _, m := range []*float64{c.FastMultiplier, c.FlexMultiplier, c.UltrafastMultiplier} {
		if m == nil || math.IsNaN(*m) || math.IsInf(*m, 0) || *m < 0 || *m > 1000 {
			return invalid()
		}
	}
	min := 0
	for i, t := range c.Tiers {
		max := 0
		if i < len(c.ContextLimits) {
			max = c.ContextLimits[i]
		}
		if t.MinTokens != min || t.MaxTokens != max {
			return invalid()
		}
		min = max
		for _, v := range []*float64{t.Input, t.Output, t.CacheRead, t.CacheWrite, t.CacheWrite1h, t.CacheWrite12h} {
			if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 1_000_000 {
				return invalid()
			}
		}
	}
	return nil
}

// No independent billing table/cache: read the exact same versioned plaza record.
// Exact SKU matching only; never strip suffixes or guess a family for ownership.
func (s *BillingService) resolvePlazaBilling(ctx context.Context, model string) (*ResolvedPricing, bool, error) {
	if s == nil || s.plazaBillingStore == nil {
		return nil, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	id := strings.ToLower(strings.TrimSpace(model))
	values, err := s.plazaBillingStore.GetMultiple(ctx, []string{plazaRecordKey(id)})
	if err != nil {
		return nil, false, fmt.Errorf("model plaza price read: %w", ErrModelPricingUnavailable)
	}
	raw, exists := values[plazaRecordKey(id)]
	if !exists {
		return nil, false, nil
	}
	var r plazaRecord
	if json.Unmarshal([]byte(raw), &r) != nil {
		return nil, false, fmt.Errorf("invalid model plaza record: %w", ErrModelPricingUnavailable)
	}
	c := r.CustomPlazaConfig
	if !plazaBillingOn(c) || r.Deleted {
		return nil, false, nil
	}
	if !strings.EqualFold(c.ID, id) || validatePlazaBillingConfig(c) != nil {
		return nil, true, ErrModelPricingUnavailable
	}
	rates := func(t CustomPlazaTier) *ModelPricing {
		return &ModelPricing{plazaAuthoritative: true, InputPricePerToken: *t.Input / 1e6, OutputPricePerToken: *t.Output / 1e6,
			CacheReadPricePerToken: *t.CacheRead / 1e6, CacheCreationPricePerToken: *t.CacheWrite / 1e6,
			CacheCreation5mPrice: *t.CacheWrite / 1e6, CacheCreation1hPrice: *t.CacheWrite1h / 1e6,
			CacheCreationPriceExplicit: true, CacheCreation12hPricePerToken: plazaRatePerToken(t.CacheWrite12h),
			SupportsCacheBreakdown: true, FastMultiplier: c.FastMultiplier, FlexMultiplier: c.FlexMultiplier,
			UltrafastMultiplierOverride: c.UltrafastMultiplier}
	}
	resolved := &ResolvedPricing{Mode: BillingModeToken, Source: PricingSourcePlaza, BasePricing: rates(c.Tiers[0]), longContextPricingEnabled: len(c.Tiers) > 1, SupportsCacheBreakdown: true}
	for _, t := range c.Tiers {
		var max *int
		if t.MaxTokens > 0 {
			v := t.MaxTokens
			max = &v
		}
		resolved.Intervals = append(resolved.Intervals, PricingInterval{MinTokens: t.MinTokens, MaxTokens: max,
			InputPrice: plazaRatePerToken(t.Input), OutputPrice: plazaRatePerToken(t.Output), CacheReadPrice: plazaRatePerToken(t.CacheRead),
			CacheWritePrice: plazaRatePerToken(t.CacheWrite), CacheWrite1hPrice: plazaRatePerToken(t.CacheWrite1h), CacheWrite12hPrice: plazaRatePerToken(t.CacheWrite12h)})
	}
	return resolved, true, nil
}

func plazaRatePerToken(v *float64) *float64 {
	if v == nil {
		return nil
	}
	n := *v / 1e6
	return &n
}
