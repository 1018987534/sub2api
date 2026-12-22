package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.AccountModelSyncRepository = (*accountRepository)(nil)

// Never write the managed directory back into the operator’s model_mapping.
func (r *accountRepository) preserveAutomaticModelMapping(_ context.Context, _ *dbent.Client, account *service.Account) error {
	service.NormalizeAutomaticModelState(account)
	return nil
}

// Toggle and cleanup share one row update and scheduler-outbox transaction.
// Credentials are transformed in PostgreSQL, never replaced by a stale editor.
func (r *accountRepository) SetAutomaticModelSyncEnabled(ctx context.Context, id int64, enabled bool) error {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	result, err := client.ExecContext(ctx, `WITH current AS (
 SELECT id, credentials, extra, COALESCE((
  SELECT jsonb_object_agg(key,value) FROM jsonb_each(
   CASE WHEN jsonb_typeof(credentials->'model_mapping')='object'
   THEN credentials->'model_mapping' ELSE '{}'::jsonb END)
  WHERE jsonb_typeof(value)='string' AND key<>value#>>'{}'
 ),'{}'::jsonb) AS aliases
 FROM accounts WHERE id=$1 AND deleted_at IS NULL FOR UPDATE
) UPDATE accounts a SET
 credentials=CASE WHEN $2 THEN (COALESCE(c.credentials,'{}'::jsonb)-'model_mapping')
  || CASE WHEN c.aliases='{}'::jsonb THEN '{}'::jsonb
     ELSE jsonb_build_object('model_mapping',c.aliases) END ELSE c.credentials END,
 extra=jsonb_set(CASE WHEN $2 THEN COALESCE(c.extra,'{}'::jsonb)-'upstream_model_sync'-'allowed_models'
  ELSE COALESCE(c.extra,'{}'::jsonb) END,'{upstream_model_sync_enabled}',to_jsonb($2::boolean),true),
 updated_at=NOW() FROM current c WHERE a.id=c.id`, id, enabled)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return service.ErrAccountNotFound
	}
	if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

const dueModelSyncSQL = `SELECT id FROM accounts
WHERE deleted_at IS NULL AND type='apikey'
 AND platform IN ('openai','anthropic','gemini','grok','kimi','zhipu','deepseek','minimax')
 AND CASE WHEN extra ? 'upstream_model_sync_enabled'
   THEN extra->'upstream_model_sync_enabled'='true'::jsonb
   ELSE jsonb_typeof(extra->'manual_supplier_id')='string' AND btrim(extra->>'manual_supplier_id')<>'' END
 AND COALESCE(extra->'upstream_model_sync'->>'next_sync_at','') <= $1
ORDER BY COALESCE(extra->'upstream_model_sync'->>'next_sync_at',''),id LIMIT $2`

func (r *accountRepository) ListDueModelSyncAccounts(ctx context.Context, now time.Time, limit int) ([]int64, error) {
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	rows, err := clientFromContext(ctx, r.client).QueryContext(ctx, dueModelSyncSQL, now.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Compare full credentials and the controlling fields; concurrent edits, key
// rotation, unlinking or disabling must prevent a stale network result landing.
const applyModelSyncSQL = `UPDATE accounts
SET credentials = CASE WHEN $1::jsonb IS NULL THEN credentials
 ELSE jsonb_set(COALESCE(credentials,'{}'::jsonb),'{model_mapping}',$1::jsonb,true) END,
 extra=jsonb_set(COALESCE(extra,'{}'::jsonb),'{upstream_model_sync}',$2::jsonb,true),
 updated_at=NOW()
WHERE id=$3 AND deleted_at IS NULL AND platform=$4 AND type='apikey'
 AND credentials=$5::jsonb AND proxy_id IS NOT DISTINCT FROM $6
 AND COALESCE(extra->'upstream_model_sync_enabled','null'::jsonb)=$7::jsonb
 AND COALESCE(extra->'manual_supplier_id','null'::jsonb)=$8::jsonb
 AND COALESCE(extra->'upstream_model_sync','null'::jsonb)=$9::jsonb`

func (r *accountRepository) ApplyModelSync(ctx context.Context, account *service.Account, mapping map[string]string, snapshot *service.UpstreamModelSyncSnapshot) (bool, error) {
	if account == nil || snapshot == nil {
		return false, service.ErrAccountNilInput
	}
	if dbent.TxFromContext(ctx) == nil {
		tx, err := r.client.Tx(ctx)
		if errors.Is(err, dbent.ErrTxStarted) {
			return r.applyModelSyncInTx(ctx, account, mapping, snapshot)
		}
		if err != nil {
			return false, err
		}
		defer func() { _ = tx.Rollback() }()
		applied, err := r.applyModelSyncInTx(dbent.NewTxContext(ctx, tx), account, mapping, snapshot)
		if err != nil || !applied {
			return applied, err
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		if mapping != nil || service.AutomaticModelSyncEnabled(account) || account.HasFreshOpenAIInferenceCatalog(time.Now()) {
			r.syncSchedulerAccountSnapshot(ctx, account.ID)
		}
		return true, nil
	}
	return r.applyModelSyncInTx(ctx, account, mapping, snapshot)
}

func (r *accountRepository) applyModelSyncInTx(ctx context.Context, account *service.Account, mapping map[string]string, snapshot *service.UpstreamModelSyncSnapshot) (bool, error) {
	marshal := func(value any) (string, error) { body, err := json.Marshal(value); return string(body), err }
	credentials, err := marshal(account.Credentials)
	if err != nil {
		return false, err
	}
	payload, err := marshal(snapshot)
	if err != nil {
		return false, err
	}
	var models any
	if mapping != nil {
		models, err = marshal(mapping)
		if err != nil {
			return false, err
		}
	}
	enabled, err := marshal(account.Extra[service.UpstreamModelSyncEnabledKey])
	if err != nil {
		return false, err
	}
	supplier, err := marshal(account.Extra["manual_supplier_id"])
	if err != nil {
		return false, err
	}
	prior, err := marshal(account.Extra[service.UpstreamModelSyncSnapshotKey])
	if err != nil {
		return false, err
	}
	client := clientFromContext(ctx, r.client)
	result, err := client.ExecContext(ctx, applyModelSyncSQL, models, payload, account.ID, account.Platform, credentials, account.ProxyID, enabled, supplier, prior)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	if mapping != nil || service.AutomaticModelSyncEnabled(account) || account.HasFreshOpenAIInferenceCatalog(time.Now()) {
		if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, nil); err != nil {
			return false, err
		}
	}
	return true, nil
}
