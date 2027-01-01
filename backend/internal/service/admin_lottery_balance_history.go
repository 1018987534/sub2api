package service

import (
	"context"
	"fmt"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
)

// Read the ledger written atomically with the award. This includes historical
// prizes without crediting balances again or counting rewards as recharge.
func (s *adminServiceImpl) listLotteryBalanceHistory(ctx context.Context, userID int64, offset, limit int, source ...string) ([]RedeemCode, int64, error) {
	if s == nil {
		return nil, 0, nil
	}
	return listLotteryBalanceHistory(ctx, s.entClient, userID, offset, limit, source...)
}

func listLotteryBalanceHistory(ctx context.Context, client *dbent.Client, userID int64, offset, limit int, source ...string) ([]RedeemCode, int64, error) {
	if client == nil || userID <= 0 || limit <= 0 {
		return nil, 0, nil
	}
	filter := ""
	if len(source) > 0 {
		switch source[0] {
		case RedeemTypeWelfareReward:
			filter = " AND welfare_claim_id IS NOT NULL"
		case RedeemTypeLotteryReward:
			filter = " AND welfare_claim_id IS NULL"
		}
	}
	countRows, err := client.QueryContext(ctx, `SELECT COUNT(*) FROM lottery_balance_ledger WHERE user_id = $1`+filter, userID)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	if countRows.Next() {
		err = countRows.Scan(&total)
	}
	rowsErr := countRows.Err()
	_ = countRows.Close()
	if err != nil {
		return nil, 0, err
	}
	if rowsErr != nil {
		return nil, 0, rowsErr
	}
	if total == 0 {
		return []RedeemCode{}, 0, nil
	}

	rows, err := client.QueryContext(ctx, `
SELECT l.id, COALESCE(r.round_no,0), COALESCE(l.welfare_claim_id,0), l.amount::double precision,
       l.balance_before::double precision, l.balance_after::double precision, l.created_at
FROM lottery_balance_ledger l
LEFT JOIN lottery_rounds r ON r.id = l.round_id
WHERE l.user_id = $1`+filter+`
ORDER BY l.created_at DESC, l.id DESC
OFFSET $2 LIMIT $3`, userID, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	codes := make([]RedeemCode, 0)
	for rows.Next() {
		var id, roundNo, welfareClaimID int64
		var amount, before, after float64
		var awardedAt time.Time
		if err := rows.Scan(&id, &roundNo, &welfareClaimID, &amount, &before, &after, &awardedAt); err != nil {
			return nil, 0, err
		}
		codes = append(codes, RedeemCode{
			ID: -id, Code: fmt.Sprintf("LOT-%d", id), Type: RedeemTypeLotteryReward,
			Value: amount, Status: StatusUsed, UsedBy: &userID, UsedAt: &awardedAt, CreatedAt: awardedAt,
			LotteryRoundNo: roundNo, BalanceBefore: &before, BalanceAfter: &after,
		})
		if welfareClaimID > 0 {
			codes[len(codes)-1].Type = RedeemTypeWelfareReward
			codes[len(codes)-1].Code = fmt.Sprintf("WF-CLAIM-%d", id)
		} else if roundNo == 0 {
			codes[len(codes)-1].Notes = GoodStudentRewardTitle
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return codes, total, nil
}
