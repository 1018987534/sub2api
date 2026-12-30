package service

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestGoodStudentRewardRankingUsesRangeAndStableAmountOrder(t *testing.T) {
	s, _, ctx := newLotteryEligibilityFixture(t)
	end := s.now()
	start := end.Add(-7 * 24 * time.Hour)
	_, err := s.db.ExecContext(ctx, `DELETE FROM redeem_codes;
 UPDATE users SET status='disabled' WHERE id=4; UPDATE users SET deleted_at=NOW() WHERE id=5;
 UPDATE users SET username='student two' WHERE id=2`)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `INSERT INTO redeem_codes(used_by,type,value,used_at) VALUES
 (1,'balance',5,$1),(1,'admin_balance',10,$2),
 (2,'balance',20,$2),(3,'balance',20,$2),
 (4,'balance',500,$2),(5,'balance',500,$2),
 (6,'balance',100,$3),(6,'balance',100,$4),
 (6,'lottery_reward',100,$2),(6,'subscription',100,$2),
 (6,'balance',-100,$2),(6,'balance',100,NULL)`, start, end.Add(-time.Hour), start.Add(-time.Second), end)
	require.NoError(t, err)
	page, err := s.ListGoodStudentRewardUsers(ctx, start, end, "", 1, 2)
	require.NoError(t, err)
	require.EqualValues(t, 3, page.Total)
	require.Equal(t, 2, page.Pages)
	require.Len(t, page.Items, 2)
	require.EqualValues(t, 2, page.Items[0].ID)
	require.EqualValues(t, 3, page.Items[1].ID)
	require.Equal(t, 20.0, page.Items[0].RechargeAmount)
	page, err = s.ListGoodStudentRewardUsers(ctx, start, end, "", 2, 2)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.EqualValues(t, 1, page.Items[0].ID)
	require.Equal(t, 15.0, page.Items[0].RechargeAmount)
	require.EqualValues(t, 2, page.Items[0].RechargeCount)
	for _, search := range []string{"2", "STUDENT TWO", "eligibility-2@"} {
		page, err = s.ListGoodStudentRewardUsers(ctx, start, end, search, 1, 20)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.EqualValues(t, 2, page.Items[0].ID)
	}
	page, err = s.ListGoodStudentRewardUsers(ctx, start, end, "%", 1, 20)
	require.NoError(t, err)
	require.Empty(t, page.Items)
	page, err = s.ListGoodStudentRewardUsers(ctx, start, end, "", 3, 2)
	require.NoError(t, err)
	require.EqualValues(t, 3, page.Total)
	require.Empty(t, page.Items)
	_, err = s.AwardGoodStudents(ctx, 1, "reward-ranking-001", []int64{2}, 50)
	require.NoError(t, err)
	current, err := s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	_, err = s.ClaimGoodStudentReward(ctx, 2, current.PendingRewards[0].ID)
	require.NoError(t, err)
	page, err = s.ListGoodStudentRewardUsers(ctx, start, end, "2", 1, 20)
	require.NoError(t, err)
	require.Equal(t, 20.0, page.Items[0].RechargeAmount, "rewards never count as recharges")
	t.Log("range start included/end excluded; amounts 20,20,15; ties by user ID; pagination and search verified; disabled/deleted/non-balance/unused/negative/claimed gifts excluded")
}

func TestGoodStudentRewardRankingRejectsInvalidRange(t *testing.T) {
	s := &LotteryService{}
	now := time.Now()
	for _, pair := range [][2]time.Time{{{}, now}, {now, {}}, {now, now}, {now, now.Add(-time.Hour)}, {now.Add(-3661 * 24 * time.Hour), now}} {
		_, err := s.ListGoodStudentRewardUsers(context.Background(), pair[0], pair[1], "", 1, 20)
		require.Error(t, err)
	}
}
