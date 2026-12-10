package dto

import (
	"encoding/json"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestUserAccountBlacklistAdminOnly(t *testing.T) {
	user := &service.User{ID: 42, BlockedAccountIDs: []int64{11}, BlockedAccounts: []service.UserBlockedAccount{{ID: 11, Name: "fixture"}}}
	admin, err := json.Marshal(UserFromServiceAdmin(user))
	require.NoError(t, err)
	require.Contains(t, string(admin), `"blocked_account_ids":[11]`)
	require.Contains(t, string(admin), `"blocked_accounts"`)
	public, err := json.Marshal(UserFromService(user))
	require.NoError(t, err)
	require.NotContains(t, string(public), "blocked_account")
	empty, err := json.Marshal(UserFromServiceAdmin(&service.User{}))
	require.NoError(t, err)
	require.Contains(t, string(empty), `"blocked_account_ids":[]`)
}
