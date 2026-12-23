package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type scheduledCatalogTransport struct{ service.HTTPUpstream }

func (scheduledCatalogTransport) DoWithTLS(_ *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{\"data\":[{\"id\":\"grok-4.7\"}]}"))}, nil
}

// An explicitly supplied disposable local database keeps this acceptance test
// runnable without Docker. Never point it at an application database.
func TestAccountModelSyncPostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_MODEL_SYNC_TEST_DSN")
	if dsn == "" {
		t.Skip("set SUB2API_MODEL_SYNC_TEST_DSN to a disposable local PostgreSQL database")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var name string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name))
	require.True(t, strings.HasPrefix(name, "sub2api_model_sync_test"), "disposable test database name required")
	require.NoError(t, ApplyMigrations(ctx, db))
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	repo := newAccountRepositoryWithSQL(client, db, nil)
	create := func(extra map[string]any) *service.Account {
		row, err := client.Account.Create().SetName(t.Name()).SetPlatform(service.PlatformDeepseek).SetType(service.AccountTypeAPIKey).
			SetCredentials(map[string]any{"api_key": "fixture", "base_url": "https://supplier.invalid/v1", "model_mapping": map[string]any{"old": "old"}}).
			SetExtra(extra).SetRateMultiplier(0.06).SetConcurrency(3).SetPriority(2).SetStatus(service.StatusActive).SetSchedulable(false).Save(ctx)
		require.NoError(t, err)
		account, err := repo.GetByID(ctx, row.ID)
		require.NoError(t, err)
		return account
	}
	countEvents := func(id int64) int {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1", id).Scan(&count))
		return count
	}
	next := &service.UpstreamModelSyncSnapshot{Status: "ok", LastAttemptAt: time.Now().UTC(), NextSyncAt: time.Now().Add(30 * time.Minute).UTC(), ModelCount: 1}

	t.Run("live mode clears a stale editor catalog and preserves business configuration", func(t *testing.T) {
		stale := create(map[string]any{"manual_supplier_id": "7", "quota_used": 123.0})
		applied, err := repo.ApplyModelSync(ctx, stale, map[string]string{"new": "new"}, next)
		require.NoError(t, err)
		require.True(t, applied)
		require.Equal(t, 1, countEvents(stale.ID))
		current, err := repo.GetByID(ctx, stale.ID)
		require.NoError(t, err)
		require.Equal(t, "fixture", current.Credentials["api_key"])
		require.Equal(t, 123.0, current.Extra["quota_used"])
		require.Equal(t, 0.06, *current.RateMultiplier)
		require.False(t, current.Schedulable)
		require.Equal(t, 3, current.Concurrency)
		stale.Name = "edited after sync"
		require.NoError(t, repo.Update(ctx, stale))
		current, err = repo.GetByID(ctx, stale.ID)
		require.NoError(t, err)
		require.NotContains(t, current.Credentials, "model_mapping")
		require.Equal(t, "7", current.Extra["manual_supplier_id"])
		require.NotContains(t, current.Extra, service.UpstreamModelSyncSnapshotKey)
		require.Equal(t, "edited after sync", current.Name)
		// A snapshot from before the first sync must not overwrite its result.
		applied, err = repo.ApplyModelSync(ctx, &service.Account{ID: stale.ID, Platform: service.PlatformDeepseek, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "base_url": "https://supplier.invalid/v1", "model_mapping": map[string]any{"old": "old"}}, Extra: map[string]any{"manual_supplier_id": "7"}}, map[string]string{"stale": "stale"}, next)
		require.NoError(t, err)
		require.False(t, applied)
	})

	t.Run("concurrent identity settings and unlink reject network results", func(t *testing.T) {
		for _, mutation := range []string{
			`credentials=jsonb_set(credentials,'{base_url}','"https://changed.invalid"'::jsonb)`,
			`credentials=jsonb_set(credentials,'{api_key}','"rotated-fixture"'::jsonb)`,
			`credentials=jsonb_set(credentials,'{model_mapping}','{"manual":"manual"}'::jsonb)`,
			`extra=extra||'{"upstream_model_sync_enabled":false}'::jsonb`,
			`extra=extra-'manual_supplier_id'`,
			`extra=extra||'{"upstream_model_sync":{"status":"newer"}}'::jsonb`,
			`type='oauth'`,
			`platform='openai'`,
			`deleted_at=NOW()`,
		} {
			account := create(map[string]any{"manual_supplier_id": "7"})
			_, err := db.ExecContext(ctx, "UPDATE accounts SET "+mutation+" WHERE id=$1", account.ID)
			require.NoError(t, err)
			applied, err := repo.ApplyModelSync(ctx, account, map[string]string{"from-stale-request": "from-stale-request"}, next)
			require.NoError(t, err)
			require.False(t, applied, mutation)
			require.Zero(t, countEvents(account.ID))
		}
	})

	t.Run("failed directory refresh keeps credentials and invalidates automatic account metadata", func(t *testing.T) {
		a := create(map[string]any{"manual_supplier_id": "7", "unrelated": "keep"})
		failed := &service.UpstreamModelSyncSnapshot{Status: "failed", NextSyncAt: time.Now().Add(30 * time.Minute).UTC()}
		applied, err := repo.ApplyModelSync(ctx, a, nil, failed)
		require.NoError(t, err)
		require.True(t, applied)
		current, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.Equal(t, map[string]any{"old": "old"}, current.Credentials["model_mapping"])
		require.Equal(t, "keep", current.Extra["unrelated"])
		require.Equal(t, 1, countEvents(a.ID))
	})

	t.Run("outbox failure rolls the whitelist back", func(t *testing.T) {
		a := create(map[string]any{"manual_supplier_id": "7"})
		_, err := db.ExecContext(ctx, "ALTER TABLE scheduler_outbox ADD CONSTRAINT model_sync_reject_event CHECK (account_id<>"+strconvModelSyncID(a.ID)+")")
		require.NoError(t, err)
		defer func() {
			_, _ = db.ExecContext(ctx, "ALTER TABLE scheduler_outbox DROP CONSTRAINT model_sync_reject_event")
		}()
		applied, err := repo.ApplyModelSync(ctx, a, map[string]string{"new": "new"}, next)
		require.Error(t, err)
		require.False(t, applied)
		current, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.Equal(t, map[string]any{"old": "old"}, current.Credentials["model_mapping"])
		require.NotContains(t, current.Extra, service.UpstreamModelSyncSnapshotKey)
	})

	t.Run("due scan honors defaults overrides and batch bound", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `UPDATE accounts SET extra=extra||'{"upstream_model_sync_enabled":false}'::jsonb`)
		require.NoError(t, err)
		expected := map[int64]bool{}
		platforms := []string{"openai", "anthropic", "gemini", "grok", "kimi", "zhipu", "deepseek", "minimax"}
		for i := range 21 {
			a := create(map[string]any{"manual_supplier_id": "7"})
			_, err := db.ExecContext(ctx, "UPDATE accounts SET platform=$2 WHERE id=$1", a.ID, platforms[i%len(platforms)])
			require.NoError(t, err)
			expected[a.ID] = true
		}
		disabled := create(map[string]any{"manual_supplier_id": "7", service.UpstreamModelSyncEnabledKey: false})
		require.False(t, service.AutomaticModelSyncEnabled(disabled))
		create(map[string]any{})
		ids, err := repo.ListDueModelSyncAccounts(ctx, time.Now().UTC(), 1000)
		require.NoError(t, err)
		require.Len(t, ids, 20)
		for _, id := range ids {
			require.True(t, expected[id])
			delete(expected, id)
		}
		require.Len(t, expected, 1)
	})

	t.Run("all platforms persist and publish bound directories without overwriting aliases", func(t *testing.T) {
		svc := service.NewAccountTestService(repo, nil, nil, nil, nil, scheduledCatalogTransport{}, &config.Config{}, nil)
		syncer := service.NewAccountModelSyncService(repo, svc)
		defer syncer.Stop()
		for _, platform := range []string{"openai", "anthropic", "gemini", "grok", "kimi", "zhipu", "deepseek", "minimax"} {
			t.Run(platform, func(t *testing.T) {
				a := create(map[string]any{service.UpstreamModelSyncEnabledKey: true, "anthropic_apikey_auth_scheme": "authorization_bearer"})
				_, err := db.ExecContext(ctx, "UPDATE accounts SET platform=$2, credentials=credentials||'{\"model_mapping\":{\"alias\":\"grok-4.7\"},\"api_protocol\":\"adaptive\",\"api_base_urls\":{\"responses\":\"https://responses.invalid\"}}'::jsonb WHERE id=$1", a.ID, platform)
				require.NoError(t, err)
				a, err = repo.GetByID(ctx, a.ID)
				require.NoError(t, err)
				require.False(t, a.IsModelSupported("alias"))
				_, err = syncer.Sync(ctx, a.ID, true)
				require.NoError(t, err)
				require.Equal(t, 1, countEvents(a.ID))
				a.Name = "after sync"
				require.NoError(t, repo.Update(ctx, a))
				full, err := repo.GetByID(ctx, a.ID)
				require.NoError(t, err)
				require.True(t, full.IsModelSupported("alias"))
				require.False(t, full.IsModelSupported("not-listed"))
				_, payload, err := marshalSchedulerCacheAccount(*full)
				require.NoError(t, err)
				var projected service.Account
				require.NoError(t, json.Unmarshal(payload, &projected))
				require.True(t, projected.IsModelSupported("grok-4.7"))
				require.True(t, projected.IsModelSupported("alias"))
				require.False(t, projected.IsModelSupported("not-listed"))
				full.Credentials["api_key"] = "rotated"
				require.NoError(t, repo.Update(ctx, full))
				rotated, err := repo.GetByID(ctx, a.ID)
				require.NoError(t, err)
				require.False(t, rotated.IsModelSupported("alias"))
				require.NotContains(t, rotated.Extra, service.UpstreamModelSyncSnapshotKey)
			})
		}
	})

	t.Run("scheduled GPT directory survives stale editors and reaches scheduler metadata", func(t *testing.T) {
		a := create(map[string]any{service.UpstreamModelSyncEnabledKey: true})
		_, err := db.ExecContext(ctx, "UPDATE accounts SET platform='openai' WHERE id=$1", a.ID)
		require.NoError(t, err)
		a, err = repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		identity, _ := json.Marshal([]any{a.ID, a.Platform, a.GetOpenAIProtocolAPIKey(), a.GetOpenAIFormatBaseURL(), a.ProxyID, a.Credentials["header_override_enabled"], a.Credentials["header_overrides"]})
		digest := sha256.Sum256(identity)
		now := time.Now().UTC()
		snapshot := &service.UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now, NextSyncAt: now.Add(5 * time.Minute), ModelCount: 1, ScheduledCatalog: &service.OpenAIInferenceCatalog{Binding: hex.EncodeToString(digest[:]), Models: []string{"gpt-6.1-sol"}}}
		applied, err := repo.ApplyModelSync(ctx, a, nil, snapshot)
		require.NoError(t, err)
		require.True(t, applied)
		require.Equal(t, 1, countEvents(a.ID), "a directory-only update must invalidate scheduling")
		a.Name = "stale editor after scheduled sync"
		require.NoError(t, repo.Update(ctx, a))
		current, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.True(t, current.IsModelSupported("gpt-6.1-sol"))
		require.False(t, current.IsModelSupported("gpt-6-luna"))
		proxyID := int64(42)
		projectionInput := *current
		projectionInput.ProxyID = &proxyID
		require.Equal(t, &proxyID, buildSchedulerMetadataAccount(projectionInput).ProxyID)
		_, payload, err := marshalSchedulerCacheAccount(*current)
		require.NoError(t, err)
		var projected service.Account
		require.NoError(t, json.Unmarshal(payload, &projected))
		require.True(t, projected.IsModelSupported("gpt-6.1-sol"))
		require.False(t, projected.IsModelSupported("gpt-6-luna"))
		failed := *snapshot
		failed.Status = "failed"
		applied, err = repo.ApplyModelSync(ctx, current, nil, &failed)
		require.NoError(t, err)
		require.True(t, applied)
		retained, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.True(t, retained.IsModelSupported("gpt-6.1-sol"))
	})
}

func strconvModelSyncID(id int64) string { return strconv.FormatInt(id, 10) }
