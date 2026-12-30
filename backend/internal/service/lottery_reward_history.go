package service

import (
	"context"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type GoodStudentRewardRecord struct {
	RequestID    string     `json:"request_id"`
	UserID       int64      `json:"user_id"`
	Email        string     `json:"email"`
	Username     string     `json:"username"`
	Amount       float64    `json:"amount"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
	ClaimedAt    *time.Time `json:"claimed_at"`
	CreditedAt   *time.Time `json:"credited_at"`
	CreatedBy    int64      `json:"created_by"`
	CreatorEmail string     `json:"creator_email"`
}

type GoodStudentRewardRecordPage struct {
	Items    []GoodStudentRewardRecord `json:"items"`
	Total    int64                     `json:"total"`
	Page     int                       `json:"page"`
	PageSize int                       `json:"page_size"`
	Pages    int                       `json:"pages"`
}

// ListGoodStudentRewardRecords is an administrator-only, read-only view. Legacy
// direct credits remain distinguishable from claims and never become claimable.
func (s *LotteryService) ListGoodStudentRewardRecords(ctx context.Context, status, search string, page, pageSize int) (GoodStudentRewardRecordPage, error) {
	if (status != "" && status != "pending" && status != "claimed" && status != "credited") || len(search) > 200 {
		return GoodStudentRewardRecordPage{}, infraerrors.BadRequest("REWARD_HISTORY_FILTER_INVALID", "provide a valid reward status and a search of at most 200 bytes")
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	search = strings.TrimSpace(search)
	const source = `WITH rewards AS (
		SELECT c.request_id,c.user_id,b.prize_amount AS amount,c.created_at,c.claimed_at,
			c.claimed_at AS credited_at,b.created_by,
			CASE WHEN c.claimed_at IS NULL THEN 'pending' ELSE 'claimed' END AS status
		FROM lottery_reward_claims c JOIN lottery_reward_batches b ON b.request_id=c.request_id
		UNION ALL
		SELECT w.reward_batch_id,w.user_id,w.prize_amount,b.created_at,NULL::timestamptz,
			w.awarded_at,b.created_by,'credited'
		FROM lottery_winners w JOIN lottery_reward_batches b ON b.request_id=w.reward_batch_id
		WHERE w.reward_type='good_student' AND NOT EXISTS (
			SELECT 1 FROM lottery_reward_claims c WHERE c.request_id=w.reward_batch_id AND c.user_id=w.user_id
		)
	)`
	const filter = ` FROM rewards r JOIN users u ON u.id=r.user_id JOIN users creator ON creator.id=r.created_by
		WHERE ($1='' OR r.status=$1)
		AND ($2='' OR u.id::text=$2 OR strpos(lower(u.email),lower($2))>0 OR strpos(lower(COALESCE(u.username,'')),lower($2))>0)`
	out := GoodStudentRewardRecordPage{Items: make([]GoodStudentRewardRecord, 0), Page: page, PageSize: pageSize}
	if err := s.db.QueryRowContext(ctx, source+` SELECT COUNT(*)`+filter, status, search).Scan(&out.Total); err != nil {
		return out, err
	}
	out.Pages = int((out.Total + int64(pageSize) - 1) / int64(pageSize))
	rows, err := s.db.QueryContext(ctx, source+` SELECT r.request_id,r.user_id,u.email,COALESCE(u.username,''),r.amount,r.status,r.created_at,r.claimed_at,r.credited_at,r.created_by,creator.email`+filter+` ORDER BY r.created_at DESC,r.request_id DESC,r.user_id DESC LIMIT $3 OFFSET $4`, status, search, pageSize, (page-1)*pageSize)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item GoodStudentRewardRecord
		if err := rows.Scan(&item.RequestID, &item.UserID, &item.Email, &item.Username, &item.Amount, &item.Status, &item.CreatedAt, &item.ClaimedAt, &item.CreditedAt, &item.CreatedBy, &item.CreatorEmail); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}
