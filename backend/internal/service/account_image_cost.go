package service

// AccountImageCostSnapshot freezes the cost quote when a batch is submitted.
// New fixed-price group jobs use UnitPrice=1 and the synced account rate,
// including the payment fee once. Older snapshots keep their original meaning.
type AccountImageCostSnapshot struct {
	UnitPrice      float64 `json:"unit_price"`
	RateMultiplier float64 `json:"rate_multiplier"`
}

// withGroupImageBilling records the pricing branch actually used, including
// refreshed group prices. A channel/default image quote alone does not opt in.
func withGroupImageBilling(cost *CostBreakdown, enabled bool) *CostBreakdown {
	if cost != nil && enabled {
		cost.groupImageBilling = true
	}
	return cost
}

func accountImageCostSnapshot(account *Account, groupFixedImageBilling bool) *AccountImageCostSnapshot {
	if account == nil || !groupFixedImageBilling {
		return nil
	}
	return &AccountImageCostSnapshot{UnitPrice: 1, RateMultiplier: account.BillingRateMultiplier()}
}

// applyAccountImageCost uses successful image count as the account cost base.
// Customer prices, image size, and deprecated manual image rules do not enter
// the formula. Token-priced, mixed, video, and nonfixed group requests keep
// their existing account-cost calculation.
func applyAccountImageCost(log *UsageLog, account *Account, imageEndpoint bool, cost *CostBreakdown) bool {
	if account == nil || !imageEndpoint || cost == nil || !cost.groupImageBilling ||
		log == nil || log.ImageCount <= 0 || log.VideoCount > 0 || log.BillingMode == nil ||
		(*log.BillingMode != string(BillingModeImage) && *log.BillingMode != string(BillingModePerRequest)) {
		return false
	}
	base := float64(log.ImageCount)
	rate := account.BillingRateMultiplier()
	log.AccountStatsCost = &base
	log.AccountRateMultiplier = &rate
	return true
}
