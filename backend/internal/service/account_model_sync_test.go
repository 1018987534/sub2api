package service

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

type modelSyncTestRepo struct {
	AccountRepository
	account  *Account
	applied  bool
	mapping  map[string]string
	snapshot *UpstreamModelSyncSnapshot
	writes   int
}

func (r *modelSyncTestRepo) GetByID(context.Context, int64) (*Account, error) { return r.account, nil }
func (r *modelSyncTestRepo) ListDueModelSyncAccounts(context.Context, time.Time, int) ([]int64, error) {
	return []int64{r.account.ID}, nil
}
func (r *modelSyncTestRepo) ApplyModelSync(_ context.Context, _ *Account, mapping map[string]string, snapshot *UpstreamModelSyncSnapshot) (bool, error) {
	r.writes++
	r.mapping = mapping
	r.snapshot = snapshot
	return r.applied, nil
}
func (r *modelSyncTestRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	for k, v := range updates {
		r.account.Extra[k] = v
	}
	return nil
}

func TestAutomaticModelSyncSupplierDefaultAndExplicitOverride(t *testing.T) {
	t.Run("duplicate keeps following choice but starts with no old sync result", func(t *testing.T) {
		copied, err := duplicateAccountExtra(map[string]any{UpstreamModelSyncSnapshotKey: map[string]any{"status": "ok"}, UpstreamModelSyncEnabledKey: false, "manual_supplier_id": "7"})
		require.NoError(t, err)
		require.NotContains(t, copied, UpstreamModelSyncSnapshotKey)
		require.Equal(t, false, copied[UpstreamModelSyncEnabledKey])
		require.Equal(t, "7", copied["manual_supplier_id"])
	})
	a := &Account{ID: 1, Type: AccountTypeAPIKey, Platform: PlatformDeepseek, Extra: map[string]any{"manual_supplier_id": "7"}}
	require.True(t, AutomaticModelSyncEnabled(a))
	a.Extra[UpstreamModelSyncEnabledKey] = false
	require.False(t, AutomaticModelSyncEnabled(a))
	a.Extra[UpstreamModelSyncEnabledKey] = true
	require.True(t, AutomaticModelSyncEnabled(a))
	delete(a.Extra, "manual_supplier_id")
	require.True(t, AutomaticModelSyncEnabled(a))
	delete(a.Extra, UpstreamModelSyncEnabledKey)
	require.False(t, AutomaticModelSyncEnabled(a))
	a.Type = AccountTypeOAuth
	a.Extra["manual_supplier_id"] = "7"
	require.False(t, AutomaticModelSyncEnabled(a))
}

func TestAccountModelSyncManualWhitelistKeepsAliases(t *testing.T) {
	account := &Account{ID: 7, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "base_url": "https://supplier.invalid", "model_mapping": map[string]any{"removed": "removed", "kept": "kept", "alias": "custom-target"}}, Extra: map[string]any{"manual_supplier_id": "2", "quota_used": 123, UpstreamModelSyncEnabledKey: false}}
	repo := &modelSyncTestRepo{account: account, applied: true}
	svc := NewAccountModelSyncService(repo, nil)
	defer svc.Stop()
	svc.fetch = func(context.Context, *Account) ([]string, []string, error) {
		return []string{"kept", " added ", "added"}, nil, nil
	}
	snapshot, err := svc.Sync(context.Background(), 7, false)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"kept": "kept", "added": "added", "alias": "custom-target"}, repo.mapping)
	require.Equal(t, 1, snapshot.Added)
	require.Equal(t, 1, snapshot.Removed)
	require.Equal(t, 3, snapshot.ModelCount)
	require.NotNil(t, snapshot.LastSuccessAt)
	require.WithinDuration(t, time.Now().Add(30*time.Minute), snapshot.NextSyncAt, 2*time.Second)
	require.Equal(t, "fixture", account.Credentials["api_key"])
	require.Equal(t, 123, account.Extra["quota_used"])
	require.Contains(t, account.Credentials["model_mapping"], "removed", "input snapshot must remain untouched")
}

func TestAccountModelSyncFailureKeepsWhitelistAndLastSuccess(t *testing.T) {
	for _, test := range []struct {
		name   string
		models []string
		err    error
	}{
		{"network", nil, errors.New("sensitive upstream response")},
		{"empty", nil, nil},
		{"invalid", []string{" ", "*"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			last := time.Now().Add(-time.Hour).UTC()
			a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"old": "old", "alias": "other"}}, Extra: map[string]any{UpstreamModelSyncSnapshotKey: UpstreamModelSyncSnapshot{LastSuccessAt: &last, ModelCount: 2}}}
			repo := &modelSyncTestRepo{account: a, applied: true}
			svc := NewAccountModelSyncService(repo, nil)
			defer svc.Stop()
			svc.fetch = func(context.Context, *Account) ([]string, []string, error) { return test.models, nil, test.err }
			_, err := svc.Sync(context.Background(), 1, false)
			require.Error(t, err)
			require.Nil(t, repo.mapping)
			require.Equal(t, 1, repo.writes)
			require.Equal(t, "failed", repo.snapshot.Status)
			require.NotContains(t, repo.snapshot.Error, "sensitive")
			require.WithinDuration(t, last, *repo.snapshot.LastSuccessAt, time.Second)
			require.Equal(t, 2, repo.snapshot.ModelCount)
		})
	}
}

func TestAccountModelSyncDisabledAndStaleResults(t *testing.T) {
	a := &Account{ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{}, Extra: map[string]any{UpstreamModelSyncEnabledKey: false}}
	repo := &modelSyncTestRepo{account: a}
	svc := NewAccountModelSyncService(repo, nil)
	defer svc.Stop()
	calls := 0
	svc.fetch = func(context.Context, *Account) ([]string, []string, error) {
		calls++
		return []string{"gemini-test"}, nil, nil
	}
	_, err := svc.Sync(context.Background(), 1, true)
	require.ErrorIs(t, err, ErrModelSyncChanged)
	require.Zero(t, calls)
	require.Zero(t, repo.writes)
	_, err = svc.Sync(context.Background(), 1, false)
	require.ErrorIs(t, err, ErrModelSyncChanged)
	require.Equal(t, 1, calls)
	repo.applied = true
	require.NoError(t, svc.SetEnabled(context.Background(), 1, true))
	require.NoError(t, svc.RunDue(context.Background()))
	require.Equal(t, 2, calls)
}
