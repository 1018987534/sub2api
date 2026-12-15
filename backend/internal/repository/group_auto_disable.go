package repository

import (
	"context"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/accountgroup"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.GroupAutoDisableRepository = (*groupRepository)(nil)

func (r *groupRepository) AutoDisableEmptyGroups(ctx context.Context, groupID int64) ([]int64, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return nil, err
	}
	client := r.client
	if tx != nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	// Same group lock order as auto pricing and admin edits. Read accounts only
	// after the lock; never acquire account locks while holding group locks.
	rows, err := client.QueryContext(ctx, `SELECT id FROM groups
		WHERE auto_disable_enabled AND status='active' AND deleted_at IS NULL
		AND platform <> 'composite' AND ($1::bigint=0 OR id=$1)
		AND (auto_disable_next_check_at IS NULL OR auto_disable_next_check_at<=NOW())
		ORDER BY id FOR NO KEY UPDATE`, groupID)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	changed := make([]int64, 0)
	for _, id := range ids {
		entity, err := client.Group.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		bindings, err := client.AccountGroup.Query().Where(accountgroup.GroupIDEQ(id), accountgroup.HasAccountWith(account.DeletedAtIsNil())).WithAccount().All(ctx)
		if err != nil {
			return nil, err
		}
		accounts := make([]service.Account, 0, len(bindings))
		for _, binding := range bindings {
			if a := accountEntityToService(binding.Edges.Account); a != nil {
				accounts = append(accounts, *a)
			}
		}
		if service.GroupHasUsableAccount(groupEntityToService(entity), accounts) {
			if _, err := client.ExecContext(ctx, `UPDATE groups SET auto_disable_failure_count=0,
				auto_disable_next_check_at=NOW()+INTERVAL '2 hours' WHERE id=$1`, id); err != nil {
				return nil, err
			}
			continue
		}
		failures := entity.AutoDisableFailureCount + 1
		if failures < service.GroupAutoDisableFailureThreshold {
			if _, err := client.ExecContext(ctx, `UPDATE groups SET auto_disable_failure_count=$2,
				auto_disable_next_check_at=NOW()+INTERVAL '10 seconds' WHERE id=$1`, id, failures); err != nil {
				return nil, err
			}
			continue
		}
		if _, err := client.ExecContext(ctx, `UPDATE groups SET status='inactive',updated_at=NOW(),
			auto_disable_failure_count=$2,auto_disable_next_check_at=NULL
			WHERE id=$1 AND auto_disable_enabled AND status='active' AND deleted_at IS NULL`, id, failures); err != nil {
			return nil, err
		}
		// Auth invalidation is transactionally queued by the existing status
		// trigger. Queue scheduler changes in the same commit, never on error.
		if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventGroupChanged, nil, &id, nil); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	return changed, nil
}
