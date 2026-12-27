package intelligence

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/stretchr/testify/require"
	"os"
	"testing"
	"time"
)

func detectorModeDB(t *testing.T) *sql.DB {
	t.Helper()
	db := recoveryTestDB(t)
	_, err := db.Exec(`CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT NOT NULL,updated_at TIMESTAMPTZ DEFAULT NOW());
 ALTER TABLE groups ADD COLUMN status TEXT DEFAULT 'active',ADD COLUMN deleted_at TIMESTAMPTZ,ADD COLUMN platform TEXT DEFAULT 'openai';
 UPDATE groups SET name='不降智-'||id;DROP TABLE intelligence_check_runs;`)
	require.NoError(t, err)
	for _, file := range []string{"241_intelligence_checks.sql", "242_intelligence_account_protection.sql", "243_intelligence_account_scope.sql", "256_intelligence_additional_model_checks.sql"} {
		raw, err := os.ReadFile("../../migrations/" + file)
		require.NoError(t, err)
		_, err = db.Exec(string(raw))
		require.NoError(t, err)
	}
	return db
}

func TestDetectorModePostgresSwitchFencingAndOneFailureProtection(t *testing.T) {
	db := detectorModeDB(t)
	ctx := context.Background()
	mode := &SQLDetectorSettings{DB: db}
	initial, err := mode.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, DetectorDubias, initial.Detector)
	protected, recovered := 0, 0
	store := &SQLStore{DB: db, Mode: mode, ProtectionEligible: func(context.Context, Config) (bool, error) { return true, nil }, Protect: func(context.Context, Config, int64) (bool, error) { protected++; return true, nil }, Recover: func(context.Context, int64) error { recovered++; return nil }}
	c := DefaultConfig(79)
	c.Enabled = true
	c.APIKeyID = 42
	c.UpdatedBy = 1
	c.IntervalMinutes = 7
	saved, err := store.Save(ctx, c)
	require.NoError(t, err)
	extra := c
	extra.Model = "gpt-6.1-sol"
	_, err = store.AddModel(ctx, extra)
	require.NoError(t, err)
	old, err := store.Claim(ctx, saved.Key(), true)
	require.NoError(t, err)
	candy, err := mode.Set(ctx, DetectorMode{Detector: DetectorCandy, Version: 0})
	require.NoError(t, err)
	require.Equal(t, 1, candy.Version)
	_, err = mode.Set(ctx, DetectorMode{Detector: DetectorDubias, Version: 0})
	require.ErrorIs(t, err, ErrConflict)
	_, err = store.Save(ctx, saved)
	require.ErrorIs(t, err, ErrConflict, "stale form cannot overwrite global switch")
	_, err = store.Claim(ctx, saved.Key(), true)
	require.ErrorIs(t, err, ErrConflict, "switch cannot revoke a paid in-flight lease")
	configs, err := store.Configs(ctx)
	require.NoError(t, err)
	require.Len(t, configs, 2)
	for _, actual := range configs {
		require.Equal(t, DetectorCandy, actual.Detector)
		require.Equal(t, CandyPrompt, actual.Prompt)
		require.Equal(t, 7, actual.IntervalMinutes)
		require.Equal(t, int64(42), actual.APIKeyID)
	}
	stale := Record{GroupID: 79, AccountID: 1, Status: "degraded", CheckedAt: time.Now(), Answer: "old"}
	require.NoError(t, store.Finish(ctx, old, stale))
	require.Zero(t, protected)
	claim, err := store.Claim(ctx, saved.Key(), true)
	require.NoError(t, err)
	wrong := RunSelectedDetection(ctx, claim.Config, func(_ context.Context, _ Config, r *Record) (string, error) { r.AccountID = 1; return "29", nil }, nil, nil)
	require.NoError(t, store.Finish(ctx, claim, wrong))
	require.Equal(t, 1, protected, "one failed question immediately protects at threshold one")
	lines, err := store.Timelines(ctx, configs, time.Now().Add(-time.Hour), 60)
	require.NoError(t, err)
	require.Len(t, lines[saved.Key()], 1)
	rows, err := store.History(ctx, saved.Key(), time.Now().Add(-time.Hour), 0, 25)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, DetectorDubias, rows[1].Config.Detector)
	require.NotNil(t, rows[0].Candy)
	outstanding, err := store.Claim(ctx, saved.Key(), true)
	require.NoError(t, err)
	next, err := mode.Set(ctx, DetectorMode{Detector: DetectorDubias, Version: 1})
	require.NoError(t, err)
	require.Equal(t, 2, next.Version)
	require.NoError(t, store.Finish(ctx, outstanding, Record{GroupID: 79, AccountID: 1, Status: "normal", CheckedAt: time.Now()}))
	require.Zero(t, recovered, "late old-mode normal must not recover")
	again, err := mode.Set(ctx, DetectorMode{Detector: DetectorCandy, Version: 2})
	require.NoError(t, err)
	require.Equal(t, 3, again.Version)
	configs, err = store.Configs(ctx)
	require.NoError(t, err)
	lines, err = store.Timelines(ctx, configs, time.Now().Add(-time.Hour), 60)
	require.NoError(t, err)
	require.Empty(t, lines, "prior epoch cannot be relabeled as fresh candy results")
}

func TestDetectorModeRecoveryUsesCurrentModeAndRejectsLateNormal(t *testing.T) {
	db := detectorModeDB(t)
	ctx := context.Background()
	mode := &SQLDetectorSettings{DB: db}
	original := DefaultConfig(79)
	original.Model = "gpt-6.1-sol"
	original.APIKeyID = 42
	original.UpdatedBy = 1
	raw, err := json.Marshal(original)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{intelligence_recovery_config}',$1::jsonb) WHERE id=1`, string(raw))
	require.NoError(t, err)
	_, err = mode.Set(ctx, DetectorMode{Detector: DetectorCandy})
	require.NoError(t, err)
	recovered := 0
	store := &SQLRecoveryStore{DB: db, Mode: mode, Recover: func(context.Context, int64) error { recovered++; return nil }}
	require.NoError(t, store.Sync(ctx))
	advanceRecoveryDue(t, db)
	claim, err := store.ClaimRecovery(ctx, DefaultConfig(5))
	require.NoError(t, err)
	require.Equal(t, DetectorCandy, claim.Config.Detector)
	require.Equal(t, original.Model, claim.Config.Model)
	require.Equal(t, int64(42), claim.Config.APIKeyID)
	_, err = mode.Set(ctx, DetectorMode{Detector: DetectorDubias, Version: 1})
	require.NoError(t, err)
	require.NoError(t, store.FinishRecovery(ctx, claim, Record{Status: "normal"}))
	require.Zero(t, recovered)
	var status string
	require.NoError(t, db.QueryRow(`SELECT outcome FROM intelligence_recovery_runs WHERE lease_token=$1`, claim.Token).Scan(&status))
	require.Equal(t, "superseded", status)
	next, err := store.ClaimRecovery(ctx, DefaultConfig(5))
	require.NoError(t, err)
	require.Equal(t, DetectorDubias, next.Config.Detector)
	require.Equal(t, 2, next.Config.DetectorVersion)
}
