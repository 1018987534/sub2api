package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// AccountImageCostPricingExtraKey contains upstream prices, independently of
// customer/group pricing and the token multiplier maintained by probes.
const AccountImageCostPricingExtraKey = "image_cost_pricing"

type AccountImageCostPricing struct {
	Model          string   `json:"model"`
	Price1K        *float64 `json:"price_1k"`
	Price2K        *float64 `json:"price_2k"`
	Price4K        *float64 `json:"price_4k"`
	RateMultiplier *float64 `json:"rate_multiplier"`
}

// AccountImageCostSnapshot is frozen when a batch is submitted. The rate
// includes the account's payment fee exactly once; UnitPrice is before rates.
type AccountImageCostSnapshot struct {
	UnitPrice      float64 `json:"unit_price"`
	RateMultiplier float64 `json:"rate_multiplier"`
}

func accountImageCostPricing(extra map[string]any) ([]AccountImageCostPricing, error) {
	raw, exists := extra[AccountImageCostPricingExtraKey]
	if !exists || raw == nil {
		return nil, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var rules []AccountImageCostPricing
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rules); err != nil {
		return nil, err
	}
	if len(rules) > 32 {
		return nil, fmt.Errorf("at most 32 image cost rules are allowed")
	}
	seen := make(map[string]bool, len(rules))
	for i := range rules {
		rule := &rules[i]
		rule.Model = strings.ToLower(strings.TrimSpace(rule.Model))
		if rule.Model == "" || len(rule.Model) > 200 || (rule.Model != "*" && strings.Contains(rule.Model, "*")) || seen[rule.Model] {
			return nil, fmt.Errorf("image cost models must be unique exact model IDs or *")
		}
		seen[rule.Model] = true
		for _, value := range []*float64{rule.Price1K, rule.Price2K, rule.Price4K, rule.RateMultiplier} {
			if value == nil || !validImageCostNumber(*value) {
				return nil, fmt.Errorf("image cost rules require finite non-negative 1K/2K/4K prices and a multiplier")
			}
		}
	}
	return rules, nil
}

func validImageCostNumber(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func ValidateAccountImageCostExtra(extra map[string]any) error {
	if _, err := accountImageCostPricing(extra); err != nil {
		return infraerrors.BadRequest("INVALID_IMAGE_COST_PRICING", err.Error())
	}
	return nil
}

func accountImageCostRule(account *Account, models ...string) *AccountImageCostPricing {
	if account == nil {
		return nil
	}
	rules, err := accountImageCostPricing(account.Extra)
	if err != nil {
		return nil // API writes reject malformed rules; preserve legacy reads.
	}
	for _, model := range models {
		model = strings.ToLower(strings.TrimSpace(model))
		if model == "" {
			continue
		}
		for i := range rules {
			if rules[i].Model == model {
				return &rules[i]
			}
		}
	}
	for i := range rules {
		if rules[i].Model == "*" {
			return &rules[i]
		}
	}
	return nil
}

func (p *AccountImageCostPricing) unitPrice(size string) float64 {
	switch NormalizeImageBillingTierOrDefault(size) {
	case ImageBillingSize1K:
		return *p.Price1K
	case ImageBillingSize4K:
		return *p.Price4K
	default:
		return *p.Price2K
	}
}

func accountImageCostSnapshot(account *Account, model, size string) *AccountImageCostSnapshot {
	rule := accountImageCostRule(account, model)
	if rule == nil {
		return nil
	}
	return &AccountImageCostSnapshot{UnitPrice: rule.unitPrice(size), RateMultiplier: account.ApplyUpstreamPaymentFee(*rule.RateMultiplier)}
}

// applyAccountImageCost overrides only per-image cost, never token-priced media
// or video. Existing readers share the stored base × effective account rate.
func applyAccountImageCost(log *UsageLog, account *Account, models ...string) bool {
	if log == nil || log.ImageCount <= 0 || log.VideoCount > 0 || log.BillingMode == nil ||
		(*log.BillingMode != string(BillingModeImage) && *log.BillingMode != string(BillingModePerRequest)) {
		return false
	}
	rule := accountImageCostRule(account, models...)
	if rule == nil {
		return false
	}
	remaining := log.ImageCount
	base := 0.0
	// Breakdown can also contain image cache token counters. Only the three
	// image tiers count, bounded by the successful image count.
	for _, tier := range []string{ImageBillingSize4K, ImageBillingSize2K, ImageBillingSize1K} {
		count := min(max(log.ImageSizeBreakdown[tier], 0), remaining)
		base += float64(count) * rule.unitPrice(tier)
		remaining -= count
	}
	base += float64(remaining) * rule.unitPrice(optionalStringValue(log.ImageSize))
	rate := account.ApplyUpstreamPaymentFee(*rule.RateMultiplier)
	log.AccountStatsCost = &base
	log.AccountRateMultiplier = &rate
	return true
}
