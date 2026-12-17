package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestStatelessSchedulerMetadataKeepsFollowingChoice(t *testing.T) {
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformAnthropic, service.PlatformGemini, service.PlatformGrok, service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepseek, service.PlatformMiniMax} {
		a := service.Account{ID: 1, Platform: platform, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"old": "old", "alias": "target"}}, Extra: map[string]any{service.UpstreamModelSyncEnabledKey: true}}
		meta := buildSchedulerMetadataAccount(a)
		require.Equal(t, platform != service.PlatformOpenAI, meta.IsModelSupported("unlisted-new-model"), platform)
		require.Equal(t, "target", meta.GetMappedModel("alias"))
		a.Extra[service.UpstreamModelSyncEnabledKey] = false
		meta = buildSchedulerMetadataAccount(a)
		require.False(t, meta.IsModelSupported("unlisted-new-model"), platform)
	}
}

func TestStatelessModelFollowingPostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_MODEL_SYNC_TEST_DSN")
	if dsn == "" {
		t.Skip("requires a disposable local PostgreSQL database")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var name string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name))
	require.True(t, strings.HasPrefix(name, "sub2api_model_sync_test"))
	require.NoError(t, ApplyMigrations(ctx, db))
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	repo := newAccountRepositoryWithSQL(client, db, nil)
	create := func(enabled bool) *service.Account {
		row, err := client.Account.Create().SetName(t.Name()).SetPlatform(service.PlatformAnthropic).SetType(service.AccountTypeAPIKey).
			SetCredentials(map[string]any{"api_key": "fixture-key", "base_url": "https://supplier.invalid", "model_mapping": map[string]any{"old": "old", "alias": "target"}}).
			SetExtra(map[string]any{service.UpstreamModelSyncEnabledKey: enabled, service.UpstreamModelSyncSnapshotKey: map[string]any{"status": "ok"}, "allowed_models": []string{"old"}, "quota_used": 123.0}).
			SetRateMultiplier(0.4).SetConcurrency(7).SetPriority(2).SetStatus(service.StatusActive).SetSchedulable(false).Save(ctx)
		require.NoError(t, err)
		a, err := repo.GetByID(ctx, row.ID)
		require.NoError(t, err)
		return a
	}
	assertClean := func(a *service.Account) {
		require.Equal(t, map[string]any{"alias": "target"}, a.Credentials["model_mapping"])
		require.NotContains(t, a.Extra, service.UpstreamModelSyncSnapshotKey)
		require.NotContains(t, a.Extra, "allowed_models")
		require.Equal(t, "fixture-key", a.Credentials["api_key"])
		require.Equal(t, 123.0, a.Extra["quota_used"])
		require.Equal(t, 0.4, *a.RateMultiplier)
		require.Equal(t, 7, a.Concurrency)
		require.False(t, a.Schedulable)
	}
	t.Run("toggle atomically clears generated IDs and keeps aliases and business settings", func(t *testing.T) {
		a := create(false)
		require.NoError(t, repo.SetAutomaticModelSyncEnabled(ctx, a.ID, true))
		got, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		assertClean(got)
		require.True(t, got.IsModelSupported("not-in-directory"))
		require.NoError(t, repo.SetAutomaticModelSyncEnabled(ctx, a.ID, false))
		got, err = repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.False(t, got.IsModelSupported("not-in-directory"))
	})
	t.Run("clear models saves an actual empty map instead of restoring stale IDs", func(t *testing.T) {
		a := create(true)
		delete(a.Credentials, "model_mapping")
		require.NoError(t, repo.Update(ctx, a))
		got, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.NotContains(t, got.Credentials, "model_mapping")
		require.NotContains(t, got.Extra, service.UpstreamModelSyncSnapshotKey)
		require.True(t, got.IsModelSupported("not-in-directory"))
	})
	t.Run("forward migration cleans live accounts and preserves manual opt outs", func(t *testing.T) {
		live, manual := create(true), create(false)
		migration, err := os.ReadFile("../../migrations/266_stateless_live_model_following.sql")
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, string(migration))
		require.NoError(t, err)
		got, err := repo.GetByID(ctx, live.ID)
		require.NoError(t, err)
		assertClean(got)
		other, err := repo.GetByID(ctx, manual.ID)
		require.NoError(t, err)
		require.Equal(t, manual.Credentials, other.Credentials)
		require.Equal(t, manual.Extra, other.Extra)
		var before, after int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM scheduler_outbox WHERE account_id=$1", live.ID).Scan(&before))
		_, err = db.ExecContext(ctx, string(migration))
		require.NoError(t, err)
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM scheduler_outbox WHERE account_id=$1", live.ID).Scan(&after))
		require.Equal(t, before, after, "cleanup must be idempotent")
	})
}
