//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGatewayGroupSwitchAcrossPlatformsAndLoadModes(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformAntigravity} {
		for _, loadBatch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/loadBatch=%t", platform, loadBatch), func(t *testing.T) {
				groupA, groupB := int64(1), int64(2)
				cache := newSessionRouteTestCache()
				ctx := sessionRouteTestContext(42)
				accountType := AccountTypeOAuth
				if platform == PlatformAnthropic {
					accountType = AccountTypeAPIKey
				}
				repo := &mockAccountRepoForPlatform{accounts: []Account{
					{ID: 11, Platform: platform, Type: accountType, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 0, GroupIDs: []int64{1, 2}},
					{ID: 22, Platform: platform, Type: accountType, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 10, GroupIDs: []int64{1, 2}},
				}, accountsByID: map[int64]*Account{}}
				for i := range repo.accounts {
					repo.accounts[i].AccountGroups = []AccountGroup{{AccountID: repo.accounts[i].ID, GroupID: 1}, {AccountID: repo.accounts[i].ID, GroupID: 2}}
					repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
				}
				cfg := testConfig()
				cfg.Gateway.Scheduling.LoadBatchEnabled = loadBatch
				groups := &mockGroupRepoForGateway{groups: map[int64]*Group{
					1: {ID: 1, Platform: platform, Status: StatusActive, Hydrated: true},
					2: {ID: 2, Platform: platform, Status: StatusActive, Hydrated: true},
				}}
				svc := &GatewayService{accountRepo: repo, groupRepo: groups, cache: cache, cfg: cfg, concurrencyService: NewConcurrencyService(&mockConcurrencyCache{})}
				require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupA, "conversation", 11))
				require.NoError(t, svc.BindStickySession(ctx, &groupB, "conversation", 11))
				model := "claude-sonnet-4-6"
				if platform != PlatformAnthropic {
					model = "gemini-2.5-pro"
				}
				baselineCtx := context.WithValue(ctx, groupSwitchSelectionContextKey{}, true)
				baseline, err := svc.selectAccountWithLoadAwareness(baselineCtx, &groupB, "conversation", model, nil, "", 42)
				require.NoError(t, err)
				require.Equal(t, int64(11), baseline.Account.ID)
				releaseGroupSwitchSelection(baseline)
				selection, err := svc.SelectAccountWithLoadAwareness(ctx, &groupB, "conversation", model, nil, "", 42)
				require.NoError(t, err)
				require.Equal(t, int64(22), selection.Account.ID)
				releaseGroupSwitchSelection(selection)
				require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupB, "conversation", 22))
				selection, err = svc.SelectAccountWithLoadAwareness(ctx, &groupB, "conversation", model, nil, "", 42)
				require.NoError(t, err)
				require.Equal(t, int64(22), selection.Account.ID)
				releaseGroupSwitchSelection(selection)
				selection, err = svc.SelectAccountWithLoadAwareness(ctx, &groupA, "conversation", model, nil, "", 42)
				require.NoError(t, err)
				require.Equal(t, int64(11), selection.Account.ID)
				releaseGroupSwitchSelection(selection)
				// The direct selector and the load-aware selector share the policy.
				account, err := svc.SelectAccountForModelWithExclusions(ctx, &groupA, "conversation", model, nil)
				require.NoError(t, err)
				require.Equal(t, int64(11), account.ID)
				require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupA, "conversation", 11))
				repo.accounts[1].Schedulable = false
				selection, err = svc.SelectAccountWithLoadAwareness(ctx, &groupB, "conversation", model, nil, "", 42)
				require.NoError(t, err)
				require.Equal(t, int64(11), selection.Account.ID, "unavailable alternate must not prevent fallback")
				releaseGroupSwitchSelection(selection)
				_, err = svc.SelectAccountWithLoadAwareness(ctx, &groupB, "conversation", model, map[int64]struct{}{11: {}}, "", 42)
				require.ErrorIs(t, err, ErrNoAvailableAccounts, "hard-excluded previous account cannot return through fallback")
			})
		}
	}
}
