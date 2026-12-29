package service

import (
	"context"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type GoodStudentRewardUser struct {
	ID             int64     `json:"id"`
	Email          string    `json:"email"`
	Username       string    `json:"username"`
	RechargeAmount float64   `json:"recharge_amount"`
	RechargeCount  int64     `json:"recharge_count"`
	LastRechargeAt time.Time `json:"last_recharge_at"`
}

type GoodStudentRewardUserPage struct {
	Items    []GoodStudentRewardUser `json:"items"`
	Total    int64                   `json:"total"`
	Page     int                     `json:"page"`
	PageSize int                     `json:"page_size"`
	Pages    int                     `json:"pages"`
}

// Use the existing lottery recharge definition: positive, completed balance
// redemptions and administrator recharges, counted once by their credited time.
// Gifts, subscription purchases and unused codes cannot inflate the ranking.
func (s *LotteryService) ListGoodStudentRewardUsers(ctx context.Context, start, end time.Time, search string, page, pageSize int) (GoodStudentRewardUserPage, error) {
	if start.IsZero() || end.IsZero() || !start.Before(end) || end.Sub(start) > 3660*24*time.Hour || len(search) > 200 {
		return GoodStudentRewardUserPage{}, infraerrors.BadRequest("REWARD_RANGE_INVALID", "provide a valid recharge time range of at most ten years")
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
	const source = ` FROM redeem_codes rc JOIN users u ON u.id=rc.used_by
		WHERE rc.type IN ('balance','admin_balance') AND rc.value>0
		AND rc.used_at >= $1 AND rc.used_at < $2
		AND u.deleted_at IS NULL AND u.status='active'
		AND ($3='' OR u.id::text=$3 OR strpos(lower(u.email),lower($3))>0 OR strpos(lower(COALESCE(u.username,'')),lower($3))>0)`
	out := GoodStudentRewardUserPage{Items: make([]GoodStudentRewardUser, 0), Page: page, PageSize: pageSize}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT u.id)`+source, start, end, search).Scan(&out.Total); err != nil {
		return out, err
	}
	out.Pages = int((out.Total + int64(pageSize) - 1) / int64(pageSize))
	rows, err := s.db.QueryContext(ctx, `SELECT u.id,u.email,COALESCE(u.username,''),SUM(rc.value),COUNT(*),MAX(rc.used_at)`+source+` GROUP BY u.id,u.email,u.username ORDER BY SUM(rc.value) DESC,u.id ASC LIMIT $4 OFFSET $5`, start, end, search, pageSize, (page-1)*pageSize)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item GoodStudentRewardUser
		if err := rows.Scan(&item.ID, &item.Email, &item.Username, &item.RechargeAmount, &item.RechargeCount, &item.LastRechargeAt); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}
