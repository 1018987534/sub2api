package intelligence

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestDegradedHistoryMigrationAndPermanentRead(t *testing.T) {
	dsn := os.Getenv("INTELLIGENCE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("INTELLIGENCE_TEST_POSTGRES_DSN is not set")
	}
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	schema := "degraded_history_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = db.Close()
		_, _ = admin.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE")
		_ = admin.Close()
	})
	_, err = db.Exec(`CREATE TABLE accounts(id BIGINT PRIMARY KEY,name TEXT NOT NULL,deleted_at TIMESTAMPTZ,extra JSONB NOT NULL DEFAULT '{}' );
CREATE TABLE groups(id BIGINT PRIMARY KEY,name TEXT NOT NULL);
CREATE TABLE intelligence_check_runs(id BIGSERIAL PRIMARY KEY,group_id BIGINT,checked_at TIMESTAMPTZ,duration_ms BIGINT,status TEXT,answer TEXT,error TEXT,config_snapshot JSONB,account_id BIGINT,request_id TEXT,paused BOOLEAN,protection_eligible BOOLEAN,probe_id BIGINT DEFAULT 0);
CREATE TABLE intelligence_recovery_runs(id BIGSERIAL PRIMARY KEY,account_id BIGINT,outcome TEXT,finished_at TIMESTAMPTZ);
INSERT INTO accounts(id,name,deleted_at,extra) VALUES(1,'fixture-name',NULL,'{"intelligence_recovery_required":true}'); INSERT INTO groups VALUES(7,'fixture-group');
INSERT INTO intelligence_check_runs(group_id,checked_at,duration_ms,status,answer,error,config_snapshot,account_id,paused,protection_eligible,probe_id) VALUES
(7,NOW()-INTERVAL '5 hours',1000,'degraded','first','', '{"detector":"dubias-v1"}',1,true,true,0),
(7,NOW()-INTERVAL '4 hours',1000,'degraded','same-episode','', '{"detector":"dubias-v1"}',1,true,true,0),
(7,NOW()-INTERVAL '2 hours',1000,'degraded','next-episode','', '{"detector":"dubias-v1"}',1,true,true,0);
INSERT INTO intelligence_recovery_runs(account_id,outcome,finished_at) VALUES(1,'recovered',NOW()-INTERVAL '3 hours');`)
	require.NoError(t, err)
	store := &SQLStore{DB: db}
	fallback, err := store.DegradedHistory(context.Background(), 0, 25)
	require.NoError(t, err)
	require.Len(t, fallback, 2, "the retained-history fallback should work before migration commit")
	require.Equal(t, "fixture-name", fallback[0].AccountName)
	require.Equal(t, "next-episode", fallback[0].Answer)
	migration, err := os.ReadFile("../../migrations/270_intelligence_degraded_events.sql")
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err, "migration retry must be idempotent")
	records, err := store.DegradedHistory(context.Background(), 0, 25)
	require.NoError(t, err)
	require.Len(t, records, 2)
	require.Equal(t, "fixture-name", records[0].AccountName)
	require.Equal(t, "fixture-group", records[0].GroupName)
	require.Equal(t, "next-episode", records[0].Answer)
	require.Equal(t, "first", records[1].Answer)
	older, err := store.DegradedHistory(context.Background(), records[0].ID, 25)
	require.NoError(t, err)
	require.Len(t, older, 1)
	require.Equal(t, records[1].ID, older[0].ID)
	var firstRecovered, activeRecovered sql.NullTime
	require.NoError(t, db.QueryRow(`SELECT recovered_at FROM intelligence_degraded_events WHERE answer='first'`).Scan(&firstRecovered))
	require.NoError(t, db.QueryRow(`SELECT recovered_at FROM intelligence_degraded_events WHERE answer='next-episode'`).Scan(&activeRecovered))
	require.True(t, firstRecovered.Valid, "backfill should close an episode with a retained recovery")
	require.False(t, activeRecovered.Valid, "the latest episode should remain open")

	// A still-running old instance is observed through the installed trigger.
	_, err = db.Exec(`INSERT INTO intelligence_check_runs(group_id,checked_at,duration_ms,status,answer,error,config_snapshot,account_id,paused,protection_eligible,probe_id) VALUES (7,NOW(),1000,'degraded','same-live-episode','', '{}'::jsonb,1,true,true,0)`)
	require.NoError(t, err)
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM intelligence_degraded_events WHERE account_id=1`).Scan(&count))
	require.Equal(t, 2, count, "subsequent degraded checks in the same isolation episode must not create duplicate events")

	_, err = db.Exec(`INSERT INTO intelligence_recovery_runs(account_id,outcome,finished_at) VALUES(1,'running',NULL);
UPDATE intelligence_recovery_runs SET outcome='recovered',finished_at=NOW() WHERE account_id=1 AND outcome='running'`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO intelligence_check_runs(group_id,checked_at,duration_ms,status,answer,error,config_snapshot,account_id,paused,protection_eligible,probe_id) VALUES (7,NOW()+INTERVAL '1 second',1000,'degraded','new-live-episode','', '{}'::jsonb,1,true,true,0)`)
	require.NoError(t, err)
	records, err = store.DegradedHistory(context.Background(), 0, 25)
	require.NoError(t, err)
	require.Len(t, records, 3, "a confirmed recovery should allow the next degraded transition to be recorded")
	require.Equal(t, "new-live-episode", records[0].Answer)
	// A manual reset closes the episode too, so a later protected transition is retained.
	_, err = db.Exec(`UPDATE accounts SET extra='{}'::jsonb WHERE id=1`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO intelligence_check_runs(group_id,checked_at,duration_ms,status,answer,error,config_snapshot,account_id,paused,protection_eligible,probe_id) VALUES (7,NOW()+INTERVAL '2 seconds',1000,'degraded','manual-reset-next-episode','', '{}'::jsonb,1,true,true,0)`)
	require.NoError(t, err)
	records, err = store.DegradedHistory(context.Background(), 0, 25)
	require.NoError(t, err)
	require.Len(t, records, 4, "a later protected transition after a manual reset should be recorded")
	require.Equal(t, "manual-reset-next-episode", records[0].Answer)
}

// Run against a disposable PostgreSQL database with INTELLIGENCE_TEST_POSTGRES_DSN.
// A session-local table shadows the real table; no persistent data or paid probes are touched.
func TestIntelligenceSavePostgres(t *testing.T) {
	dsn := os.Getenv("INTELLIGENCE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("INTELLIGENCE_TEST_POSTGRES_DSN is not set")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err = db.ExecContext(ctx, `CREATE TEMP TABLE intelligence_check_configs (
 group_id BIGINT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 1, config JSONB NOT NULL,
 enabled BOOLEAN NOT NULL DEFAULT FALSE, interval_minutes INTEGER NOT NULL,
 timeout_seconds INTEGER NOT NULL, next_run_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 lease_token TEXT, lease_until TIMESTAMPTZ, updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW());
 CREATE TEMP TABLE intelligence_check_model_configs (LIKE intelligence_check_configs INCLUDING DEFAULTS, id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TEMP TABLE groups(id BIGINT PRIMARY KEY,name TEXT,status TEXT,deleted_at TIMESTAMPTZ);INSERT INTO groups VALUES(99,'不降智-测试','active',NULL)`)
	require.NoError(t, err)
	// Exclude public entirely: even an accidental connection change cannot access a real table.
	_, err = db.ExecContext(ctx, `SET search_path = pg_temp`)
	require.NoError(t, err)
	s := SQLStore{DB: db}
	c, err := s.Save(ctx, DefaultConfig(99))
	require.NoError(t, err)
	require.Equal(t, 1, c.Version)
	t.Log("INSERT version=1 interval=10 timeout=900")
	preview, err := s.ScheduleConfig(ctx, c.Key())
	require.NoError(t, err)
	require.Equal(t, c, preview)
	_, err = s.ScheduleConfig(ctx, ProbeKey{GroupID: 99, ProbeID: 7})
	require.ErrorIs(t, err, sql.ErrNoRows)
	_, err = db.ExecContext(ctx, `UPDATE intelligence_check_configs SET lease_token='in-flight', lease_until=NOW()+INTERVAL '15 minutes'`)
	require.NoError(t, err)
	stale := c
	c.IntervalMinutes = 5
	c.TimeoutSeconds = 900
	c.Prompt = "updated prompt"
	c.Expected = []string{"21", "手感"}
	c, err = s.Save(ctx, c)
	require.NoError(t, err)
	require.Equal(t, 2, c.Version)
	var interval, timeout int
	var token string
	var scheduledSeconds float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT interval_minutes,timeout_seconds,lease_token,EXTRACT(EPOCH FROM (next_run_at-NOW())) FROM intelligence_check_configs`).Scan(&interval, &timeout, &token, &scheduledSeconds))
	require.Equal(t, 5, interval)
	require.Equal(t, 900, timeout)
	require.Equal(t, "in-flight", token)
	require.InDelta(t, 300, scheduledSeconds, 5)
	configs, err := s.Configs(ctx)
	require.NoError(t, err)
	require.Equal(t, []Config{c}, configs)
	t.Log("UPDATE version=2 interval=5 timeout=900 next_run=+5min lease=preserved readback=equal")
	_, err = s.Save(ctx, stale)
	require.ErrorIs(t, err, ErrConflict)
	t.Log("STALE version=1 rejected with ErrConflict")
	c.IntervalMinutes = 1440
	c, err = s.Save(ctx, c)
	require.NoError(t, err)
	require.Equal(t, 3, c.Version)
	t.Log("UPDATE version=3 interval=1440 accepted")
}
