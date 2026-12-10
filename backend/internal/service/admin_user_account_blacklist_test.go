//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdminUserAccountBlacklist(t *testing.T) {
	for _, tc := range []struct {
		name       string
		old        []int64
		input      *[]int64
		want       []int64
		invalid    bool
		invalidate bool
	}{
		{name: "bind normalized IDs", input: blacklistIDs(22, 11, 11), want: []int64{11, 22}, invalidate: true},
		{name: "clear", old: []int64{11}, input: blacklistIDs(), want: []int64{}, invalidate: true},
		{name: "omit preserves", old: []int64{11}, want: []int64{11}},
		{name: "unchanged", old: []int64{11}, input: blacklistIDs(11, 11), want: []int64{11}},
		{name: "reject negative", input: blacklistIDs(-1), invalid: true},
		{name: "reject zero", input: blacklistIDs(0), invalid: true},
		{name: "reject missing", input: blacklistIDs(999), invalid: true},
		{name: "preserve deleted binding", old: []int64{999}, input: blacklistIDs(999), want: []int64{999}},
		{name: "replace deleted binding", old: []int64{999}, input: blacklistIDs(11), want: []int64{11}, invalidate: true},
		{name: "reject overflow", input: blacklistIDs(make([]int64, 1001)...), invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &rpmUserRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 42, Email: "fixture@example.invalid", BlockedAccountIDs: tc.old}}}
			accounts := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{11: {ID: 11, Name: "A"}, 22: {ID: 22, Name: "B"}}}
			invalidator := &authCacheInvalidatorStub{}
			svc := &adminServiceImpl{userRepo: repo, accountRepo: accounts, authCacheInvalidator: invalidator}
			user, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{BlockedAccountIDs: tc.input})
			if tc.invalid {
				require.Error(t, err)
				require.Nil(t, repo.lastUpdated)
				require.Empty(t, invalidator.userIDs)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, user.BlockedAccountIDs)
			if tc.invalidate {
				require.Equal(t, []int64{42}, invalidator.userIDs)
			} else {
				require.Empty(t, invalidator.userIDs)
			}
		})
	}
}

func blacklistIDs(ids ...int64) *[]int64 { result := append([]int64{}, ids...); return &result }

func TestUserAccountBlacklistSnapshot(t *testing.T) {
	svc := &APIKeyService{}
	key := &APIKey{ID: 7, UserID: 42, User: &User{ID: 42, BlockedAccountIDs: []int64{11, 22}}}
	snapshot := svc.snapshotFromAPIKey(context.Background(), key)
	payload, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: snapshot})
	require.NoError(t, err)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &cached))
	materialized, used, err := svc.applyAuthCacheEntry("fixture", &cached)
	require.NoError(t, err)
	require.True(t, used)
	require.Equal(t, []int64{11, 22}, materialized.User.BlockedAccountIDs)
	materialized.User.BlockedAccountIDs[0] = 99
	require.Equal(t, int64(11), cached.Snapshot.User.BlockedAccountIDs[0], "snapshot is immutable across requests")
	snapshot.Version = 28
	_, used, err = svc.applyAuthCacheEntry("fixture", &APIKeyAuthCacheEntry{Snapshot: snapshot})
	require.NoError(t, err)
	require.False(t, used, "legacy cache must not bypass new user policy")
}

func TestUserAccountBlacklistExclusionsAreIsolated(t *testing.T) {
	ids := []int64{11}
	ctx := WithUserAccountBlacklist(context.Background(), ids)
	ids[0] = 99
	retry := map[int64]struct{}{22: {}}
	merged := userAccountExclusions(ctx, retry)
	require.Contains(t, merged, int64(11))
	require.Contains(t, merged, int64(22))
	require.NotContains(t, retry, int64(11))
	delete(merged, 11)
	require.True(t, userAccountBlocked(ctx, 11))
	require.False(t, userAccountBlocked(context.Background(), 11))
}
