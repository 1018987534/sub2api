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

// The ordinary editor holds the row lock here; its model list can be stale.
func (r *accountRepository) preserveAutomaticModelMapping(ctx context.Context, client *dbent.Client, account *service.Account) error {
	if !service.AutomaticModelSyncEnabled(account) {
		return nil
	}
	rows, err := client.QueryContext(ctx, `SELECT credentials->'model_mapping' FROM accounts WHERE id=$1`, account.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return service.ErrAccountNotFound
	}
	var raw []byte
	if err := rows.Scan(&raw); err != nil {
		return err
	}
	if account.Credentials == nil {
		account.Credentials = map[string]any{}
	}
	delete(account.Credentials, "model_mapping")
	if len(raw) > 0 {
		var mapping any
		if err := json.Unmarshal(raw, &mapping); err != nil {
			return err
		}
		account.Credentials["model_mapping"] = mapping
	}
	return rows.Err()
}

const dueModelSyncSQL = `SELECT id FROM accounts
WHERE deleted_at IS NULL AND type='apikey'
 AND platform IN ('openai','anthropic','gemini','grok','kimi','zhipu','deepseek','minimax')
 AND CASE WHEN extra ? 'upstream_model_sync_enabled'
   THEN extra->'upstream_model_sync_enabled'='true'::jsonb
   ELSE COALESCE(extra->>'manual_supplier_id','')<>'' END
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
		if mapping != nil || account.HasFreshOpenAIInferenceCatalog(time.Now()) {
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
	if mapping != nil || account.HasFreshOpenAIInferenceCatalog(time.Now()) {
		if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, nil); err != nil {
			return false, err
		}
	}
	return true, nil
}
