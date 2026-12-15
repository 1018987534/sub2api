package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Repository-only fixture supplies a completed probe observation. Real HTTP
// transport/parsing behavior is exercised in the service probe suite.
func autoDisableRound(ctx context.Context, r *groupRepository, id int64) ([]int64, error) {
	checks, err := r.ClaimAutoDisableChecks(ctx, id)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, c := range checks {
		b := service.GroupHasUsableAccount(c.Group, c.Accounts)
		changed, err := r.RecordAutoDisableCheck(ctx, c, &b)
		if err != nil {
			return nil, err
		}
		ids = append(ids, changed...)
	}
	return ids, nil
}
func TestGroupAutoDisablePostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_GROUP_AUTO_RATE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable local PostgreSQL required")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var database string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&database))
	require.True(t, strings.HasPrefix(database, "sub2api_group_auto_rate_test"))
	require.NoError(t, ApplyMigrations(ctx, db))
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	repo := newGroupRepositoryWithSQL(client, db)
	seq := 0
	create := func(enabled bool) *service.Group {
		seq++
		g := &service.Group{Name: fmt.Sprintf("disable-%d-%d", os.Getpid(), seq), Platform: service.PlatformDeepseek, RateMultiplier: 1, Status: service.StatusActive, AutoDisableEnabled: enabled}
		require.NoError(t, repo.Create(ctx, g))
		return g
	}
	bind := func(g *service.Group) *dbent.Account {
		a, err := client.Account.Create().SetName(g.Name).SetPlatform(g.Platform).SetType(service.AccountTypeAPIKey).SetCredentials(map[string]any{}).SetStatus(service.StatusActive).SetSchedulable(true).Save(ctx)
		require.NoError(t, err)
		_, err = client.AccountGroup.Create().SetGroupID(g.ID).SetAccountID(a.ID).Save(ctx)
		require.NoError(t, err)
		return a
	}
	read := func(g *service.Group) *service.Group {
		current, err := repo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		return current
	}
	confirm := func(g *service.Group) ([]int64, error) {
		var ids []int64
		for i := 0; i < 3; i++ {
			_, err := db.ExecContext(ctx, "UPDATE groups SET auto_disable_next_check_at=NULL WHERE id=$1", g.ID)
			if err != nil {
				return nil, err
			}
			ids, err = autoDisableRound(ctx, repo, g.ID)
			if err != nil {
				return nil, err
			}
		}
		return ids, nil
	}

	t.Run("default off and independent of automatic rates", func(t *testing.T) {
		g := create(false)
		g.AutoRateEnabled = true
		require.NoError(t, repo.Update(ctx, g))
		require.False(t, read(g).AutoDisableEnabled)
		ids, err := confirm(g)
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, service.StatusActive, read(g).Status)
	})
	t.Run("empty stops and recovered account never re-enables", func(t *testing.T) {
		g := create(true)
		ids, err := confirm(g)
		require.NoError(t, err)
		require.Equal(t, []int64{g.ID}, ids)
		require.Equal(t, "inactive", read(g).Status)
		bind(g)
		ids, err = confirm(g)
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, "inactive", read(g).Status)
	})
	t.Run("one healthy account keeps group enabled", func(t *testing.T) {
		g := create(true)
		bad := bind(g)
		bind(g)
		require.NoError(t, client.Account.UpdateOne(bad).SetStatus(service.StatusError).Exec(ctx))
		ids, err := confirm(g)
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, service.StatusActive, read(g).Status)
	})
	for _, state := range []string{"disabled", "error", "scheduling_off", "expired", "rate_limited", "overloaded", "cooldown", "quota", "deleted", "wrong_platform"} {
		t.Run(state, func(t *testing.T) {
			g := create(true)
			a := bind(g)
			update := client.Account.UpdateOne(a)
			switch state {
			case "disabled":
				update.SetStatus(service.StatusDisabled)
			case "error":
				update.SetStatus(service.StatusError)
			case "scheduling_off":
				update.SetSchedulable(false)
			case "expired":
				update.SetAutoPauseOnExpired(true).SetExpiresAt(time.Now().Add(-time.Hour))
			case "rate_limited":
				update.SetRateLimitResetAt(time.Now().Add(time.Hour))
			case "overloaded":
				update.SetOverloadUntil(time.Now().Add(time.Hour))
			case "cooldown":
				update.SetTempUnschedulableUntil(time.Now().Add(time.Hour))
			case "quota":
				update.SetExtra(map[string]any{"quota_limit": 1.0, "quota_used": 1.0})
			case "deleted":
				update.SetDeletedAt(time.Now())
			case "wrong_platform":
				update.SetPlatform(service.PlatformOpenAI)
			}
			require.NoError(t, update.Exec(ctx))
			ids, err := confirm(g)
			require.NoError(t, err)
			require.Equal(t, []int64{g.ID}, ids)
			require.Equal(t, "inactive", read(g).Status)
		})
	}
	t.Run("durable cache and scheduler events commit with disable", func(t *testing.T) {
		g := create(true)
		u, err := client.User.Create().SetEmail(fmt.Sprintf("disable-%d@example.invalid", g.ID)).SetPasswordHash("fixture").Save(ctx)
		require.NoError(t, err)
		key := fmt.Sprintf("fixture-disable-%d", g.ID)
		_, err = client.APIKey.Create().SetName("fixture").SetUserID(u.ID).SetGroupID(g.ID).SetKey(key).Save(ctx)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "DELETE FROM scheduler_outbox WHERE group_id=$1", g.ID)
		require.NoError(t, err)
		_, err = confirm(g)
		require.NoError(t, err)
		var authEvents, schedulerEvents int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM auth_cache_invalidation_outbox WHERE cache_key=encode(sha256(convert_to($1,'UTF8')),'hex')", key).Scan(&authEvents))
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM scheduler_outbox WHERE group_id=$1", g.ID).Scan(&schedulerEvents))
		require.Positive(t, authEvents)
		require.Equal(t, 1, schedulerEvents)
	})
	t.Run("composite and already inactive are not changed", func(t *testing.T) {
		g := create(true)
		g.Platform = service.PlatformComposite
		require.NoError(t, repo.Update(ctx, g))
		ids, err := confirm(g)
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, service.StatusActive, read(g).Status)
	})
	t.Run("two hour cadence rapid confirmation reset and durable schedule", func(t *testing.T) {
		g := create(true)
		ids, err := autoDisableRound(ctx, repo, g.ID)
		require.NoError(t, err)
		require.Empty(t, ids)
		current, err := client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Equal(t, 1, current.AutoDisableFailureCount)
		require.Equal(t, service.StatusActive, current.Status)
		require.NotNil(t, current.AutoDisableNextCheckAt)
		require.InDelta(t, 10, time.Until(*current.AutoDisableNextCheckAt).Seconds(), 1)
		_, err = autoDisableRound(ctx, repo, g.ID)
		require.NoError(t, err)
		current, err = client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Equal(t, 1, current.AutoDisableFailureCount, "not due yet must not count as another failure")
		bind(g)
		_, err = db.ExecContext(ctx, "UPDATE groups SET auto_disable_next_check_at=NULL WHERE id=$1", g.ID)
		require.NoError(t, err)
		_, err = autoDisableRound(ctx, repo, g.ID)
		require.NoError(t, err)
		current, err = client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Zero(t, current.AutoDisableFailureCount)
		require.NotNil(t, current.AutoDisableNextCheckAt)
		require.InDelta(t, 7200, time.Until(*current.AutoDisableNextCheckAt).Seconds(), 1)
		// Reconstruct the repository like a process restart; the due time remains authoritative.
		_, err = autoDisableRound(ctx, newGroupRepositoryWithSQL(client, db), g.ID)
		require.NoError(t, err)
		again, err := client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Equal(t, current.AutoDisableNextCheckAt, again.AutoDisableNextCheckAt)
		fmt.Println("AUTO_DISABLE_SCHEDULE first_failure=active/1 retry_seconds=10 recovery=active/0 normal_seconds=7200 restart_preserved=true threshold=3")
	})
	t.Run("parallel workers cannot accelerate failures", func(t *testing.T) {
		g := create(true)
		var wg sync.WaitGroup
		errs := make(chan error, 5)
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); _, err := autoDisableRound(ctx, repo, g.ID); errs <- err }()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		current, err := client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Equal(t, 1, current.AutoDisableFailureCount)
		require.Equal(t, service.StatusActive, current.Status)
	})
	t.Run("turning off and manual re-enable reset confirmations", func(t *testing.T) {
		g := create(true)
		_, err := confirm(g)
		require.NoError(t, err)
		g = read(g)
		require.Equal(t, "inactive", g.Status)
		g.Status = service.StatusActive
		g.ResetAutoDisableCheck = true
		require.NoError(t, repo.Update(ctx, g))
		_, err = autoDisableRound(ctx, repo, g.ID)
		require.NoError(t, err)
		current, err := client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Equal(t, 1, current.AutoDisableFailureCount)
		require.Equal(t, service.StatusActive, current.Status)
		g.AutoDisableEnabled = false
		g.ResetAutoDisableCheck = false
		require.NoError(t, repo.Update(ctx, g))
		current, err = client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Zero(t, current.AutoDisableFailureCount)
		require.Nil(t, current.AutoDisableNextCheckAt)
	})

	t.Run("lease commits before probe and stale observations are discarded", func(t *testing.T) {
		g := create(true)
		a := bind(g)
		checks, err := repo.ClaimAutoDisableChecks(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, checks, 1)
		again, err := repo.ClaimAutoDisableChecks(ctx, g.ID)
		require.NoError(t, err)
		require.Empty(t, again)
		_, err = db.ExecContext(ctx, "SET lock_timeout='500ms'")
		require.NoError(t, err)
		require.NoError(t, client.Account.UpdateOne(a).SetStatus(service.StatusError).Exec(ctx))
		failed := false
		ids, err := repo.RecordAutoDisableCheck(ctx, checks[0], &failed)
		require.NoError(t, err)
		require.Empty(t, ids)
		current, err := client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Zero(t, current.AutoDisableFailureCount)
		require.InDelta(t, 10, time.Until(*current.AutoDisableNextCheckAt).Seconds(), 1)
		ids, err = repo.RecordAutoDisableCheck(ctx, checks[0], &failed)
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, service.StatusActive, read(g).Status)
	})
	t.Run("group edit and disabled switch cancel stale lease", func(t *testing.T) {
		g := create(true)
		checks, err := repo.ClaimAutoDisableChecks(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, checks, 1)
		g.AutoDisableEnabled = false
		require.NoError(t, repo.Update(ctx, g))
		failed := false
		ids, err := repo.RecordAutoDisableCheck(ctx, checks[0], &failed)
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, service.StatusActive, read(g).Status)
	})
	t.Run("inconclusive probe never increments failure", func(t *testing.T) {
		g := create(true)
		checks, err := repo.ClaimAutoDisableChecks(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, checks, 1)
		ids, err := repo.RecordAutoDisableCheck(ctx, checks[0], nil)
		require.NoError(t, err)
		require.Empty(t, ids)
		current, err := client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Zero(t, current.AutoDisableFailureCount)
		require.InDelta(t, 7200, time.Until(*current.AutoDisableNextCheckAt).Seconds(), 1)
	})
	t.Run("outbox failure rolls back disable", func(t *testing.T) {
		g := create(true)
		for i := 0; i < 2; i++ {
			_, err = autoDisableRound(ctx, repo, g.ID)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "UPDATE groups SET auto_disable_next_check_at=NULL WHERE id=$1", g.ID)
			require.NoError(t, err)
		}
		checks, err := repo.ClaimAutoDisableChecks(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, checks, 1)
		_, err = db.ExecContext(ctx, "CREATE OR REPLACE FUNCTION reject_disable_fixture() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture outbox reject'; END $$; CREATE TRIGGER reject_disable_fixture BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION reject_disable_fixture()")
		require.NoError(t, err)
		defer db.ExecContext(ctx, "DROP TRIGGER reject_disable_fixture ON scheduler_outbox; DROP FUNCTION reject_disable_fixture()")
		failed := false
		_, err = repo.RecordAutoDisableCheck(ctx, checks[0], &failed)
		require.ErrorContains(t, err, "fixture outbox reject")
		require.Equal(t, service.StatusActive, read(g).Status)
		current, err := client.Group.Get(ctx, g.ID)
		require.NoError(t, err)
		require.Equal(t, 2, current.AutoDisableFailureCount)
	})
}
