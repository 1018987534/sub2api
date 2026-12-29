package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Run against an explicitly supplied throwaway database. The database name guard
// prevents accidentally running this destructive fixture against business data.
func TestDataRetentionPostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_RETENTION_TEST_DSN")
	if dsn == "" {
		t.Skip("set SUB2API_RETENTION_TEST_DSN to an isolated sub2api_retention_test database")
	}
	previousTimezone := timezone.Location().String()
	require.NoError(t, timezone.Init("Asia/Shanghai"))
	t.Cleanup(func() { require.NoError(t, timezone.Init(previousTimezone)) })
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	var name string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name))
	require.True(t, strings.HasPrefix(name, "sub2api_retention_test"), "refusing fixture outside a dedicated test database")
	require.NoError(t, ApplyMigrations(ctx, db))
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := service.DataRetentionCutoff(now, 7)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err, q)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRowContext(ctx, q, args...).Scan(&n))
		return n
	}
	var uid, kid, aid, cid int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,balance,frozen_balance,total_recharged) VALUES('retention-fixture@example.invalid','not-a-password',123.12345678,4.87654321,200) RETURNING id`).Scan(&uid))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name) VALUES($1,'retention-fixture-key','retention') RETURNING id`, uid).Scan(&kid))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('retention','openai','apikey') RETURNING id`).Scan(&aid))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO support_conversations(user_id) VALUES($1) RETURNING id`, uid).Scan(&cid))
	repo := newDashboardAggregationRepositoryWithSQL(db)
	repo.clock = func() time.Time { return now }

	t.Run("financial_balance_changes_are_atomic_and_rollback_clean", func(t *testing.T) {
		exec("UPDATE users SET balance=balance-0.12345678,frozen_balance=frozen_balance+0.12345678 WHERE id=$1", uid)
		require.Equal(t, 1, count("SELECT COUNT(*) FROM balance_transactions WHERE user_id=$1", uid))
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, "UPDATE users SET balance=balance+3 WHERE id=$1", uid)
		require.NoError(t, err)
		require.NoError(t, tx.Rollback())
		require.Equal(t, 1, count("SELECT COUNT(*) FROM balance_transactions WHERE user_id=$1", uid))
		var valid bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT u.balance=o.balance+COALESCE((SELECT SUM(balance_after-balance_before) FROM balance_transactions WHERE user_id=u.id),0) AND u.frozen_balance=o.frozen_balance+COALESCE((SELECT SUM(frozen_after-frozen_before) FROM balance_transactions WHERE user_id=u.id),0) FROM users u JOIN financial_balance_openings o ON o.user_id=u.id WHERE u.id=$1`, uid).Scan(&valid))
		require.True(t, valid)
	})
	var oldUsage, boundaryUsage, recentUsage int64
	for i, at := range []time.Time{cutoff.Add(-time.Microsecond), cutoff, now.Add(-time.Hour)} {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,actual_cost,total_cost,account_stats_cost,account_rate_multiplier,created_at) VALUES($1,$2,$3,$4,'fixture-model',0.123456789,0.234567891,0.345678912,1.23456789,$5) RETURNING id`, uid, kid, aid, []string{"retention-old", "retention-boundary", "retention-recent"}[i], at).Scan(&id))
		switch i {
		case 0:
			oldUsage = id
		case 1:
			boundaryUsage = id
		case 2:
			recentUsage = id
		}
	}
	exec(`INSERT INTO billing_usage_entries(usage_log_id,user_id,api_key_id,billing_type,delta_usd) VALUES($1,$2,$3,0,-0.123456789)`, oldUsage, uid, kid)
	exec(`INSERT INTO payment_orders(user_id,amount,pay_amount,status,expires_at,created_at) VALUES($1,20,20,'COMPLETED',$2,$3)`, uid, now.Add(time.Hour), now.AddDate(-1, 0, 0))
	exec(`INSERT INTO payment_audit_logs(order_id,action,detail,created_at) VALUES('retention-fixture','REFUND_PENDING','{}',$1)`, now.AddDate(-1, 0, 0))
	exec(`INSERT INTO redeem_codes(code,type,value,status,used_by,used_at,created_at) VALUES('retention-fixture','admin_balance',20,'used',$1,$2,$2)`, uid, now.AddDate(-1, 0, 0))
	exec(`INSERT INTO usage_billing_dedup(request_id,api_key_id,request_fingerprint,created_at) VALUES('retention-dedup',$1,'fixture',$2)`, kid, now.AddDate(-2, 0, 0))
	// A read old message, an unread expired message, and two retained messages.
	var oldUnread int64
	for i, at := range []time.Time{cutoff.Add(-2 * time.Hour), cutoff.Add(-time.Hour), cutoff, now} {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO support_messages(conversation_id,sender_type,sender_id,content,idempotency_key,created_at) VALUES($1,'user',$2,'fixture',$3,$4) RETURNING id`, cid, uid, []string{"read-old", "unread-old", "boundary", "recent"}[i], at).Scan(&id))
		exec("UPDATE support_conversations SET unread_by_admin=unread_by_admin+1,last_message_at=$2 WHERE id=$1", cid, at)
		if i == 0 {
			exec("SELECT mark_support_conversation_read($1,TRUE)", cid)
		}
		if i == 1 {
			oldUnread = id
			exec(`INSERT INTO support_attachments(message_id,conversation_id,uploader_type,uploader_id,filename,content_type,size_bytes,data) VALUES($1,$2,'user',$3,'test.txt','text/plain',1,'x')`, id, cid, uid)
		}
	}

	// Include enough old logs to cross a batch, and protect unfinished jobs.
	exec(`INSERT INTO ops_system_logs(level,message,created_at) SELECT 'info','fixture',$1 FROM generate_series(1,1001)`, cutoff.Add(-time.Hour))
	exec(`INSERT INTO ops_system_logs(level,message,created_at) VALUES('info','boundary',$1)`, cutoff)
	exec(`INSERT INTO audit_logs(action,created_at) VALUES('old',$1),('boundary',$2)`, cutoff.Add(-time.Hour), cutoff)
	exec(`INSERT INTO prompt_audit_jobs(status,created_at) VALUES('done',$1),('processing',$1)`, cutoff.Add(-time.Hour))

	for i, days := range []int{20, 31} {
		exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,actual_cost,total_cost,created_at) VALUES($1,$2,$3,$4,'fixture',0.5,0.7,$5)`, uid, kid, aid, []string{"retention-twenty", "retention-thirtyone"}[i], now.Add(-time.Duration(days)*24*time.Hour))
	}
	usageRepo := &usageLogRepository{sql: db}
	beforeAmounts := &DashboardStats{}
	require.NoError(t, usageRepo.fillDashboardFinancialTotals(ctx, beforeAmounts, time.Time{}, time.Time{}))
	require.NoError(t, usageRepo.fillDashboardMonthStats(ctx, beforeAmounts, now, true))
	t.Run("thirty_day_window_retains_twenty_day_usage", func(t *testing.T) {
		require.NoError(t, repo.CleanupOperationalData(ctx, now, 30))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM usage_logs WHERE request_id='retention-twenty'"))
		require.Zero(t, count("SELECT COUNT(*) FROM usage_logs WHERE request_id='retention-thirtyone'"))
	})
	var beforeBalance, beforeFrozen, beforeTotal string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT balance::text,frozen_balance::text,total_recharged::text FROM users WHERE id=$1", uid).Scan(&beforeBalance, &beforeFrozen, &beforeTotal))
	t.Run("seven_day_cleanup_preserves_finance_and_boundary_and_unread", func(t *testing.T) {
		require.NoError(t, repo.CleanupOperationalData(ctx, now, 7))
		require.Zero(t, count("SELECT COUNT(*) FROM usage_logs WHERE id=$1", oldUsage))
		require.Equal(t, 2, count("SELECT COUNT(*) FROM usage_logs WHERE id IN($1,$2)", boundaryUsage, recentUsage))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM financial_usage_entries WHERE source_usage_id=$1", oldUsage))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM billing_usage_entries WHERE usage_log_id=$1", oldUsage))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM payment_orders WHERE user_id=$1", uid))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM payment_audit_logs WHERE order_id='retention-fixture'"))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM redeem_codes WHERE used_by=$1", uid))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM usage_billing_dedup_archive WHERE request_id='retention-dedup'"))
		require.Equal(t, 2, count("SELECT COUNT(*) FROM support_messages WHERE conversation_id=$1", cid))
		require.Zero(t, count("SELECT COUNT(*) FROM support_attachments WHERE message_id=$1", oldUnread))
		require.Equal(t, 2, count("SELECT unread_by_admin FROM support_conversations WHERE id=$1", cid))
		var bal, frozen, total string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT balance::text,frozen_balance::text,total_recharged::text FROM users WHERE id=$1", uid).Scan(&bal, &frozen, &total))
		require.Equal(t, beforeBalance, bal)
		require.Equal(t, beforeFrozen, frozen)
		require.Equal(t, beforeTotal, total)
		var multiplier string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT account_rate_multiplier::text FROM financial_usage_entries WHERE source_usage_id=$1", oldUsage).Scan(&multiplier))
		require.Equal(t, "1.23456789", multiplier)
		require.NoError(t, repo.CleanupOperationalData(ctx, now, 7))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM financial_usage_entries WHERE source_usage_id=$1", oldUsage))
	})
	t.Run("financial_totals_and_source_facts_survive_cleanup", func(t *testing.T) {
		after := &DashboardStats{}
		require.NoError(t, usageRepo.fillDashboardFinancialTotals(ctx, after, time.Time{}, time.Time{}))
		require.NoError(t, usageRepo.fillDashboardMonthStats(ctx, after, now, false))
		require.Equal(t, beforeAmounts, after)
		require.Equal(t, 1, count("SELECT COUNT(*) FROM financial_source_events WHERE source_type='payment_orders'"))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM financial_source_events WHERE source_type='payment_audit_logs'"))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM financial_source_events WHERE source_type='redeem_codes'"))
		require.Zero(t, count(`SELECT COUNT(*) FROM financial_source_events WHERE facts ?| ARRAY['detail','code','content','payment_url','password_hash']`))
		// Even a restored overlapping source snapshot must not inflate financial totals.
		exec(`INSERT INTO financial_usage_entries(source_usage_id,source_created_at,user_id,api_key_id,account_id,billing_type,actual_cost,total_cost,account_stats_cost,account_rate_multiplier) SELECT id,created_at,user_id,api_key_id,account_id,billing_type,actual_cost,total_cost,account_stats_cost,account_rate_multiplier FROM usage_logs WHERE id=$1`, recentUsage)
		afterOverlap := &DashboardStats{}
		require.NoError(t, usageRepo.fillDashboardFinancialTotals(ctx, afterOverlap, time.Time{}, time.Time{}))
		require.Equal(t, beforeAmounts.TotalActualCost, afterOverlap.TotalActualCost)
		exec("DELETE FROM financial_usage_entries WHERE source_usage_id=$1", recentUsage)
	})
	t.Run("logs_batch_boundary_and_unfinished_work", func(t *testing.T) {
		require.Equal(t, 1, count("SELECT COUNT(*) FROM ops_system_logs"))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM audit_logs"))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM prompt_audit_jobs WHERE status='processing'"))
		require.Zero(t, count("SELECT COUNT(*) FROM prompt_audit_jobs WHERE status='done'"))
	})
	t.Run("support_cleanup_serializes_with_send_and_read", func(t *testing.T) {
		var userID, convID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES('concurrent@example.invalid','fixture') RETURNING id`).Scan(&userID))
		require.NoError(t, db.QueryRowContext(ctx, "INSERT INTO support_conversations(user_id) VALUES($1) RETURNING id", userID).Scan(&convID))
		exec(`INSERT INTO support_messages(conversation_id,sender_id,sender_type,content,idempotency_key,created_at) VALUES($1,$2,'user','old','concurrent-old',$3)`, convID, userID, cutoff.Add(-time.Hour))
		exec("UPDATE support_conversations SET unread_by_admin=1 WHERE id=$1", convID)
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, "SELECT id FROM support_conversations WHERE id=$1 FOR UPDATE", convID)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO support_messages(conversation_id,sender_id,sender_type,content,idempotency_key,created_at) VALUES($1,$2,'user','new','concurrent-new',$3)`, convID, userID, now)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, "UPDATE support_conversations SET unread_by_admin=unread_by_admin+1 WHERE id=$1", convID)
		require.NoError(t, err)
		// Cleanup skips this busy conversation, rather than deleting between send and counter update.
		limited, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		require.NoError(t, repo.cleanupSupportMessages(limited, cutoff))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM support_messages WHERE idempotency_key='concurrent-old'"))
		require.NoError(t, tx.Commit())
		require.NoError(t, repo.cleanupSupportMessages(ctx, cutoff))
		require.Equal(t, 1, count("SELECT unread_by_admin FROM support_conversations WHERE id=$1", convID))
		exec("SELECT mark_support_conversation_read($1,TRUE)", convID)
		require.Zero(t, count("SELECT COUNT(*) FROM support_messages WHERE conversation_id=$1 AND unread_by_admin", convID))
		// The final old message can be removed without deleting its user or empty state.
		exec("UPDATE support_messages SET created_at=$2 WHERE conversation_id=$1", convID, cutoff.Add(-time.Hour))
		require.NoError(t, repo.cleanupSupportMessages(ctx, cutoff))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM support_conversations WHERE id=$1 AND last_message_at IS NULL AND unread_by_admin=0", convID))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM users WHERE id=$1", userID))
	})

	t.Run("expired_feedback_and_protection_payloads_are_removed", func(t *testing.T) {
		exec(`INSERT INTO feedback_submissions(user_id,category,subject,content,idempotency_key,created_at) VALUES($1,'problem','fixture','old feedback','old',$2)`, uid, cutoff.Add(-time.Hour))
		exec(`INSERT INTO intelligence_degraded_events(run_id,account_id,account_name,group_id,group_name,checked_at,generation,duration_ms,answer,error,config_snapshot) VALUES(1001,$1,'fixture',0,'fixture',$2,'fixture-open',1,'old answer','old error','{"secret_prompt":"fixture"}')`, aid, cutoff.Add(-time.Hour))
		require.NoError(t, repo.CleanupOperationalData(ctx, now, 7))
		require.Zero(t, count("SELECT COUNT(*) FROM feedback_submissions WHERE user_id=$1", uid))
		require.Equal(t, 1, count(`SELECT COUNT(*) FROM intelligence_degraded_events WHERE run_id=1001 AND recovered_at IS NULL AND answer='' AND error='' AND config_snapshot='{}'::jsonb`))
		exec("UPDATE intelligence_degraded_events SET recovered_at=$1 WHERE run_id=1001", now)
		require.NoError(t, repo.CleanupOperationalData(ctx, now, 7))
		require.Zero(t, count("SELECT COUNT(*) FROM intelligence_degraded_events WHERE run_id=1001"))
	})
	t.Run("v2_backfill_obeys_policy_and_cannot_recreate_expired_rollups", func(t *testing.T) {
		exec(`INSERT INTO settings(key,value) VALUES('data_retention_policy','{"retention_days":7}') ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value`)
		monitor := &channelMonitorV2Repository{db: db}
		require.NoError(t, monitor.RecomputeRange(ctx, now.Add(-20*24*time.Hour), now.Add(-19*24*time.Hour)))
		require.Zero(t, count("SELECT COUNT(*) FROM channel_monitor_v2_metrics_rollup"))
		exec(`INSERT INTO channel_monitor_v2_metrics_rollup(bucket_start,bucket_seconds,platform,group_id,model) VALUES($1,86400,'openai',0,'fixture')`, now.Add(-20*24*time.Hour))
		require.NoError(t, monitor.RecomputeRange(ctx, now.Add(-time.Hour), now))
		require.Zero(t, count("SELECT COUNT(*) FROM channel_monitor_v2_metrics_rollup WHERE bucket_start<$1", cutoff))
		exec(`UPDATE settings SET value='{"retention_days":null}' WHERE key='data_retention_policy'`)
		require.Error(t, monitor.RecomputeRange(ctx, now.Add(-time.Hour), now))
		exec(`UPDATE settings SET value='{"retention_days":7}' WHERE key='data_retention_policy'`)
	})

	t.Run("archive_dedup_still_blocks_old_billing", func(t *testing.T) {
		billing := &usageBillingRepository{db: db}
		result, err := billing.Apply(ctx, &service.UsageBillingCommand{RequestID: "retention-dedup", RequestFingerprint: "fixture", APIKeyID: kid, UserID: uid, BalanceCost: 50})
		require.NoError(t, err)
		require.False(t, result.Applied)
		var bal string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT balance::text FROM users WHERE id=$1", uid).Scan(&bal))
		require.Equal(t, beforeBalance, bal)
	})
	t.Run("missing_financial_protection_fails_closed", func(t *testing.T) {
		exec("ALTER TABLE usage_logs DISABLE TRIGGER preserve_usage_financial_entry")
		require.ErrorContains(t, repo.CleanupOperationalData(ctx, now, 7), "protection is not ready")
		exec("ALTER TABLE usage_logs ENABLE TRIGGER preserve_usage_financial_entry")
	})
	t.Run("financial_archive_conflict_rolls_back_deletion", func(t *testing.T) {
		exec(`INSERT INTO financial_usage_entries(source_usage_id,source_created_at,user_id,api_key_id,account_id,billing_type,actual_cost,total_cost) SELECT id,created_at,user_id,api_key_id,account_id,billing_type,999,999 FROM usage_logs WHERE id=$1`, boundaryUsage)
		_, err := db.ExecContext(ctx, "DELETE FROM usage_logs WHERE id=$1", boundaryUsage)
		require.ErrorContains(t, err, "snapshot conflict")
		require.Equal(t, 1, count("SELECT COUNT(*) FROM usage_logs WHERE id=$1", boundaryUsage))
		exec("DELETE FROM financial_usage_entries WHERE source_usage_id=$1", boundaryUsage)
	})
	t.Run("partitioned_row_delete_preserves_financial_triggers_and_kept_rows", func(t *testing.T) {
		conn, err := db.Conn(ctx)
		require.NoError(t, err)
		defer func() {
			conn.ExecContext(ctx, "SET search_path=public")
			conn.ExecContext(ctx, "DROP SCHEMA IF EXISTS retention_partition_fixture CASCADE")
			conn.Close()
		}()
		run := func(query string, args ...any) {
			_, err := conn.ExecContext(ctx, query, args...)
			require.NoError(t, err)
		}
		run("CREATE SCHEMA retention_partition_fixture")
		run("SET search_path=retention_partition_fixture,public")
		run("CREATE TABLE retention_partition_fixture.usage_logs (LIKE public.usage_logs INCLUDING DEFAULTS) PARTITION BY RANGE(created_at)")
		split := cutoff.Add(-20 * 24 * time.Hour).Format(time.RFC3339)
		run("CREATE TABLE usage_logs_old PARTITION OF retention_partition_fixture.usage_logs FOR VALUES FROM (MINVALUE) TO ('" + split + "')")
		run("CREATE TABLE usage_logs_boundary PARTITION OF retention_partition_fixture.usage_logs FOR VALUES FROM ('" + split + "') TO (MAXVALUE)")
		run("CREATE TRIGGER preserve_usage_financial_entry BEFORE DELETE ON retention_partition_fixture.usage_logs FOR EACH ROW EXECUTE FUNCTION public.preserve_usage_financial_entry()")
		for i, at := range []time.Time{cutoff.Add(-40 * 24 * time.Hour), cutoff.Add(-time.Microsecond), cutoff} {
			run(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,actual_cost,total_cost,created_at) VALUES($1,$2,$3,$4,'fixture',0.1,0.2,$5)`, uid, kid, aid, []string{"partition-old", "partition-boundary-old", "partition-kept"}[i], at)
		}
		// The first tuple in each partition shares its CTID; tableoid must distinguish them.
		require.NoError(t, newDashboardAggregationRepositoryWithSQL(conn).cleanupUsageLogsBatches(ctx, cutoff))
		var retained, partitions int
		require.NoError(t, conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs").Scan(&retained))
		require.Equal(t, 1, retained)
		require.NoError(t, conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_inherits WHERE inhparent='retention_partition_fixture.usage_logs'::regclass").Scan(&partitions))
		require.Equal(t, 2, partitions)
		require.Equal(t, 2, count("SELECT COUNT(*) FROM financial_usage_entries WHERE request_id IN ('partition-old','partition-boundary-old')"))
	})

}
