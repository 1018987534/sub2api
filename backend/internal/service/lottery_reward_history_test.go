package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGoodStudentRewardRecordsTrackClaimsAndLegacyCredits(t *testing.T) {
	s, _, ctx := newLotteryEligibilityFixture(t)
	sentAt := s.now()
	_, err := s.AwardGoodStudents(ctx, 1, "reward-history-0001", []int64{2, 3}, 7.25)
	require.NoError(t, err)
	before, err := s.ListGoodStudentRewardRecords(ctx, "pending", "", 1, 20)
	require.NoError(t, err)
	require.EqualValues(t, 2, before.Total)
	require.Len(t, before.Items, 2)
	for _, item := range before.Items {
		require.Equal(t, "pending", item.Status)
		require.Nil(t, item.ClaimedAt)
		require.Nil(t, item.CreditedAt)
		require.True(t, sentAt.Equal(item.CreatedAt))
		require.EqualValues(t, 1, item.CreatedBy)
		require.Equal(t, "eligibility-1@example.test", item.CreatorEmail)
		require.Equal(t, 10.0, rewardBalance(t, s, item.UserID), "reading never credits a reward")
	}
	current, err := s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	claimedAt := sentAt.Add(time.Hour)
	s.now = func() time.Time { return claimedAt }
	_, err = s.ClaimGoodStudentReward(ctx, 2, current.PendingRewards[0].ID)
	require.NoError(t, err)
	_, err = s.ClaimGoodStudentReward(ctx, 2, current.PendingRewards[0].ID)
	require.NoError(t, err)

	// Old direct credits have no claim row; ordinary lottery wins are unrelated.
	round := joinLotteryEligibilityFixture(t, s, ctx, 5)
	_, err = s.DrawRound(ctx, round.ID)
	require.NoError(t, err)
	legacyAt := sentAt.Add(-24 * time.Hour)
	_, err = s.db.ExecContext(ctx, `INSERT INTO lottery_reward_batches(request_id,created_by,user_ids,prize_amount,created_at) VALUES('reward-history-old',1,'[4]',2,$1)`, legacyAt)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `INSERT INTO lottery_winners(user_id,email_snapshot,prize_amount,balance_before,balance_after,awarded_at,reward_type,reward_batch_id) VALUES(4,'eligibility-4@example.test',2,10,12,$1,'good_student','reward-history-old')`, legacyAt)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `UPDATE users SET username='Student Two',status='disabled' WHERE id=2; UPDATE users SET deleted_at=NOW() WHERE id=3`)
	require.NoError(t, err)

	all, err := s.ListGoodStudentRewardRecords(ctx, "", "", 1, 20)
	require.NoError(t, err)
	require.EqualValues(t, 3, all.Total, "one row per reward, no duplicated claims or lottery wins")
	require.Len(t, all.Items, 3)
	require.EqualValues(t, 3, all.Items[0].UserID)
	require.Equal(t, "pending", all.Items[0].Status, "soft deletion does not erase history")
	claimed := all.Items[1]
	require.EqualValues(t, 2, claimed.UserID)
	require.Equal(t, "claimed", claimed.Status)
	require.Equal(t, "Student Two", claimed.Username)
	require.Equal(t, 7.25, claimed.Amount)
	require.NotNil(t, claimed.ClaimedAt)
	require.True(t, claimedAt.Equal(*claimed.ClaimedAt))
	require.True(t, claimedAt.Equal(*claimed.CreditedAt))
	legacy := all.Items[2]
	require.Equal(t, "credited", legacy.Status)
	require.Nil(t, legacy.ClaimedAt, "a direct credit must not invent a claim")
	require.True(t, legacyAt.Equal(*legacy.CreditedAt))
	for _, status := range []string{"pending", "claimed", "credited"} {
		filtered, err := s.ListGoodStudentRewardRecords(ctx, status, "", 1, 20)
		require.NoError(t, err)
		require.EqualValues(t, 1, filtered.Total)
		require.Len(t, filtered.Items, 1)
		require.Equal(t, status, filtered.Items[0].Status)
	}
	for _, query := range []string{"2", " STUDENT TWO ", "ELIGIBILITY-2@"} {
		filtered, err := s.ListGoodStudentRewardRecords(ctx, "claimed", query, 1, 20)
		require.NoError(t, err)
		require.Len(t, filtered.Items, 1)
		require.EqualValues(t, 2, filtered.Items[0].UserID)
	}
	empty, err := s.ListGoodStudentRewardRecords(ctx, "pending", "Student Two", 1, 20)
	require.NoError(t, err)
	require.Empty(t, empty.Items, "status and search are combined")
	var claims int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM lottery_reward_claims").Scan(&claims))
	require.Equal(t, 2, claims, "history never creates claim rows for legacy credits")
	require.Equal(t, 17.25, rewardBalance(t, s, 2))
	require.Equal(t, 10.0, rewardBalance(t, s, 3))
	t.Log("admin list: pending -> claimed with exact claim time, other recipient remains pending; historical direct credit distinguished, ordinary lottery excluded, no duplicate credit or history")
}

func TestGoodStudentRewardRecordsPaginationIsStable(t *testing.T) {
	s, _, ctx := newLotteryEligibilityFixture(t)
	_, err := s.db.ExecContext(ctx, `INSERT INTO users(id,email) SELECT n,'history-'||n||'@example.test' FROM generate_series(10,56) n`)
	require.NoError(t, err)
	ids := make([]int64, 55)
	for i := range ids {
		ids[i] = int64(i + 2)
	}
	_, err = s.AwardGoodStudents(ctx, 1, "reward-history-page", ids, 1)
	require.NoError(t, err)
	var seen []int64
	for page, count := range []int{20, 20, 15} {
		result, err := s.ListGoodStudentRewardRecords(ctx, "", "", page+1, 20)
		require.NoError(t, err)
		require.EqualValues(t, 55, result.Total)
		require.Equal(t, 3, result.Pages)
		require.Equal(t, page+1, result.Page)
		require.Len(t, result.Items, count)
		for _, item := range result.Items {
			require.EqualValues(t, 56-len(seen), item.UserID)
			seen = append(seen, item.UserID)
		}
	}
	for _, query := range []string{"%", "_", "' OR 1=1 --"} {
		result, err := s.ListGoodStudentRewardRecords(ctx, "", query, 1, 20)
		require.NoError(t, err)
		require.Zero(t, result.Total)
		encoded, err := json.Marshal(result.Items)
		require.NoError(t, err)
		require.JSONEq(t, "[]", string(encoded))
	}
	result, err := s.ListGoodStudentRewardRecords(ctx, "", "", 4, 20)
	require.NoError(t, err)
	require.Empty(t, result.Items)
	require.EqualValues(t, 55, result.Total)
	result, err = s.ListGoodStudentRewardRecords(ctx, "", "", 0, 0)
	require.NoError(t, err)
	require.Equal(t, 1, result.Page)
	require.Equal(t, 20, result.PageSize)
	result, err = s.ListGoodStudentRewardRecords(ctx, "", "", 1, 1000)
	require.NoError(t, err)
	require.Equal(t, 100, result.PageSize)
	require.Len(t, result.Items, 55)
}

func TestGoodStudentRewardRecordsRejectInvalidFilters(t *testing.T) {
	s := &LotteryService{}
	for _, filter := range [][2]string{{"all", ""}, {"CLAIMED", ""}, {"", strings.Repeat("x", 201)}} {
		_, err := s.ListGoodStudentRewardRecords(context.Background(), filter[0], filter[1], 1, 20)
		require.Error(t, err)
	}
}
