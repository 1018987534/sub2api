package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const GoodStudentRewardType = "good_student"
const GoodStudentRewardTitle = "好同学奖励"

var rewardRequestIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,64}$`)

type GoodStudentRewardResult struct {
	RequestID    string  `json:"request_id"`
	AwardedCount int     `json:"awarded_count"`
	TotalAmount  float64 `json:"total_amount"`
	Replayed     bool    `json:"replayed"`
}

// AwardGoodStudents sends claimable rewards atomically without crediting balances.
// A stable request ID makes retries safe even when the HTTP response was lost.
func (s *LotteryService) AwardGoodStudents(ctx context.Context, adminID int64, requestID string, userIDs []int64, amount float64) (GoodStudentRewardResult, error) {
	invalid := infraerrors.BadRequest("REWARD_INVALID", "select 1 to 100 active users, a positive amount up to 1000000 with at most two decimals, and a valid request ID")
	if adminID <= 0 || !rewardRequestIDPattern.MatchString(requestID) || len(userIDs) == 0 || len(userIDs) > 100 || math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0.01 || amount > 1000000 || math.Abs(amount*100-math.Round(amount*100)) > 1e-7 {
		return GoodStudentRewardResult{}, invalid
	}
	ids := slices.Clone(userIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if ids[0] <= 0 {
		return GoodStudentRewardResult{}, invalid
	}
	amount = math.Round(amount*100) / 100
	encoded, err := json.Marshal(ids)
	if err != nil {
		return GoodStudentRewardResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GoodStudentRewardResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted, err := tx.ExecContext(ctx, `INSERT INTO lottery_reward_batches (request_id,created_by,user_ids,prize_amount) VALUES ($1,$2,$3::jsonb,$4) ON CONFLICT (request_id) DO NOTHING`, requestID, adminID, string(encoded), amount)
	if err != nil {
		return GoodStudentRewardResult{}, err
	}
	count, err := inserted.RowsAffected()
	if err != nil {
		return GoodStudentRewardResult{}, err
	}
	result := GoodStudentRewardResult{RequestID: requestID, AwardedCount: len(ids), TotalAmount: math.Round(amount*float64(len(ids))*100) / 100, Replayed: count == 0}
	if count == 0 {
		var owner int64
		var savedAmount float64
		var savedIDs []byte
		if err := tx.QueryRowContext(ctx, `SELECT created_by,user_ids,prize_amount FROM lottery_reward_batches WHERE request_id=$1 FOR UPDATE`, requestID).Scan(&owner, &savedIDs, &savedAmount); err != nil {
			return GoodStudentRewardResult{}, err
		}
		var originalIDs []int64
		if err := json.Unmarshal(savedIDs, &originalIDs); err != nil {
			return GoodStudentRewardResult{}, err
		}
		if owner != adminID || savedAmount != amount || !slices.Equal(originalIDs, ids) {
			return GoodStudentRewardResult{}, infraerrors.Conflict("REWARD_REQUEST_CONFLICT", "request ID was already used for a different reward")
		}
	} else {
		for _, userID := range ids {
			var selectedID int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 AND deleted_at IS NULL AND status='active' FOR UPDATE`, userID).Scan(&selectedID)
			if errors.Is(err, sql.ErrNoRows) {
				return GoodStudentRewardResult{}, infraerrors.BadRequest("REWARD_USER_UNAVAILABLE", "a selected user is missing or inactive; no rewards were sent")
			}
			if err != nil {
				return GoodStudentRewardResult{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO lottery_reward_claims (request_id,user_id,created_at) VALUES ($1,$2,$3)`, requestID, userID, s.now()); err != nil {
				return GoodStudentRewardResult{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return GoodStudentRewardResult{}, err
	}
	return result, nil
}

type PendingGoodStudentReward struct {
	ID        int64     `json:"id"`
	Amount    float64   `json:"amount"`
	CreatedAt time.Time `json:"created_at"`
}

type GoodStudentRewardClaimResult struct {
	ID       int64   `json:"id"`
	Amount   float64 `json:"amount"`
	Replayed bool    `json:"replayed"`
}

func (s *LotteryService) listPendingGoodStudentRewards(ctx context.Context, userID int64) ([]PendingGoodStudentReward, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,b.prize_amount,c.created_at FROM lottery_reward_claims c JOIN lottery_reward_batches b ON b.request_id=c.request_id WHERE c.user_id=$1 AND c.claimed_at IS NULL ORDER BY c.id LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]PendingGoodStudentReward, 0)
	for rows.Next() {
		var item PendingGoodStudentReward
		if err := rows.Scan(&item.ID, &item.Amount, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ClaimGoodStudentReward locks the recipient's claim, then commits balance,
// history and ledger together. Concurrent clicks or a lost response credit once.
func (s *LotteryService) ClaimGoodStudentReward(ctx context.Context, userID, claimID int64) (GoodStudentRewardClaimResult, error) {
	missing := infraerrors.NotFound("REWARD_NOT_FOUND", "reward not found")
	if userID <= 0 || claimID <= 0 {
		return GoodStudentRewardClaimResult{}, missing
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GoodStudentRewardClaimResult{}, err
	}
	defer tx.Rollback()
	var requestID string
	var amount float64
	var claimedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT c.request_id,b.prize_amount,c.claimed_at FROM lottery_reward_claims c JOIN lottery_reward_batches b ON b.request_id=c.request_id WHERE c.id=$1 AND c.user_id=$2 FOR UPDATE OF c`, claimID, userID).Scan(&requestID, &amount, &claimedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return GoodStudentRewardClaimResult{}, missing
	}
	if err != nil {
		return GoodStudentRewardClaimResult{}, err
	}
	result := GoodStudentRewardClaimResult{ID: claimID, Amount: amount, Replayed: claimedAt.Valid}
	if !claimedAt.Valid {
		var email string
		var before, after float64
		err = tx.QueryRowContext(ctx, `UPDATE users SET balance=balance+$1,updated_at=NOW() WHERE id=$2 AND deleted_at IS NULL AND status='active' RETURNING email,balance-$1,balance`, amount, userID).Scan(&email, &before, &after)
		if errors.Is(err, sql.ErrNoRows) {
			return GoodStudentRewardClaimResult{}, infraerrors.Forbidden("REWARD_USER_UNAVAILABLE", "reward recipient is inactive")
		}
		if err != nil {
			return GoodStudentRewardClaimResult{}, err
		}
		now := s.now()
		var winnerID int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO lottery_winners (user_id,email_snapshot,prize_amount,balance_before,balance_after,awarded_at,reward_type,reward_batch_id) VALUES ($1,$2,$3,$4,$5,$6,'good_student',$7) RETURNING id`, userID, email, amount, before, after, now, requestID).Scan(&winnerID); err != nil {
			return GoodStudentRewardClaimResult{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO lottery_balance_ledger (winner_id,user_id,amount,balance_before,balance_after,created_at) VALUES ($1,$2,$3,$4,$5,$6)`, winnerID, userID, amount, before, after, now); err != nil {
			return GoodStudentRewardClaimResult{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE lottery_reward_claims SET claimed_at=$1,winner_id=$2 WHERE id=$3`, now, winnerID, claimID); err != nil {
			return GoodStudentRewardClaimResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return GoodStudentRewardClaimResult{}, err
	}
	s.invalidateWinnerBalances([]int64{userID})
	return result, nil
}
