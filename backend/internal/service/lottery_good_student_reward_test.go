package service

import (
	"context"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
	"math"
	"sync"
	"testing"
)

func rewardBalance(t *testing.T, s *LotteryService, id int64) float64 {
	t.Helper()
	var balance float64
	require.NoError(t, s.db.QueryRow("SELECT balance FROM users WHERE id=$1", id).Scan(&balance))
	return balance
}

func TestGoodStudentRewardsRequireClaimAndNotify(t *testing.T) {
	s, cfg, ctx := newLotteryEligibilityFixture(t)
	round := joinLotteryEligibilityFixture(t, s, ctx, 1)
	result, err := s.AwardGoodStudents(ctx, 1, "reward-credit-0001", []int64{3, 2, 2}, 7.25)
	require.NoError(t, err)
	require.Equal(t, 2, result.AwardedCount)
	require.Equal(t, 14.5, result.TotalAmount)
	require.False(t, result.Replayed)
	replay, err := s.AwardGoodStudents(ctx, 1, "reward-credit-0001", []int64{2, 3}, 7.25)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	var claimID int64
	for _, id := range []int64{1, 2, 3, 4} {
		require.Equal(t, 10.0, rewardBalance(t, s, id), "sending must not credit")
		current, err := s.GetCurrent(ctx, id)
		require.NoError(t, err)
		require.Equal(t, round.ID, current.CurrentRound.ID)
		require.Equal(t, 1, current.CurrentRound.ParticipantCount)
		require.Zero(t, current.UnreadWinnerID)
		require.Empty(t, current.RecentWinners)
		require.Empty(t, current.MyRecentWinners)
		if id == 2 || id == 3 {
			require.Len(t, current.PendingRewards, 1)
			require.Equal(t, 7.25, current.PendingRewards[0].Amount)
			if id == 2 {
				claimID = current.PendingRewards[0].ID
			}
		} else {
			require.Empty(t, current.PendingRewards)
		}
	}
	require.NoError(t, s.MarkRead(ctx, 2, round.ID, 0))
	current, err := s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Len(t, current.PendingRewards, 1, "viewing never clears an unclaimed reward")
	_, err = s.ClaimGoodStudentReward(ctx, 3, claimID)
	require.Error(t, err, "another recipient cannot claim")
	cfg.Enabled = false
	_, err = s.UpdateConfig(ctx, cfg)
	require.NoError(t, err)
	claimed, err := s.ClaimGoodStudentReward(ctx, 2, claimID)
	require.NoError(t, err)
	require.False(t, claimed.Replayed)
	claimed, err = s.ClaimGoodStudentReward(ctx, 2, claimID)
	require.NoError(t, err)
	require.True(t, claimed.Replayed)
	require.Equal(t, 17.25, rewardBalance(t, s, 2))
	require.Equal(t, 10.0, rewardBalance(t, s, 3))
	current, err = s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.False(t, current.Enabled)
	require.Empty(t, current.PendingRewards)
	require.Len(t, current.RecentWinners, 1)
	require.Equal(t, GoodStudentRewardType, current.RecentWinners[0].RewardType)
	require.Empty(t, current.MyRecentWinners, "do not duplicate a new claim in another page section")
	other, err := s.GetCurrent(ctx, 3)
	require.NoError(t, err)
	require.Empty(t, other.RecentWinners)
	require.Len(t, other.PendingRewards, 1)
	announcement, err := s.GetAnnouncement(ctx)
	require.NoError(t, err)
	require.Empty(t, announcement.RecentWinners)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, s.db)))
	history, total, err := listLotteryBalanceHistory(ctx, client, 2, 0, 20)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, history, 1)
	require.Equal(t, GoodStudentRewardTitle, history[0].Notes)
	require.Equal(t, 10.0, *history[0].BalanceBefore)
	require.Equal(t, 17.25, *history[0].BalanceAfter)
	var recharge int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM redeem_codes WHERE used_by=2").Scan(&recharge))
	require.Zero(t, recharge)
	require.NoError(t, s.MarkRead(ctx, 2, 0, current.UnreadWinnerID))
	current, err = s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Zero(t, current.UnreadWinnerID)
	_, err = s.AwardGoodStudents(ctx, 1, "reward-credit-0002", []int64{2}, 0.01)
	require.NoError(t, err)
	current, err = s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Len(t, current.PendingRewards, 1)
	require.Len(t, current.RecentWinners, 1)
	t.Log("send: balance 10.00, pending 1, records 0; view: pending remains; claim: balance 17.25, pending 0, recent records 1; repeat: unchanged; other recipient, rounds and public announcement unchanged")
}

func TestGoodStudentRewardsAtomicityAndConcurrentRetry(t *testing.T) {
	s, _, ctx := newLotteryEligibilityFixture(t)
	_, err := s.db.ExecContext(ctx, "UPDATE users SET status='disabled' WHERE id=8; UPDATE users SET deleted_at=NOW() WHERE id=9")
	require.NoError(t, err)
	for _, ids := range [][]int64{{2, 999}, {2, 8}, {2, 9}} {
		_, err := s.AwardGoodStudents(ctx, 1, "reward-atomic-0001", ids, 5)
		require.Error(t, err)
		require.Equal(t, 10.0, rewardBalance(t, s, 2))
	}
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM lottery_reward_batches").Scan(&count))
	require.Zero(t, count)
	run := func(action func() error) {
		var group sync.WaitGroup
		failures := make(chan error, 8)
		for i := 0; i < 8; i++ {
			group.Add(1)
			go func() { defer group.Done(); failures <- action() }()
		}
		group.Wait()
		close(failures)
		for err := range failures {
			require.NoError(t, err)
		}
	}
	run(func() error {
		_, err := s.AwardGoodStudents(context.Background(), 1, "reward-parallel-01", []int64{3, 2}, 2.5)
		return err
	})
	require.Equal(t, 10.0, rewardBalance(t, s, 2))
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM lottery_reward_claims").Scan(&count))
	require.Equal(t, 2, count)
	for _, tc := range []struct {
		admin  int64
		ids    []int64
		amount float64
	}{{1, []int64{2, 3}, 3}, {1, []int64{2}, 2.5}, {2, []int64{2, 3}, 2.5}} {
		_, err := s.AwardGoodStudents(ctx, tc.admin, "reward-parallel-01", tc.ids, tc.amount)
		require.Error(t, err)
	}
	for _, id := range []int64{2, 3} {
		current, err := s.GetCurrent(ctx, id)
		require.NoError(t, err)
		claimID := current.PendingRewards[0].ID
		run(func() error { _, err := s.ClaimGoodStudentReward(context.Background(), id, claimID); return err })
		require.Equal(t, 12.5, rewardBalance(t, s, id))
	}
	for _, table := range []string{"lottery_winners", "lottery_balance_ledger"} {
		require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count))
		require.Equal(t, 2, count)
	}
	t.Log("8 concurrent sends: one batch, two pending rewards; 8 concurrent claims per recipient: one credit and ledger each; changed payload/admin rejected")
}

func TestGoodStudentRewardClaimRollsBackOnFailure(t *testing.T) {
	s, _, ctx := newLotteryEligibilityFixture(t)
	_, err := s.AwardGoodStudents(ctx, 1, "reward-rollback-01", []int64{2}, 5)
	require.NoError(t, err)
	current, err := s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	id := current.PendingRewards[0].ID
	_, err = s.db.ExecContext(ctx, "UPDATE users SET status='disabled' WHERE id=2")
	require.NoError(t, err)
	_, err = s.ClaimGoodStudentReward(ctx, 2, id)
	require.Error(t, err)
	require.Equal(t, 10.0, rewardBalance(t, s, 2))
	_, err = s.db.ExecContext(ctx, `UPDATE users SET status='active' WHERE id=2;CREATE FUNCTION reject_reward_ledger() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture ledger unavailable'; END $$;CREATE TRIGGER reject_reward_ledger BEFORE INSERT ON lottery_balance_ledger FOR EACH ROW EXECUTE FUNCTION reject_reward_ledger()`)
	require.NoError(t, err)
	_, err = s.ClaimGoodStudentReward(ctx, 2, id)
	require.ErrorContains(t, err, "fixture ledger unavailable")
	require.Equal(t, 10.0, rewardBalance(t, s, 2))
	current, err = s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Len(t, current.PendingRewards, 1)
	require.Empty(t, current.RecentWinners)
	_, err = s.db.ExecContext(ctx, "DROP TRIGGER reject_reward_ledger ON lottery_balance_ledger")
	require.NoError(t, err)
	_, err = s.ClaimGoodStudentReward(ctx, 2, id)
	require.NoError(t, err)
	require.Equal(t, 15.0, rewardBalance(t, s, 2))
}

func TestGoodStudentRewardsRejectInvalidInput(t *testing.T) {
	s := &LotteryService{}
	for _, amount := range []float64{0, -1, 0.001, 1000000.01, math.NaN(), math.Inf(1)} {
		_, err := s.AwardGoodStudents(context.Background(), 1, "reward-invalid-01", []int64{2}, amount)
		require.Error(t, err)
	}
	for _, ids := range [][]int64{nil, {}, {0}, {-1}, make([]int64, 101)} {
		_, err := s.AwardGoodStudents(context.Background(), 1, "reward-invalid-01", ids, 1)
		require.Error(t, err)
	}
	_, err := s.AwardGoodStudents(context.Background(), 1, "short", []int64{2}, 1)
	require.Error(t, err)
	for _, ids := range [][2]int64{{0, 1}, {1, 0}, {-1, 1}, {1, -1}} {
		_, err := s.ClaimGoodStudentReward(context.Background(), ids[0], ids[1])
		require.Error(t, err)
	}
}

func TestGoodStudentRewardMigrationPreservesHistoricalAwards(t *testing.T) {
	s, _, ctx := newLotteryEligibilityFixture(t)
	round := joinLotteryEligibilityFixture(t, s, ctx, 2)
	_, err := s.DrawRound(ctx, round.ID)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `INSERT INTO lottery_reward_batches(request_id,created_by,user_ids,prize_amount) VALUES('reward-legacy-0001',1,'[2]',2);UPDATE users SET balance=balance+2 WHERE id=2;INSERT INTO lottery_winners(user_id,email_snapshot,prize_amount,balance_before,balance_after,reward_type,reward_batch_id) VALUES(2,'legacy@example.test',2,15,17,'good_student','reward-legacy-0001')`)
	require.NoError(t, err)
	content, err := migrations.FS.ReadFile("273_good_student_reward_claims.sql")
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		_, err = s.db.ExecContext(ctx, string(content))
		require.NoError(t, err)
	}
	require.Equal(t, 17.0, rewardBalance(t, s, 2))
	current, err := s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Empty(t, current.PendingRewards)
	require.Len(t, current.MyRecentWinners, 2)
	replay, err := s.AwardGoodStudents(ctx, 1, "reward-legacy-0001", []int64{2}, 2)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	current, err = s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Empty(t, current.PendingRewards, "legacy paid batch never becomes claimable")
	_, err = s.AwardGoodStudents(ctx, 1, "reward-migration-01", []int64{2}, 2)
	require.NoError(t, err)
	current, err = s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	_, err = s.ClaimGoodStudentReward(ctx, 2, current.PendingRewards[0].ID)
	require.NoError(t, err)
	require.Equal(t, 19.0, rewardBalance(t, s, 2))
	current, err = s.GetCurrent(ctx, 2)
	require.NoError(t, err)
	require.Len(t, current.RecentWinners, 3)
	require.Len(t, current.MyRecentWinners, 2)
}
