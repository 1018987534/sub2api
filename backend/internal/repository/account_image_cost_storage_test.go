//go:build unit

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// All rows and DDL are confined to a transaction-local schema and rolled back.
func TestAccountImageCostStorage(t *testing.T) {
	dsn := os.Getenv("SUB2API_IMAGE_COST_TEST_DSN")
	if dsn == "" {
		t.Skip("set SUB2API_IMAGE_COST_TEST_DSN to a disposable PostgreSQL database")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	schema := fmt.Sprintf("image_cost_test_%d", time.Now().UnixNano())
	_, err = tx.ExecContext(ctx, "CREATE SCHEMA "+schema+"; SET LOCAL search_path TO "+schema)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "CREATE TABLE groups (id BIGINT PRIMARY KEY); CREATE TABLE usage_logs (id BIGSERIAL PRIMARY KEY, total_cost NUMERIC(20,10), actual_cost NUMERIC(20,10), account_stats_cost NUMERIC(20,10), account_rate_multiplier NUMERIC(10,4)); INSERT INTO usage_logs(total_cost,actual_cost,account_rate_multiplier) VALUES (0.005,0.005,0.0041)")
	require.NoError(t, err)
	for _, name := range []string{"159_batch_image_foundation.sql", "160_batch_image_provider_refs.sql", "161_batch_image_pricing_snapshot.sql", "164_batch_image_download_and_user_delete.sql", "166_batch_image_task_name.sql", "169_batch_image_parent_batch.sql"} {
		data, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, string(data))
		require.NoError(t, err, name)
	}
	_, err = tx.ExecContext(ctx, "ALTER TABLE batch_image_jobs ADD COLUMN session_id VARCHAR(255)")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "CREATE INDEX usage_rate_value_test_idx ON usage_logs(account_rate_multiplier); CREATE INDEX usage_rate_cover_test_idx ON usage_logs(id) INCLUDE(account_rate_multiplier)")
	require.NoError(t, err)
	storage := make(map[string]int64)
	for _, name := range []string{"usage_logs", "usage_logs_pkey", "usage_rate_value_test_idx", "usage_rate_cover_test_idx", "batch_image_jobs"} {
		var file int64
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_relation_filenode($1::regclass)", name).Scan(&file))
		storage[name] = file
	}
	migration, err := migrations.FS.ReadFile("258_account_image_cost_pricing.sql")
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		_, err = tx.ExecContext(ctx, string(migration))
		require.NoError(t, err, "migration is repeatable")
	}
	for name, before := range storage {
		var after int64
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_relation_filenode($1::regclass)", name).Scan(&after))
		require.Equal(t, before, after, "%s must not be rewritten by the precision migration", name)
	}
	// Already-upgraded databases also normalize without rewriting historical data.
	_, err = tx.ExecContext(ctx, "ALTER TABLE usage_logs ALTER COLUMN account_rate_multiplier TYPE NUMERIC(20,12)")
	require.NoError(t, err)
	var constrainedFile int64
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_relation_filenode('usage_logs')").Scan(&constrainedFile))
	normalize, err := migrations.FS.ReadFile("260_account_rate_multiplier_metadata_only.sql")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(normalize))
	require.NoError(t, err)
	var normalizedFile int64
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_relation_filenode('usage_logs')").Scan(&normalizedFile))
	require.Equal(t, constrainedFile, normalizedFile, "existing upgraded tables must not be rewritten")
	_, err = tx.ExecContext(ctx, "INSERT INTO usage_logs(total_cost,actual_cost,account_stats_cost,account_rate_multiplier) VALUES (0.005,0.005,1,0.004072)")
	require.NoError(t, err)
	var rate, customer, cost float64
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT account_rate_multiplier,actual_cost,account_stats_cost*account_rate_multiplier FROM usage_logs WHERE id=2").Scan(&rate, &customer, &cost))
	require.Equal(t, 0.004072, rate)
	require.Equal(t, 0.005, customer)
	require.Equal(t, 0.004072, cost)
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT SUM(COALESCE(account_stats_cost,total_cost)*COALESCE(account_rate_multiplier,1)) FROM usage_logs").Scan(&cost))
	require.InDelta(t, 0.0040925, cost, 1e-12, "historical cost is unchanged and aggregate uses the new quote")
	repo := &batchImageRepository{sql: tx}
	snapshot := &service.AccountImageCostSnapshot{UnitPrice: 1, RateMultiplier: 0.004072}
	job, err := repo.CreateBatchImageJob(ctx, service.CreateBatchImageJobParams{BatchID: "image_cost_snapshot", Provider: service.BatchImageProviderGeminiAPI, Model: "gemini-image", UserID: 1, ItemCount: 2, AccountImageCost: snapshot, AccountRateMultiplier: 0.004072})
	require.NoError(t, err)
	require.Equal(t, snapshot, job.AccountImageCost)
	require.Equal(t, 0.004072, job.AccountRateMultiplier)
	read, err := repo.GetBatchImageJobByBatchID(ctx, job.BatchID)
	require.NoError(t, err)
	require.Equal(t, snapshot, read.AccountImageCost)
	legacy, err := repo.CreateBatchImageJob(ctx, service.CreateBatchImageJobParams{BatchID: "legacy_image_cost", Provider: service.BatchImageProviderGeminiAPI, Model: "gemini-image", UserID: 1, ItemCount: 1})
	require.NoError(t, err)
	require.Nil(t, legacy.AccountImageCost)
}
