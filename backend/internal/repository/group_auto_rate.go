package repository

import (
	"context"
	"errors"
	"fmt"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

var _ service.GroupAutoRateRepository = (*groupRepository)(nil)

// SyncAutoRates uses the same stored account costs as the profit admission gate,
// including the payment surcharge exactly once. Paused accounts remain included
// so temporary health/scheduling changes cannot lower the selling price.
func (r *groupRepository) SyncAutoRates(ctx context.Context, groupID int64) ([]service.GroupAutoRateChange, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return nil, err
	}
	client := r.client
	if tx != nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	// Multiple instances and manual saves take group locks in the same order.
	// Account/membership reads below are MVCC reads, so we never lock an account
	// while holding a group lock (membership writers may already hold accounts).
	locked, err := client.QueryContext(ctx, `SELECT id FROM groups
		WHERE auto_rate_enabled AND deleted_at IS NULL AND platform <> 'composite'
			AND ($1::bigint = 0 OR id = $1)
		ORDER BY id FOR NO KEY UPDATE`, groupID)
	if err != nil {
		return nil, err
	}
	var groupIDs []int64
	for locked.Next() {
		var id int64
		if err := locked.Scan(&id); err != nil {
			_ = locked.Close()
			return nil, err
		}
		groupIDs = append(groupIDs, id)
	}
	err = locked.Err()
	_ = locked.Close()
	if err != nil {
		return nil, err
	}
	if len(groupIDs) == 0 {
		return nil, nil
	}

	// Compare all pricing inputs again on UPDATE. A stale background calculation
	// must not overwrite an administrator disabling auto mode or changing margin.
	// Empty groups and groups with invalid costs retain their previous price.
	rows, err := client.QueryContext(ctx, `
		WITH costs AS (
			SELECT g.id, g.rate_multiplier AS previous_rate,
				g.profit_min_margin AS margin, g.profit_safety_buffer AS buffer,
				MAX(ROUND(COALESCE(a.rate_multiplier, 1) * `+upstreamPaymentFeeSortFactor("a.extra")+`, 12)) AS max_account_rate,
				BOOL_AND(a.rate_multiplier IS NULL OR (a.rate_multiplier >= 0 AND a.rate_multiplier < 'Infinity'::numeric)) AS valid_costs
			FROM groups g
			JOIN account_groups ag ON ag.group_id = g.id
			JOIN accounts a ON a.id = ag.account_id AND a.deleted_at IS NULL
			WHERE g.auto_rate_enabled AND g.deleted_at IS NULL
				AND g.platform <> 'composite'
				AND g.id = ANY($1)
			GROUP BY g.id
		), targets AS (
			SELECT *, CEIL(max_account_rate / NULLIF(1 - margin - buffer, 0) * 10000) / 10000 AS target_rate
			FROM costs
			WHERE valid_costs AND margin >= 0 AND buffer >= 0 AND margin + buffer < 1
		)
		UPDATE groups g SET rate_multiplier = t.target_rate, updated_at = NOW()
		FROM targets t
		WHERE g.id = t.id AND g.auto_rate_enabled AND g.deleted_at IS NULL
			AND g.platform <> 'composite'
			AND g.profit_min_margin = t.margin AND g.profit_safety_buffer = t.buffer
			AND g.rate_multiplier = t.previous_rate
			AND t.target_rate BETWEEN 0 AND 999999.9999
			AND g.rate_multiplier IS DISTINCT FROM t.target_rate
		RETURNING g.id, t.previous_rate, g.rate_multiplier, t.max_account_rate`, pq.Array(groupIDs))
	if err != nil {
		return nil, fmt.Errorf("sync group auto rates: %w", err)
	}
	changes := make([]service.GroupAutoRateChange, 0)
	for rows.Next() {
		var change service.GroupAutoRateChange
		if err := rows.Scan(&change.GroupID, &change.PreviousRate, &change.RateMultiplier, &change.MaxAccountRate); err != nil {
			_ = rows.Close()
			return nil, err
		}
		changes = append(changes, change)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	for _, change := range changes {
		if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventGroupChanged, nil, &change.GroupID, nil); err != nil {
			return nil, err
		}
	}
	// The existing groups.rate_multiplier trigger queues auth-cache invalidation
	// in this same transaction. The scheduler outbox is transactional as well.
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	return changes, nil
}
