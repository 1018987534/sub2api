package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type retentionTarget struct {
	table, column, condition string
	castDate                 bool
}

// This is a closed, source-controlled allowlist. No table/column name or WHERE
// clause may come from an API request or a setting. Financial tables and active
// queues/configuration deliberately never appear here.
var operationalRetentionTargets = []retentionTarget{
	{"ops_error_logs", "created_at", "TRUE", false},
	{"ops_ingress_reject_aggregates", "bucket_start", "TRUE", false},
	{"ops_alert_events", "created_at", "TRUE", false},
	{"ops_system_logs", "created_at", "TRUE", false},
	{"ops_system_log_cleanup_audits", "created_at", "TRUE", false},
	{"ops_system_metrics", "created_at", "TRUE", false},
	{"ops_metrics_hourly", "bucket_start", "TRUE", false},
	{"ops_metrics_daily", "bucket_date", "TRUE", true},
	{"audit_logs", "created_at", "TRUE", false},
	{"feedback_submissions", "created_at", "TRUE", false},
	{"account_error_notifications", "completed_at", "outcome <> 'pending'", false},
	{"intelligence_degraded_events", "checked_at", "recovered_at IS NOT NULL", false},
	{"content_moderation_logs", "created_at", "TRUE", false},
	{"prompt_audit_jobs", "created_at", "status IN ('done','failed')", false},
	{"scheduled_test_results", "created_at", "TRUE", false},
	{"intelligence_check_runs", "checked_at", "TRUE", false},
	{"intelligence_recovery_runs", "started_at", "status <> 'running'", false},
	{"channel_monitor_histories", "checked_at", "TRUE", false},
	{"channel_monitor_daily_rollups", "bucket_date", "TRUE", true},
	{"usage_dashboard_hourly", "bucket_start", "TRUE", false},
	{"usage_dashboard_hourly_users", "bucket_start", "TRUE", false},
	{"usage_dashboard_daily", "bucket_date", "TRUE", true},
	{"usage_dashboard_daily_users", "bucket_date", "TRUE", true},
	{"usage_group_daily_rollups", "bucket_date", "TRUE", true},
	{"channel_monitor_v2_metrics_1m", "bucket_start", "TRUE", false},
	{"channel_monitor_v2_user_metrics_1m", "bucket_start", "TRUE", false},
	{"channel_monitor_v2_error_metrics_1m", "bucket_start", "TRUE", false},
	{"channel_monitor_v2_latency_histograms_1m", "bucket_start", "TRUE", false},
	{"channel_monitor_v2_metrics_rollup", "bucket_start", "TRUE", false},
	{"channel_monitor_v2_user_metrics_rollup", "bucket_start", "TRUE", false},
	{"channel_monitor_v2_error_metrics_rollup", "bucket_start", "TRUE", false},
	{"channel_monitor_v2_latency_histograms_rollup", "bucket_start", "TRUE", false},
}

func (r *dashboardAggregationRepository) CleanupOperationalData(ctx context.Context, now time.Time, days int) error {
	if days < 1 || days > service.MaxDataRetentionDays {
		return fmt.Errorf("invalid retention_days: %d", days)
	}
	// Refuse deletion if financial protection is not installed/enabled. A startup
	// or migration problem must not turn the retention job into an unsafe fallback.
	var protected int
	if err := scanSingleRow(ctx, r.sql, `SELECT COUNT(*) FROM pg_trigger
 WHERE NOT tgisinternal AND tgenabled IN ('O','A') AND
 ((tgrelid='usage_logs'::regclass AND tgname='preserve_usage_financial_entry') OR
 (tgrelid='users'::regclass AND tgname='preserve_balance_transaction'))`, nil, &protected); err != nil {
		return err
	}
	if protected != 2 {
		return fmt.Errorf("financial retention protection is not ready")
	}
	cutoff := service.DataRetentionCutoff(now, days)
	// The trigger archives each source financial snapshot in the same transaction
	// as deletion. Never DROP a nonempty partition (which bypasses row triggers).
	if err := r.cleanupRetainedUsageLogs(ctx, cutoff); err != nil {
		return fmt.Errorf("usage retention: %w", err)
	}
	if err := r.cleanupSupportMessages(ctx, cutoff); err != nil {
		return err
	}
	if err := r.scrubExpiredProtectionDetails(ctx, cutoff); err != nil {
		return err
	}
	for _, target := range operationalRetentionTargets {
		if err := r.cleanupOperationalTarget(ctx, target, cutoff); err != nil {
			return err
		}
	}
	// The independent official dedup archive retains long-term replay protection.
	if err := r.CleanupUsageBillingDedup(ctx, service.DataRetentionCutoff(now, 365)); err != nil {
		return err
	}
	return nil
}

func (r *dashboardAggregationRepository) cleanupRetainedUsageLogs(ctx context.Context, cutoff time.Time) error {
	// Invalidate the partially retained boundary day before advancing its lower
	// bound. Otherwise an already-published day bucket would retain expired costs.
	if err := invalidateGroupUsageRollupsAt(ctx, r.sql, cutoff); err != nil {
		return err
	}
	if err := expireGroupUsageRollupsBefore(ctx, r.sql, cutoff); err != nil {
		return err
	}
	if err := r.cleanupOperationalTarget(ctx, retentionTarget{table: "usage_logs", column: "created_at", condition: "TRUE"}, cutoff); err != nil {
		return err
	}
	return r.SyncGroupUsageRollups(ctx, service.GroupUsageTodayStart(r.now()))
}

func (r *dashboardAggregationRepository) cleanupOperationalTarget(ctx context.Context, t retentionTarget, cutoff time.Time) error {
	// Optional modules can be absent in isolated installations; missing a relation
	// is checked before executing a DELETE, not masked as a successful SQL error.
	var exists bool
	if err := scanSingleRow(ctx, r.sql, "SELECT to_regclass($1) IS NOT NULL", []any{t.table}, &exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	cutoffExpr := "$1"
	var cutoffValue any = cutoff
	if t.castDate {
		cutoffExpr = "$1::date"
		cutoffValue = service.GroupUsageDate(cutoff)
	}
	query := fmt.Sprintf(`WITH victims AS (
 SELECT tableoid,ctid FROM %s WHERE %s < %s AND (%s)
 ORDER BY %s LIMIT $2
 ) DELETE FROM %s WHERE (tableoid,ctid) IN (SELECT tableoid,ctid FROM victims)`, t.table, t.column, cutoffExpr, t.condition, t.column, t.table)
	var total int64
	for {
		result, err := retentionBatch(ctx, r.sql, query, cutoffValue, 1000)
		if err != nil {
			return fmt.Errorf("retention %s: %w", t.table, err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		total += n
		if n < 1000 {
			if total > 0 {
				slog.Info("data retention deleted expired rows", "table", t.table, "rows", total)
			}
			return nil
		}
		if err := retentionYield(ctx); err != nil {
			return err
		}
	}
}

func (r *dashboardAggregationRepository) cleanupSupportMessages(ctx context.Context, cutoff time.Time) error {
	db, ok := r.sql.(*sql.DB)
	if !ok {
		return fmt.Errorf("support retention requires a transactional database")
	}
	for {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='15s'"); err != nil {
			_ = tx.Rollback()
			return err
		}
		// All message inserts/reads acquire this same row first. An attachment insert
		// cannot race cleanup and leave an unread increment without its message.
		var id int64
		err = tx.QueryRowContext(ctx, `SELECT c.id FROM support_conversations c
   WHERE EXISTS(SELECT 1 FROM support_messages m WHERE m.conversation_id=c.id AND m.created_at<$1)
   ORDER BY c.id LIMIT 1 FOR UPDATE OF c SKIP LOCKED`, cutoff).Scan(&id)
		if err == sql.ErrNoRows {
			_ = tx.Rollback()
			return nil
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		_, err = tx.ExecContext(ctx, `WITH victims AS (
   SELECT id FROM support_messages WHERE conversation_id=$1 AND created_at<$2 ORDER BY created_at,id LIMIT 1000
  ), removed AS (
   DELETE FROM support_messages WHERE id IN(SELECT id FROM victims)
   RETURNING unread_by_user,unread_by_admin
  ) UPDATE support_conversations SET
   unread_by_user=GREATEST(0,unread_by_user-(SELECT COUNT(*) FROM removed WHERE unread_by_user)),
   unread_by_admin=GREATEST(0,unread_by_admin-(SELECT COUNT(*) FROM removed WHERE unread_by_admin)),
   updated_at=NOW() WHERE id=$1`, id, cutoff)
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE support_conversations SET
    last_message_at=(SELECT MAX(created_at) FROM support_messages WHERE conversation_id=$1),
    manually_unread_by_admin=CASE WHEN EXISTS(SELECT 1 FROM support_messages WHERE conversation_id=$1) THEN manually_unread_by_admin ELSE FALSE END
    WHERE id=$1`, id)
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		if err := retentionYield(ctx); err != nil {
			return err
		}
	}
}

// Keep locks and load bounded. A failed batch rolls back without affecting batches
// already committed; the next scheduled run resumes from the remaining old rows.
func retentionBatch(ctx context.Context, executor sqlExecutor, query string, args ...any) (sql.Result, error) {
	db, ok := executor.(*sql.DB)
	if !ok {
		return executor.ExecContext(ctx, query, args...)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='15s'"); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
func retentionYield(ctx context.Context) error {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type retentionSettingReader struct{ db sqlExecutor }

func (r retentionSettingReader) GetValue(ctx context.Context, key string) (string, error) {
	var value string
	err := scanSingleRow(ctx, r.db, "SELECT value FROM settings WHERE key=$1", []any{key}, &value)
	if errors.Is(err, sql.ErrNoRows) {
		err = service.ErrSettingNotFound
	}
	return value, err
}

// Keep the current protection episode until recovery closes it, but not its old
// model answer, error body or configuration snapshot beyond the retention window.
func (r *dashboardAggregationRepository) scrubExpiredProtectionDetails(ctx context.Context, cutoff time.Time) error {
	var exists bool
	if err := scanSingleRow(ctx, r.sql, "SELECT to_regclass('intelligence_degraded_events') IS NOT NULL", nil, &exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	for {
		result, err := retentionBatch(ctx, r.sql, `WITH victims AS (
   SELECT run_id FROM intelligence_degraded_events WHERE checked_at<$1 AND recovered_at IS NULL
    AND (answer<>'' OR error<>'' OR config_snapshot<>'{}'::jsonb) ORDER BY checked_at LIMIT 1000
  ) UPDATE intelligence_degraded_events SET answer='',error='',config_snapshot='{}'::jsonb WHERE run_id IN (SELECT run_id FROM victims)`, cutoff)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n < 1000 {
			return nil
		}
		if err := retentionYield(ctx); err != nil {
			return err
		}
	}
}
