package service

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// CustomPlazaGroupOffer is display-only: exact-model group reference prices,
// never a billing source. Token prices use coins/1M; other prices use coins/unit.
type CustomPlazaGroupOffer struct {
	GroupID     int64               `json:"group_id"`
	GroupName   string              `json:"group_name"`
	Unit        string              `json:"unit"`
	UnitPrice   *float64            `json:"unit_price,omitempty"`
	Rounding    string              `json:"rounding,omitempty"`
	Tiers       []CustomPlazaTier   `json:"tiers,omitempty"`
	TimePricing *ChannelTimePricing `json:"time_pricing,omitempty"`
	Note        string              `json:"note,omitempty"`
}

func validatePlazaGroupOffers(offers []CustomPlazaGroupOffer, groupOnly bool) error {
	invalid := func() error {
		return infraerrors.BadRequest("CUSTOM_PLAZA_INVALID_OFFER", "invalid group reference price, unit, tiers or time pricing")
	}
	if len(offers) > 32 || groupOnly && len(offers) == 0 {
		return invalid()
	}
	seen := map[int64]bool{}
	validPrice := func(v *float64) bool {
		return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 && *v <= 1_000_000
	}
	for _, offer := range offers {
		if offer.GroupID <= 0 || seen[offer.GroupID] || strings.TrimSpace(offer.GroupName) == "" || utf8.RuneCountInString(offer.GroupName) > 80 || strings.ContainsFunc(offer.GroupName, unicode.IsControl) || utf8.RuneCountInString(offer.Note) > 500 || strings.ContainsFunc(offer.Note, unicode.IsControl) {
			return invalid()
		}
		if hasInternalSourceText(offer.GroupName) || hasInternalSourceText(offer.Note) {
			return infraerrors.BadRequest("CUSTOM_PLAZA_INTERNAL_DISPLAY_TEXT", "customer display text must not contain source or internal routing details")
		}
		seen[offer.GroupID] = true
		if offer.TimePricing != nil && (len(offer.TimePricing.Periods) == 0 || len(offer.TimePricing.Periods) > 24 || len(offer.TimePricing.ExcludedDates) > 366 || validateChannelTimePricing(offer.TimePricing) != nil) {
			return invalid()
		}
		if offer.Unit != "tokens" {
			switch offer.Unit {
			case "requests", "pages", "characters", "seconds", "images":
			default:
				return invalid()
			}
			if !validPrice(offer.UnitPrice) || len(offer.Tiers) != 0 || offer.TimePricing != nil || offer.Rounding != "" && (offer.Unit != "seconds" || offer.Rounding != "ceil") {
				return invalid()
			}
			continue
		}
		if offer.UnitPrice != nil || offer.Rounding != "" || len(offer.Tiers) == 0 || len(offer.Tiers) > 8 {
			return invalid()
		}
		min := 0
		for i, tier := range offer.Tiers {
			if tier.MinTokens != min || i == len(offer.Tiers)-1 && tier.MaxTokens != 0 || i < len(offer.Tiers)-1 && (tier.MaxTokens <= min || tier.MaxTokens > 1_000_000_000) || !validPrice(tier.Input) || !validPrice(tier.Output) {
				return invalid()
			}
			for _, field := range tier.CustomPlazaRates.fields() {
				if *field != nil && !validPrice(*field) {
					return invalid()
				}
			}
			min = tier.MaxTokens
		}
	}
	return nil
}

// Protect public reads of legacy records without mutating administrator data.
func publicPlazaGroupOffers(offers []CustomPlazaGroupOffer) []CustomPlazaGroupOffer {
	if offers == nil {
		return nil
	}
	public := append([]CustomPlazaGroupOffer(nil), offers...)
	for i := range public {
		if hasInternalSourceText(public[i].GroupName) {
			public[i].GroupName = "Service"
		}
		if hasInternalSourceText(public[i].Note) {
			public[i].Note = ""
		}
	}
	return public
}
