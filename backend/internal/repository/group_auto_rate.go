package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

var _ service.GroupAutoRateRepository = (*groupRepository)(nil)

// SyncAutoRates uses the same stored account costs as the profit admission gate,
// including the payment surcharge exactly once. Only active accounts with
// scheduling enabled contribute to the group's configured cost.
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
	locked, err := client.QueryContext(ctx, `SELECT id FROM groups g
		WHERE ((auto_rate_enabled AND deleted_at IS NULL AND platform <> 'composite')
			OR EXISTS(SELECT 1 FROM group_auto_rate_changes c WHERE c.group_id=g.id AND c.applied_at IS NULL))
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
	// Read pricing only after obtaining group locks so admin saves and other
	// reconcilers cannot be overwritten by a stale calculation.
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
				AND a.status = 'active' AND a.schedulable
			WHERE g.auto_rate_enabled AND g.deleted_at IS NULL
				AND g.platform <> 'composite'
				AND g.id = ANY($1)
			GROUP BY g.id
		), targets AS (
			SELECT *, CEIL(max_account_rate / NULLIF(1 - margin - buffer, 0) * 100) / 100 AS target_rate
			FROM costs
			WHERE valid_costs AND margin >= 0 AND buffer >= 0 AND margin + buffer < 1
		)
		SELECT id, previous_rate, target_rate, max_account_rate,
			(target_rate < previous_rate OR previous_rate < max_account_rate)
		FROM targets
		WHERE target_rate BETWEEN 0 AND 999999.9999 AND previous_rate IS DISTINCT FROM target_rate
		ORDER BY id`, pq.Array(groupIDs))
	if err != nil {
		return nil, fmt.Errorf("sync group auto rates: %w", err)
	}
	type candidate struct {
		service.GroupAutoRateChange
		immediate bool
	}
	var candidates []candidate
	validIDs := make([]int64, 0)
	for rows.Next() {
		var change candidate
		if err := rows.Scan(&change.GroupID, &change.PreviousRate, &change.RateMultiplier, &change.MaxAccountRate, &change.immediate); err != nil {
			_ = rows.Close()
			return nil, err
		}
		candidates = append(candidates, change)
		validIDs = append(validIDs, change.GroupID)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	// Reverted prices, empty/invalid pools, disables and soft deletes cancel plans.
	// Applied rows remain as public notification metadata, not another price.
	if _, err := client.ExecContext(ctx, `DELETE FROM group_auto_rate_changes
		WHERE applied_at IS NULL AND group_id = ANY($1::bigint[])
		AND NOT (group_id = ANY($2::bigint[]))`, pq.Array(groupIDs), pq.Array(validIDs)); err != nil {
		return nil, err
	}
	changes := make([]service.GroupAutoRateChange, 0)
	for _, candidate := range candidates {
		change := candidate.GroupAutoRateChange
		if !candidate.immediate {
			// Never restart an unchanged countdown on periodic checks or restarts.
			// A non-loss-making increase gets its own full 30-minute notice period.
			if _, err := client.ExecContext(ctx, `INSERT INTO group_auto_rate_changes AS c
				(group_id,previous_multiplier,multiplier,effective_at)
				VALUES($1,$2,$3,NOW()+INTERVAL '30 minutes')
				ON CONFLICT(group_id) DO UPDATE SET
				previous_multiplier=EXCLUDED.previous_multiplier,multiplier=EXCLUDED.multiplier,
				effective_at=EXCLUDED.effective_at,applied_at=NULL,immediate=FALSE
				WHERE c.previous_multiplier IS DISTINCT FROM EXCLUDED.previous_multiplier
				OR c.multiplier IS DISTINCT FROM EXCLUDED.multiplier OR c.applied_at IS NOT NULL`,
				change.GroupID, change.PreviousRate, change.RateMultiplier); err != nil {
				return nil, err
			}
			due, err := client.QueryContext(ctx, `SELECT effective_at <= NOW() FROM group_auto_rate_changes WHERE group_id=$1`, change.GroupID)
			if err != nil {
				return nil, err
			}
			var ready bool
			if !due.Next() {
				err = due.Err()
				_ = due.Close()
				if err != nil {
					return nil, err
				}
				return nil, sql.ErrNoRows
			}
			err = due.Scan(&ready)
			_ = due.Close()
			if err != nil {
				return nil, err
			}
			if !ready {
				continue
			}
		}
		if _, err := client.ExecContext(ctx, `UPDATE groups SET rate_multiplier=$2,updated_at=NOW() WHERE id=$1`, change.GroupID, change.RateMultiplier); err != nil {
			return nil, err
		}
		if candidate.immediate {
			if _, err := client.ExecContext(ctx, `INSERT INTO group_auto_rate_changes AS c
				(group_id,previous_multiplier,multiplier,effective_at,applied_at,immediate)
				VALUES($1,$2,$3,NOW(),NOW(),TRUE) ON CONFLICT(group_id) DO UPDATE SET
				previous_multiplier=EXCLUDED.previous_multiplier,multiplier=EXCLUDED.multiplier,
				effective_at=EXCLUDED.effective_at,applied_at=EXCLUDED.applied_at,immediate=TRUE`,
				change.GroupID, change.PreviousRate, change.RateMultiplier); err != nil {
				return nil, err
			}
		} else if _, err := client.ExecContext(ctx, `UPDATE group_auto_rate_changes SET applied_at=NOW() WHERE group_id=$1`, change.GroupID); err != nil {
			return nil, err
		}
		if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventGroupChanged, nil, &change.GroupID, nil); err != nil {
			return nil, err
		}
		changes = append(changes, change)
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
