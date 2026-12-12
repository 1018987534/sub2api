package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

var visibilityConfigColumns = []string{"version", "enabled", "refresh_interval_seconds", "show_stability", "platforms", "group_ids", "ignored_error_categories", "health_thresholds", "updated_at", "updated_by"}

func visibilityConfigRow(show bool) *sqlmock.Rows {
	return sqlmock.NewRows(visibilityConfigColumns).AddRow(3, true, 60, show, []byte("[]"), "{}", "{}", []byte("{}"), time.Now(), nil)
}

func TestChannelMonitorV2VisibilityConfigSQL(t *testing.T) {
	for _, setting := range []string{"legacy", "shown", "hidden"} {
		t.Run(setting, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			repo := NewChannelMonitorV2Repository(db)
			var cfg service.ChannelMonitorV2Config
			require.NoError(t, json.Unmarshal([]byte("{\"version\":2,\"enabled\":true,\"refresh_interval_seconds\":60,\"platforms\":[],\"group_ids\":[]}"), &cfg))
			var arg any
			if setting != "legacy" {
				arg = setting == "shown"
				raw, err := json.Marshal(map[string]any{"show_stability": arg})
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(raw, &cfg))
			}
			// A missing legacy field preserves an already-hidden value in SQL.
			mock.ExpectQuery("UPDATE channel_monitor_v2_config[\\s\\S]*show_stability = COALESCE\\(\\$9, show_stability\\)").
				WithArgs(true, 60, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), nil, 2, arg).
				WillReturnRows(visibilityConfigRow(setting == "shown"))
			saved, err := repo.UpdateConfig(context.Background(), cfg, 2)
			require.NoError(t, err)
			mock.ExpectQuery("SELECT version, enabled, refresh_interval_seconds, show_stability").WillReturnRows(visibilityConfigRow(setting == "shown"))
			reloaded, err := NewChannelMonitorV2Repository(db).GetConfig(context.Background())
			require.NoError(t, err)
			for _, value := range []*service.ChannelMonitorV2Config{saved, reloaded} {
				raw, err := json.Marshal(value)
				require.NoError(t, err)
				var body map[string]any
				require.NoError(t, json.Unmarshal(raw, &body))
				require.Equal(t, setting == "shown", body["show_stability"])
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestChannelMonitorV2VisibilityPostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("CHANNEL_MONITOR_VISIBILITY_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated local PostgreSQL DSN not provided")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE SCHEMA visibility_fixture; SET search_path TO visibility_fixture; CREATE TABLE channel_monitor_v2_config (id integer PRIMARY KEY, version integer NOT NULL DEFAULT 1, enabled boolean NOT NULL DEFAULT true, refresh_interval_seconds integer NOT NULL DEFAULT 60, platforms jsonb NOT NULL DEFAULT '[]', group_ids bigint[] NOT NULL DEFAULT '{}', ignored_error_categories text[] NOT NULL DEFAULT '{}', health_thresholds jsonb NOT NULL DEFAULT '{}', updated_at timestamptz NOT NULL DEFAULT NOW(), updated_by bigint); INSERT INTO channel_monitor_v2_config (id) VALUES (1)")
	require.NoError(t, err)
	defer func() { _, err := db.Exec("DROP SCHEMA visibility_fixture CASCADE"); require.NoError(t, err) }()
	migration, err := os.ReadFile("../../migrations/267_channel_monitor_v2_stability_visibility.sql")
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	repo := NewChannelMonitorV2Repository(db)
	cfg, err := repo.GetConfig(context.Background())
	require.NoError(t, err)
	assertVisible := func(value *service.ChannelMonitorV2Config, visible bool) {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(raw, &body))
		require.Equal(t, visible, body["show_stability"])
	}
	assertVisible(cfg, true) // Existing configurations retain their visible default.
	for _, visible := range []bool{false, true} {
		raw, err := json.Marshal(map[string]any{"show_stability": visible})
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, cfg))
		saved, err := repo.UpdateConfig(context.Background(), *cfg, cfg.Version)
		require.NoError(t, err)
		assertVisible(saved, visible)
		_, err = db.Exec(string(migration))
		require.NoError(t, err) // Re-running the additive migration must not reset a choice.
		reloaded, err := NewChannelMonitorV2Repository(db).GetConfig(context.Background())
		require.NoError(t, err)
		assertVisible(reloaded, visible)
		_, err = repo.UpdateConfig(context.Background(), *cfg, cfg.Version)
		require.ErrorIs(t, err, service.ErrChannelMonitorV2ConfigConflict)
		cfg = reloaded
	}
	// An old administrator client may save unrelated config without this field.
	require.NoError(t, json.Unmarshal([]byte("{\"show_stability\":false}"), cfg))
	saved, err := repo.UpdateConfig(context.Background(), *cfg, cfg.Version)
	require.NoError(t, err)
	raw, err := json.Marshal(saved)
	require.NoError(t, err)
	var legacyFields map[string]any
	require.NoError(t, json.Unmarshal(raw, &legacyFields))
	delete(legacyFields, "show_stability")
	raw, err = json.Marshal(legacyFields)
	require.NoError(t, err)
	var legacy service.ChannelMonitorV2Config
	require.NoError(t, json.Unmarshal(raw, &legacy))
	preserved, err := repo.UpdateConfig(context.Background(), legacy, legacy.Version)
	require.NoError(t, err)
	assertVisible(preserved, false)
	t.Log("POSTGRES: default=true; saved=false->true; cross-instance reload=equal; stale version=conflict; legacy field omitted=preserved; repeated migration=preserved")
}
