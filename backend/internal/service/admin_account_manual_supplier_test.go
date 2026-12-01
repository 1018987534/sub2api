package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUpdateAccountPreservesCurrentManualSupplierAssociation(t *testing.T) {
	for _, current := range []string{"7", ""} {
		account := &Account{ID: 41, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Extra: map[string]any{}}
		if current != "" {
			account.Extra["manual_supplier_id"] = current
		}
		repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{41: account}}
		svc := &adminServiceImpl{accountRepo: repo}
		updated, err := svc.UpdateAccount(context.Background(), 41, &UpdateAccountInput{Extra: map[string]any{"manual_supplier_id": "stale", "custom": true}})
		require.NoError(t, err)
		require.Equal(t, true, updated.Extra["custom"])
		if current == "" {
			require.NotContains(t, updated.Extra, "manual_supplier_id")
		} else {
			require.Equal(t, current, updated.Extra["manual_supplier_id"])
		}
	}
}
