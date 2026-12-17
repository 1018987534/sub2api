package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/stretchr/testify/require"
)

func TestAccountErrorNotificationPostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_ACCOUNT_ERROR_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable local PostgreSQL required")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var database string
	require.NoError(t, db.QueryRow("SELECT current_database()").Scan(&database))
	require.True(t, strings.HasPrefix(database, "sub2api_account_error_test"))
	require.NoError(t, ApplyMigrations(ctx, db))
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	repo := &accountErrorNotificationRepository{db: db}
	create := func(status string) int64 {
		a, err := client.Account.Create().SetName("mail-test").SetPlatform("openai").SetType("apikey").SetCredentials(map[string]any{}).SetStatus(status).Save(ctx)
		require.NoError(t, err)
		return a.ID
	}
	exec := func(query string, args ...any) {
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	count := func(id int64) int {
		var n int
		require.NoError(t, db.QueryRow("SELECT count(*) FROM account_error_notifications WHERE account_id=$1", id).Scan(&n))
		return n
	}
	configure := func(raw string) {
		exec("INSERT INTO settings (key,value,updated_at) VALUES ('ops_email_notification_config',$1,NOW()) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value", raw)
	}
	a := create("active")
	exec("UPDATE accounts SET status='error' WHERE id=$1", a)
	require.Zero(t, count(a))
	configure(`{"account_error":{"enabled":true,"recipients":["OWNER@example.com","owner@example.com","invalid"]}}`)
	require.Zero(t, count(a), "no historical replay")
	exec("UPDATE accounts SET status='error' WHERE id=$1", a)
	require.Zero(t, count(a), "persistent error does not send")
	exec("UPDATE accounts SET status='active' WHERE id=$1", a)
	exec("UPDATE accounts SET status='error' WHERE id=$1", a)
	require.Equal(t, 1, count(a))
	exec("UPDATE accounts SET status='active' WHERE id=$1", a)
	exec("UPDATE accounts SET status='error' WHERE id=$1", a)
	require.Equal(t, 2, count(a), "recovery re-arms")
	for _, status := range []string{"disabled", "error"} {
		id := create(status)
		exec("UPDATE accounts SET status='error' WHERE id=$1", id)
		require.Zero(t, count(id))
	}
	deleted := create("active")
	exec("UPDATE accounts SET deleted_at=NOW(),status='error' WHERE id=$1", deleted)
	require.Zero(t, count(deleted))
	rolled := create("active")
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.Exec("UPDATE accounts SET status='error' WHERE id=$1", rolled)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.Zero(t, count(rolled))
	concurrent := create("active")
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := db.Exec("UPDATE accounts SET status='error' WHERE id=$1", concurrent)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, 1, count(concurrent))
	for _, config := range []string{`{"account_error":{"enabled":false,"recipients":["owner@example.com"]}}`, "not json", `{"account_error":{"enabled":true,"recipients":{}}}`} {
		configure(config)
		id := create("active")
		exec("UPDATE accounts SET status='error' WHERE id=$1", id)
		require.Zero(t, count(id))
	}
	first, err := repo.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.Equal(t, "owner@example.com", first.Recipient)
	second, err := repo.Claim(ctx)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	require.NoError(t, repo.Complete(ctx, second, "sent"))
	require.Error(t, repo.Complete(ctx, second, "sent"))
	require.NoError(t, repo.Retry(ctx, first, time.Hour))
	third, err := repo.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, third)
	require.NoError(t, repo.Complete(ctx, third, "cancelled"))
	none, err := repo.Claim(ctx)
	require.NoError(t, err)
	require.Nil(t, none)
	exec("UPDATE account_error_notifications SET available_at=NOW()-INTERVAL '1 second' WHERE id=$1", first.ID)
	restarted := &accountErrorNotificationRepository{db: db}
	again, err := restarted.Claim(ctx)
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID)
	require.Equal(t, 2, again.Attempts)
	require.Error(t, repo.Complete(ctx, first, "sent"), "stale worker cannot acknowledge")
	exec("UPDATE account_error_notifications SET lease_until=NOW()-INTERVAL '1 second' WHERE id=$1", again.ID)
	reclaimed, err := repo.Claim(ctx)
	require.NoError(t, err)
	require.Equal(t, again.ID, reclaimed.ID)
	require.Equal(t, 3, reclaimed.Attempts)
	require.NoError(t, repo.Complete(ctx, reclaimed, "sent"))
	exec("UPDATE account_error_notifications SET completed_at=NOW()-INTERVAL '31 days'")
	require.NoError(t, repo.PurgeCompleted(ctx))
	require.Zero(t, count(a))
}
