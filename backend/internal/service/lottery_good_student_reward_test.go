package service

import (
	"context"
	"math"
	"sync"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestGoodStudentRewardsCreditAndNotify(t *testing.T) {
	svc, cfg, ctx := newLotteryEligibilityFixture(t)
	round := joinLotteryEligibilityFixture(t, svc, ctx, 1)
	result, err := svc.AwardGoodStudents(ctx, 1, "reward-credit-0001", []int64{3, 2, 2}, 7.25)
	require.NoError(t, err)
	require.Equal(t, 2, result.AwardedCount)
	require.Equal(t, 14.5, result.TotalAmount)
	require.False(t, result.Replayed)
	replay, err := svc.AwardGoodStudents(ctx, 1, "reward-credit-0001", []int64{2, 3}, 7.25)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	for _, id := range []int64{1, 2, 3, 4} {
		var balance float64
		require.NoError(t, svc.db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, id).Scan(&balance))
		if id == 2 || id == 3 {
			require.Equal(t, 17.25, balance)
		} else {
			require.Equal(t, 10.0, balance)
		}
		current, err := svc.GetCurrent(ctx, id)
		require.NoError(t, err)
		require.Equal(t, round.ID, current.CurrentRound.ID)
		require.Equal(t, 1, current.CurrentRound.ParticipantCount)
		if id == 2 || id == 3 {
			require.Positive(t, current.UnreadWinnerID)
			require.Len(t, current.MyRecentWinners, 1)
			require.Equal(t, GoodStudentRewardType, current.MyRecentWinners[0].RewardType)
			require.Zero(t, current.MyRecentWinners[0].RoundNo)
			require.NotContains(t, current.MyRecentWinners[0].Email, "eligibility-")
		} else {
			require.Zero(t, current.UnreadWinnerID)
			require.Empty(t, current.MyRecentWinners)
		}
	}
	// History shares the exact committed ledger; it does not fabricate recharge.
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, svc.db)))
	history, total, err := listLotteryBalanceHistory(ctx, client, 2, 0, 20)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, history, 1)
	require.Equal(t, GoodStudentRewardTitle, history[0].Notes)
	require.Equal(t, 7.25, history[0].Value)
	require.Equal(t, 10.0, *history[0].BalanceBefore)
	require.Equal(t, 17.25, *history[0].BalanceAfter)
	var recharge int
	require.NoError(t, svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM redeem_codes WHERE used_by=2`).Scan(&recharge))
	require.Zero(t, recharge)
	announcement, err := svc.GetAnnouncement(ctx)
	require.NoError(t, err)
	require.Empty(t, announcement.RecentWinners, "direct rewards cannot masquerade as drawn rounds in the QQ notifier")
	cfg.Enabled = false
	_, err = svc.UpdateConfig(ctx, cfg)
	require.NoError(t, err)
	current, err := svc.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.False(t, current.Enabled)
	require.Positive(t, current.UnreadWinnerID, "rewards remain visible with the lottery disabled")
	first := current.UnreadWinnerID
	require.NoError(t, svc.MarkRead(ctx, 2, 0, first))
	current, err = svc.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Zero(t, current.UnreadWinnerID)
	_, err = svc.AwardGoodStudents(ctx, 1, "reward-credit-0002", []int64{2}, 0.01)
	require.NoError(t, err)
	current, err = svc.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Greater(t, current.UnreadWinnerID, first)
	content, err := migrations.FS.ReadFile("263_good_student_rewards.sql")
	require.NoError(t, err)
	_, err = svc.db.ExecContext(ctx, string(content))
	require.NoError(t, err, "migration can be reapplied without duplicating rewards")
	t.Log("users 2/3: 10 -> 17.25; duplicate: unchanged; non-recipients: 10; badge unread -> read -> new reward unread; disabled lottery keeps rewards; ledger/recharge/round isolation verified")
}

func TestGoodStudentRewardsAtomicityAndConcurrentRetry(t *testing.T) {
	svc, _, ctx := newLotteryEligibilityFixture(t)
	_, err := svc.db.ExecContext(ctx, `UPDATE users SET status='disabled' WHERE id=8; UPDATE users SET deleted_at=NOW() WHERE id=9`)
	require.NoError(t, err)
	for _, ids := range [][]int64{{2, 999}, {2, 8}, {2, 9}} {
		_, err := svc.AwardGoodStudents(ctx, 1, "reward-atomic-0001", ids, 5)
		require.Error(t, err)
		var balance float64
		require.NoError(t, svc.db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=2`).Scan(&balance))
		require.Equal(t, 10.0, balance)
	}
	var rows int
	require.NoError(t, svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM lottery_reward_batches`).Scan(&rows))
	require.Zero(t, rows)
	var group sync.WaitGroup
	failures := make(chan error, 8)
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := svc.AwardGoodStudents(context.Background(), 1, "reward-parallel-01", []int64{3, 2}, 2.5)
			failures <- err
		}()
	}
	group.Wait()
	close(failures)
	for err := range failures {
		require.NoError(t, err)
	}
	for _, id := range []int64{2, 3} {
		var balance float64
		require.NoError(t, svc.db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, id).Scan(&balance))
		require.Equal(t, 12.5, balance)
	}
	for _, tc := range []struct {
		admin  int64
		ids    []int64
		amount float64
	}{{1, []int64{2, 3}, 3}, {1, []int64{2}, 2.5}, {2, []int64{2, 3}, 2.5}} {
		_, err := svc.AwardGoodStudents(ctx, tc.admin, "reward-parallel-01", tc.ids, tc.amount)
		require.Error(t, err)
	}
	require.NoError(t, svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM lottery_winners`).Scan(&rows))
	require.Equal(t, 2, rows)
	t.Log("8 concurrent requests: one batch / two ledger rows / each user +2.50; missing, disabled and deleted users roll back the full batch; changed payload/admin rejected")
}

func TestGoodStudentRewardsRejectInvalidInput(t *testing.T) {
	svc := &LotteryService{}
	for _, amount := range []float64{0, -1, 0.001, 1000000.01, math.NaN(), math.Inf(1)} {
		_, err := svc.AwardGoodStudents(context.Background(), 1, "reward-invalid-01", []int64{2}, amount)
		require.Error(t, err)
	}
	for _, ids := range [][]int64{nil, {}, {0}, {-1}, make([]int64, 101)} {
		_, err := svc.AwardGoodStudents(context.Background(), 1, "reward-invalid-01", ids, 1)
		require.Error(t, err)
	}
	_, err := svc.AwardGoodStudents(context.Background(), 1, "short", []int64{2}, 1)
	require.Error(t, err)
}

func TestGoodStudentRewardMigrationPreservesHistoricalAwards(t *testing.T) {
	svc, _, ctx := newLotteryEligibilityFixture(t)
	// Restore the schema present before this release, then create a real draw.
	_, err := svc.db.ExecContext(ctx, `ALTER TABLE lottery_winners DROP CONSTRAINT lottery_winners_reward_source_check;
        ALTER TABLE lottery_winners DROP COLUMN reward_type;
        ALTER TABLE lottery_winners DROP COLUMN reward_batch_id;
        ALTER TABLE lottery_winners ALTER COLUMN round_id SET NOT NULL;
        ALTER TABLE lottery_winners ALTER COLUMN participant_id SET NOT NULL;
        ALTER TABLE lottery_balance_ledger ALTER COLUMN round_id SET NOT NULL;
        DROP TABLE lottery_reward_batches`)
	require.NoError(t, err)
	round := joinLotteryEligibilityFixture(t, svc, ctx, 2)
	draw, err := svc.DrawRound(ctx, round.ID)
	require.NoError(t, err)
	require.Len(t, draw.Winners, 1)
	content, err := migrations.FS.ReadFile("263_good_student_rewards.sql")
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		_, err = svc.db.ExecContext(ctx, string(content))
		require.NoError(t, err)
	}
	current, err := svc.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Len(t, current.MyRecentWinners, 1)
	require.Equal(t, "lottery", current.MyRecentWinners[0].RewardType)
	require.Equal(t, round.RoundNo, current.MyRecentWinners[0].RoundNo)
	var balance float64
	require.NoError(t, svc.db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=2`).Scan(&balance))
	require.Equal(t, 15.0, balance)
	_, err = svc.AwardGoodStudents(ctx, 1, "reward-migration-01", []int64{2}, 2)
	require.NoError(t, err)
	current, err = svc.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Len(t, current.MyRecentWinners, 2)
	require.Equal(t, GoodStudentRewardType, current.MyRecentWinners[0].RewardType)
	require.Equal(t, "lottery", current.MyRecentWinners[1].RewardType)
	t.Log("legacy lottery award retained once after migration and reapplication; direct reward coexists with historical round")
}
