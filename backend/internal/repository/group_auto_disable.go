package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/accountgroup"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.GroupAutoDisableRepository = (*groupRepository)(nil)

func autoDisablePool(ctx context.Context, client *dbent.Client, id int64) ([]service.Account, string, error) {
	bindings, err := client.AccountGroup.Query().Where(accountgroup.GroupIDEQ(id), accountgroup.HasAccountWith(account.DeletedAtIsNil())).WithAccount().All(ctx)
	if err != nil {
		return nil, "", err
	}
	accounts := make([]service.Account, 0, len(bindings))
	var versions []string
	for _, binding := range bindings {
		if a := accountEntityToService(binding.Edges.Account); a != nil {
			accounts = append(accounts, *a)
			versions = append(versions, fmt.Sprintf("%d:%s", a.ID, a.UpdatedAt.UTC().Format(time.RFC3339Nano)))
		}
	}
	sort.Strings(versions)
	return accounts, fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(versions, ",")))), nil
}

// Claim only four groups and commit the lease BEFORE any upstream network I/O.
func (r *groupRepository) ClaimAutoDisableChecks(ctx context.Context, groupID int64) ([]service.GroupAutoDisableCheck, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	rows, err := client.QueryContext(ctx, `SELECT id FROM groups WHERE auto_disable_enabled AND status='active' AND deleted_at IS NULL
		AND platform<>'composite' AND ($1::bigint=0 OR id=$1)
		AND (auto_disable_next_check_at IS NULL OR auto_disable_next_check_at<=NOW())
		ORDER BY id LIMIT 4 FOR NO KEY UPDATE SKIP LOCKED`, groupID)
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
	checks := make([]service.GroupAutoDisableCheck, 0, len(ids))
	for _, id := range ids {
		g, err := client.Group.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		accounts, version, err := autoDisablePool(ctx, client, id)
		if err != nil {
			return nil, err
		}
		lease, err := client.QueryContext(ctx, `UPDATE groups SET auto_disable_next_check_at=NOW()+INTERVAL '5 minutes' WHERE id=$1 RETURNING auto_disable_next_check_at`, id)
		if err != nil {
			return nil, err
		}
		var until time.Time
		if !lease.Next() {
			_ = lease.Close()
			return nil, fmt.Errorf("group availability lease was not returned")
		}
		err = lease.Scan(&until)
		_ = lease.Close()
		if err != nil {
			return nil, err
		}
		checks = append(checks, service.GroupAutoDisableCheck{Group: groupEntityToService(g), Accounts: accounts, LeaseUntil: until, PoolVersion: version})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return checks, nil
}

// nil observation is an inconclusive local/probe error, NEVER a failed account
// round. CAS lease + group/pool versions discard a stale in-flight result.
func (r *groupRepository) RecordAutoDisableCheck(ctx context.Context, check service.GroupAutoDisableCheck, usable *bool) ([]int64, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	id := check.Group.ID
	rows, err := client.QueryContext(ctx, `SELECT id FROM groups WHERE id=$1 AND auto_disable_enabled AND status='active' AND deleted_at IS NULL
		AND auto_disable_next_check_at=$2 FOR NO KEY UPDATE`, id, check.LeaseUntil)
	if err != nil {
		return nil, err
	}
	live := rows.Next()
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	if !live {
		return nil, nil
	}
	g, err := client.Group.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	_, version, err := autoDisablePool(ctx, client, id)
	if err != nil {
		return nil, err
	}
	if version != check.PoolVersion || !g.UpdatedAt.Equal(check.Group.UpdatedAt) {
		_, err = client.ExecContext(ctx, `UPDATE groups SET auto_disable_failure_count=0,auto_disable_next_check_at=NOW()+INTERVAL '10 seconds' WHERE id=$1`, id)
		if err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	if usable == nil || *usable {
		failures := g.AutoDisableFailureCount
		if usable != nil {
			failures = 0
		}
		_, err = client.ExecContext(ctx, `UPDATE groups SET auto_disable_failure_count=$2,auto_disable_next_check_at=NOW()+INTERVAL '2 hours' WHERE id=$1`, id, failures)
		if err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	failures := g.AutoDisableFailureCount + 1
	if failures < service.GroupAutoDisableFailureThreshold {
		_, err = client.ExecContext(ctx, `UPDATE groups SET auto_disable_failure_count=$2,auto_disable_next_check_at=NOW()+INTERVAL '10 seconds' WHERE id=$1`, id, failures)
		if err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	_, err = client.ExecContext(ctx, `UPDATE groups SET status='inactive',updated_at=NOW(),auto_disable_failure_count=$2,auto_disable_next_check_at=NULL WHERE id=$1`, id, failures)
	if err != nil {
		return nil, err
	}
	if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventGroupChanged, nil, &id, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return []int64{id}, nil
}
