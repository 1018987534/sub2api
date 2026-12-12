package repository

import (
	"context"
	"database/sql"
	"encoding/json"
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
	"github.com/Wei-Shaw/sub2api/internal/qqactivity"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupAutoRatePostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_GROUP_AUTO_RATE_TEST_DSN")
	if dsn == "" {
		t.Skip("set SUB2API_GROUP_AUTO_RATE_TEST_DSN to a disposable local database")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var database string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&database))
	require.True(t, strings.HasPrefix(database, "sub2api_group_auto_rate_test"), "disposable database required")
	require.NoError(t, ApplyMigrations(ctx, db))
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	repo := newGroupRepositoryWithSQL(client, db)
	seq := 0
	create := func(auto bool, margin, buffer float64) *service.Group {
		seq++
		g := &service.Group{Name: fmt.Sprintf("auto-rate-%d", seq), Platform: service.PlatformAnthropic,
			RateMultiplier: 0.8, Status: service.StatusActive, AutoRateEnabled: auto,
			ProfitMinMargin: margin, ProfitSafetyBuffer: buffer}
		require.NoError(t, repo.Create(ctx, g))
		return g
	}
	account := func(g *service.Group, rate float64, extra map[string]any) *dbent.Account {
		a, err := client.Account.Create().SetName(g.Name).SetPlatform(g.Platform).SetType(service.AccountTypeAPIKey).
			SetCredentials(map[string]any{"api_key": "isolated-fixture"}).SetExtra(extra).SetRateMultiplier(rate).Save(ctx)
		require.NoError(t, err)
		_, err = client.AccountGroup.Create().SetAccountID(a.ID).SetGroupID(g.ID).Save(ctx)
		require.NoError(t, err)
		return a
	}
	rate := func(g *service.Group) float64 {
		current, err := repo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		return current.RateMultiplier
	}
	syncRate := func(g *service.Group) []service.GroupAutoRateChange {
		changes, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		// These pre-existing calculation tests advance the durable notice clock;
		// notice-policy tests below exercise the real unadvanced first call.
		result, err := db.ExecContext(ctx, "UPDATE group_auto_rate_changes SET effective_at=NOW()-INTERVAL '1 second' WHERE group_id=$1 AND applied_at IS NULL", g.ID)
		require.NoError(t, err)
		pending, err := result.RowsAffected()
		require.NoError(t, err)
		if pending > 0 {
			changes, err = repo.SyncAutoRates(ctx, g.ID)
			require.NoError(t, err)
		}
		return changes
	}
	exec := func(query string, args ...any) {
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	count := func(query string, args ...any) int {
		var result int
		require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&result))
		return result
	}

	t.Run("default off then highest cost and gross margin with durable cache invalidation", func(t *testing.T) {
		g := create(false, 0.3, 0)
		account(g, 0.3, nil)
		account(g, 0.35, nil)
		require.Empty(t, syncRate(g))
		require.Equal(t, 0.8, rate(g))
		defaults, err := client.Group.Create().SetName("implicit-auto-default").Save(ctx)
		require.NoError(t, err)
		require.False(t, defaults.AutoRateEnabled)

		u, err := client.User.Create().SetEmail("auto-rate@example.invalid").SetPasswordHash("fixture-hash").Save(ctx)
		require.NoError(t, err)
		_, err = client.APIKey.Create().SetName("auto-price").SetKey("isolated-auto-rate-key").SetUserID(u.ID).SetGroupID(g.ID).Save(ctx)
		require.NoError(t, err)
		exec("INSERT INTO user_group_rate_multipliers(user_id,group_id,rate_multiplier) VALUES($1,$2,0.1234)", u.ID, g.ID)
		exec("DELETE FROM auth_cache_invalidation_outbox")
		exec("DELETE FROM scheduler_outbox WHERE group_id=$1", g.ID)
		exec("UPDATE groups SET auto_rate_enabled=TRUE WHERE id=$1", g.ID)
		changes := syncRate(g)
		require.Len(t, changes, 1)
		require.Equal(t, 0.35, changes[0].MaxAccountRate)
		require.Equal(t, 0.5, rate(g))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM user_group_rate_multipliers WHERE user_id=$1 AND group_id=$2 AND rate_multiplier=0.1234", u.ID, g.ID), "user-specific overrides must stay unchanged")
		require.Equal(t, 1, count("SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1", g.ID))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM auth_cache_invalidation_outbox"))
		stored, err := repo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		require.True(t, stored.AutoRateEnabled)
		require.False(t, stored.ProfitControlEnabled, "pricing and scheduler gate are independent")
		exec("DELETE FROM scheduler_outbox WHERE group_id=$1", g.ID)
		exec("DELETE FROM auth_cache_invalidation_outbox")
		require.Empty(t, syncRate(g))
		unchanged, err := repo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		require.True(t, stored.UpdatedAt.Equal(unchanged.UpdatedAt))
		require.Zero(t, count("SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1", g.ID))
		require.Zero(t, count("SELECT COUNT(*) FROM auth_cache_invalidation_outbox"))
	})

	t.Run("increases decreases membership removal and empty pool", func(t *testing.T) {
		g := create(true, 0.3, 0)
		a := account(g, 0.3, nil)
		b := account(g, 0.35, nil)
		syncRate(g)
		exec("UPDATE accounts SET rate_multiplier=0.42 WHERE id=$1", b.ID)
		syncRate(g)
		require.Equal(t, 0.6, rate(g))
		exec("UPDATE accounts SET rate_multiplier=0.21 WHERE id=$1", b.ID)
		syncRate(g)
		require.Equal(t, 0.43, rate(g), "round upward to two decimals so configured margin is not lost")
		exec("DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", a.ID, g.ID)
		syncRate(g)
		require.Equal(t, 0.3, rate(g))
		exec("DELETE FROM account_groups WHERE group_id=$1", g.ID)
		require.Empty(t, syncRate(g))
		require.Equal(t, 0.3, rate(g), "empty groups must not be repriced as free")
	})

	t.Run("rounds upward to two decimal places including exact boundaries", func(t *testing.T) {
		g := create(true, 0.01, 0)
		a := account(g, 0.35, nil)
		syncRate(g)
		require.Equal(t, 0.36, rate(g), "0.35 / 0.99 must become 0.36")
		exec("UPDATE groups SET profit_min_margin=0 WHERE id=$1", g.ID)
		exec("UPDATE accounts SET rate_multiplier=0.36 WHERE id=$1", a.ID)
		require.Empty(t, syncRate(g), "an exact cent boundary must not round up again")
		require.Equal(t, 0.36, rate(g))
		exec("UPDATE accounts SET rate_multiplier=0.3601 WHERE id=$1", a.ID)
		syncRate(g)
		require.Equal(t, 0.37, rate(g))
	})

	t.Run("upstream probe sync changes price and failed probe retains it", func(t *testing.T) {
		g := create(true, 0.3, 0)
		a := account(g, 0.35, map[string]any{service.UpstreamBillingProbeEnabledExtraKey: true, service.UpstreamBillingRateSyncEnabledExtraKey: true})
		accounts := newAccountRepositoryWithSQL(client, db, nil)
		syncRate(g)
		for _, status := range []string{service.UpstreamBillingProbeStatusOK, service.UpstreamBillingProbeStatusFailed} {
			loaded, err := accounts.GetByID(ctx, a.ID)
			require.NoError(t, err)
			nextRate := 0.42
			if status == service.UpstreamBillingProbeStatusFailed {
				nextRate = 0
			}
			require.NoError(t, accounts.UpdateUpstreamBillingProbeSnapshot(ctx, loaded, &service.UpstreamBillingProbeSnapshot{Status: status, LastAttemptAt: time.Now().UTC()}, &nextRate, service.BillingGroupInfo{}))
			syncRate(g)
			require.Equal(t, 0.6, rate(g), status)
		}
	})

	t.Run("fees and safety buffer do not compound and other platforms work", func(t *testing.T) {
		g := create(true, 0.3, 0.05)
		exec("UPDATE groups SET platform='deepseek' WHERE id=$1", g.ID)
		a := account(g, 0.35, map[string]any{service.UpstreamPaymentFeePercentExtraKey: 10.0})
		changes := syncRate(g)
		require.Len(t, changes, 1)
		require.Equal(t, 0.385, changes[0].MaxAccountRate)
		require.Equal(t, 0.6, rate(g))
		require.Empty(t, syncRate(g))
		current, err := client.Account.Get(ctx, a.ID)
		require.NoError(t, err)
		require.Equal(t, 0.35, current.RateMultiplier)
		require.Equal(t, 10.0, current.Extra[service.UpstreamPaymentFeePercentExtraKey])
	})

	t.Run("only active schedulable members contribute and zero is allowed", func(t *testing.T) {
		g := create(true, 0.3, 0)
		account(g, 0.35, nil)
		for _, state := range []struct {
			status      string
			schedulable bool
		}{
			{"active", false}, {"disabled", true}, {"disabled", false}, {"error", true},
		} {
			a := account(g, 0.8, nil)
			exec("UPDATE accounts SET status=$2,schedulable=$3 WHERE id=$1", a.ID, state.status, state.schedulable)
		}
		deleted := account(g, 0.9, nil)
		exec("UPDATE accounts SET deleted_at=NOW() WHERE id=$1", deleted.ID)
		invalidDisabled := account(g, 0.8, nil)
		exec("UPDATE accounts SET schedulable=FALSE,rate_multiplier='NaN'::numeric WHERE id=$1", invalidDisabled.ID)
		syncRate(g)
		require.Equal(t, 0.5, rate(g))
		zero := create(true, 0, 0)
		account(zero, 0, nil)
		syncRate(zero)
		require.Zero(t, rate(zero))
	})
	t.Run("enabled member toggles reprice and no enabled members keep current price", func(t *testing.T) {
		g := create(true, 0.25, 0)
		a := account(g, 0.039, map[string]any{service.UpstreamPaymentFeePercentExtraKey: 1.8})
		b := account(g, 0.06, nil)
		c := account(g, 0.06, nil)
		exec("UPDATE accounts SET schedulable=FALSE WHERE id IN ($1,$2)", b.ID, c.ID)
		exec("UPDATE groups SET rate_multiplier=0.08 WHERE id=$1", g.ID)
		changes, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, changes, 1)
		require.Equal(t, 0.039702, changes[0].MaxAccountRate)
		require.Equal(t, 0.06, rate(g), "DeepSeek enabled HT account and 1.8 percent fee")
		exec("UPDATE accounts SET schedulable=TRUE WHERE id=$1", b.ID)
		changes, err = repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Empty(t, changes, "break-even increase still needs notice")
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND applied_at IS NULL", g.ID))
		exec("UPDATE accounts SET schedulable=FALSE WHERE id IN ($1,$2)", a.ID, b.ID)
		changes, err = repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Empty(t, changes)
		require.Equal(t, 0.06, rate(g), "all disabled must not become free")
		require.Zero(t, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1", g.ID))
	})

	t.Run("invalid costs and out of range prices keep previous value", func(t *testing.T) {
		for _, bad := range []string{"-1", "'NaN'::numeric", "999999.9999"} {
			g := create(true, 0.9999, 0)
			a := account(g, 0.35, nil)
			exec("UPDATE accounts SET rate_multiplier="+bad+" WHERE id=$1", a.ID)
			require.Empty(t, syncRate(g), bad)
			require.Equal(t, 0.8, rate(g))
		}
		g := create(true, 0.5, 0.5)
		account(g, 0.35, nil)
		require.Empty(t, syncRate(g), "invalid legacy margin must not divide by zero")
	})

	t.Run("stale editor cannot overwrite computed price and disabling restores manual mode", func(t *testing.T) {
		g := create(true, 0.3, 0)
		a := account(g, 0.35, nil)
		syncRate(g)
		stale, err := repo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		exec("UPDATE accounts SET rate_multiplier=0.42 WHERE id=$1", a.ID)
		syncRate(g)
		stale.Name += "-renamed"
		require.NoError(t, repo.Update(ctx, stale))
		require.Equal(t, 0.6, stale.RateMultiplier)
		require.Equal(t, 0.6, rate(g))
		stale.AutoRateEnabled = false
		stale.RateMultiplier = 0.77
		require.NoError(t, repo.Update(ctx, stale))
		require.Empty(t, syncRate(g))
		require.Equal(t, 0.77, rate(g))
	})

	t.Run("scheduler outbox failure rolls price and auth invalidation back", func(t *testing.T) {
		g := create(true, 0.3, 0)
		account(g, 0.35, nil)
		exec("UPDATE groups SET rate_multiplier=0.2 WHERE id=$1", g.ID)
		u, err := client.User.Create().SetEmail("auto-rate-rollback@example.invalid").SetPasswordHash("fixture-hash").Save(ctx)
		require.NoError(t, err)
		_, err = client.APIKey.Create().SetName("rollback").SetKey("isolated-auto-rate-rollback").SetUserID(u.ID).SetGroupID(g.ID).Save(ctx)
		require.NoError(t, err)
		exec("DELETE FROM auth_cache_invalidation_outbox")
		exec("DELETE FROM scheduler_outbox WHERE group_id=$1", g.ID)
		exec(fmt.Sprintf("ALTER TABLE scheduler_outbox ADD CONSTRAINT auto_rate_reject CHECK (group_id <> %d) NOT VALID", g.ID))
		_, err = repo.SyncAutoRates(ctx, g.ID)
		require.Error(t, err)
		exec("ALTER TABLE scheduler_outbox DROP CONSTRAINT auto_rate_reject")
		require.Equal(t, 0.2, rate(g))
		require.Zero(t, count("SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1", g.ID))
		require.Zero(t, count("SELECT COUNT(*) FROM auth_cache_invalidation_outbox"))
	})

	t.Run("parallel reconcilers and administrator disabling are serialized", func(t *testing.T) {
		g := create(true, 0.3, 0)
		account(g, 0.35, nil)
		exec("UPDATE groups SET rate_multiplier=0.4 WHERE id=$1", g.ID)
		var wg sync.WaitGroup
		errors := make(chan error, 6)
		for i := 0; i < cap(errors); i++ {
			wg.Add(1)
			go func() { defer wg.Done(); _, err := repo.SyncAutoRates(ctx, g.ID); errors <- err }()
		}
		wg.Wait()
		close(errors)
		for err := range errors {
			require.NoError(t, err)
		}
		require.Equal(t, 0.4, rate(g), "parallel workers must not bypass an increase notice")
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND applied_at IS NULL", g.ID))
		syncRate(g)
		require.Equal(t, 0.5, rate(g))

		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, "UPDATE groups SET auto_rate_enabled=FALSE,rate_multiplier=0.77 WHERE id=$1", g.ID)
		require.NoError(t, err)
		finished := make(chan error, 1)
		go func() { _, err := repo.SyncAutoRates(ctx, g.ID); finished <- err }()
		require.Eventually(t, func() bool {
			return count("SELECT COUNT(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%auto_rate_enabled%'") > 0
		}, 3*time.Second, 10*time.Millisecond)
		require.NoError(t, tx.Commit())
		require.NoError(t, <-finished)
		require.Equal(t, 0.77, rate(g), "background work must respect a concurrent disable")
	})
	t.Run("nonloss previews for 30 minutes with no billing or cache mutation", func(t *testing.T) {
		g := create(true, 0.25, 0)
		exec("UPDATE groups SET subscription_type='standard' WHERE id=$1", g.ID)
		account(g, 0.2, nil)
		exec("UPDATE groups SET rate_multiplier=0.24 WHERE id=$1", g.ID)
		exec("DELETE FROM scheduler_outbox WHERE group_id=$1", g.ID)
		exec("DELETE FROM auth_cache_invalidation_outbox")
		before, err := repo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		changes, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Empty(t, changes)
		require.Equal(t, 0.24, rate(g))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND previous_multiplier=0.24 AND multiplier=0.27 AND effective_at BETWEEN NOW()+INTERVAL '29 minutes 59 seconds' AND NOW()+INTERVAL '30 minutes' AND applied_at IS NULL AND NOT immediate", g.ID))
		require.Zero(t, count("SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1", g.ID))
		require.Zero(t, count("SELECT COUNT(*) FROM auth_cache_invalidation_outbox"))
		after, err := repo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		require.True(t, before.UpdatedAt.Equal(after.UpdatedAt))
		feed := qqactivity.NewStore(db, nil)
		items, err := feed.PublicGroupRates(ctx)
		require.NoError(t, err)
		var advertised *qqactivity.PublicGroupRate
		for i := range items {
			if items[i].ID == g.ID {
				advertised = &items[i]
			}
		}
		require.NotNil(t, advertised)
		require.Equal(t, 0.24, advertised.RateMultiplier)
		require.NotNil(t, advertised.AutoRateChange)
		require.Equal(t, 0.27, advertised.AutoRateChange.Multiplier)
		require.Nil(t, advertised.AutoRateChange.AppliedAt)
		publicJSON, err := json.Marshal(advertised)
		require.NoError(t, err)
		require.NotContains(t, string(publicJSON), "max_account_rate")
		require.NotContains(t, string(publicJSON), "credentials")
		// The exact public feed is consumed by the JavaScript notifier contract.
		if fixture := os.Getenv("GROUP_AUTO_RATE_PUBLIC_FIXTURE"); fixture != "" {
			require.NoError(t, os.WriteFile(fixture, publicJSON, 0600))
		}

		var deadline time.Time
		require.NoError(t, db.QueryRow("SELECT effective_at FROM group_auto_rate_changes WHERE group_id=$1", g.ID).Scan(&deadline))
		exec("UPDATE group_auto_rate_changes SET effective_at=NOW()+INTERVAL '1 second' WHERE group_id=$1", g.ID)
		changes, err = repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Empty(t, changes)
		require.Equal(t, 0.24, rate(g))
		// New repository instance, same persisted plan: no reset after restart.
		other := newGroupRepositoryWithSQL(client, db)
		changes, err = other.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Empty(t, changes)
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND effective_at < NOW()+INTERVAL '2 seconds'", g.ID))
		exec("UPDATE group_auto_rate_changes SET effective_at=NOW()-INTERVAL '1 second' WHERE group_id=$1", g.ID)
		changes, err = other.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, changes, 1)
		require.Equal(t, 0.27, rate(g))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND applied_at IS NOT NULL AND NOT immediate", g.ID))
		items, err = feed.PublicGroupRates(ctx)
		require.NoError(t, err)
		for _, item := range items {
			if item.ID == g.ID {
				require.Equal(t, 0.27, item.RateMultiplier)
				require.NotNil(t, item.AutoRateChange.AppliedAt)
			}
		}

	})

	t.Run("break even increase waits but loss bypasses pending notice", func(t *testing.T) {
		for _, initial := range []float64{0.2, 0.24} {
			g := create(true, 0.25, 0)
			a := account(g, 0.2, nil)
			exec("UPDATE groups SET rate_multiplier=$2 WHERE id=$1", g.ID, initial)
			changes, err := repo.SyncAutoRates(ctx, g.ID)
			require.NoError(t, err)
			require.Empty(t, changes)
			require.Equal(t, initial, rate(g))
			exec("UPDATE accounts SET rate_multiplier=0.9 WHERE id=$1", a.ID)
			changes, err = repo.SyncAutoRates(ctx, g.ID)
			require.NoError(t, err)
			require.Len(t, changes, 1)
			require.Equal(t, 1.2, rate(g))
			require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND applied_at IS NOT NULL AND immediate", g.ID))
		}
	})
	t.Run("decreases apply immediately including legacy and reversed increase plans", func(t *testing.T) {
		for _, mode := range []string{"new", "legacy-decrease", "reversed-increase", "zero"} {
			t.Run(mode, func(t *testing.T) {
				g := create(true, 0.25, 0)
				exec("UPDATE groups SET subscription_type='standard',rate_multiplier=0.8 WHERE id=$1", g.ID)
				a := account(g, 0.2, nil)
				previous, target := 0.8, 0.27
				switch mode {
				case "legacy-decrease":
					exec("INSERT INTO group_auto_rate_changes(group_id,previous_multiplier,multiplier,effective_at) VALUES($1,0.8,0.27,NOW()+INTERVAL '30 minutes')", g.ID)
				case "reversed-increase":
					exec("UPDATE groups SET rate_multiplier=0.24 WHERE id=$1", g.ID)
					changes, err := repo.SyncAutoRates(ctx, g.ID)
					require.NoError(t, err)
					require.Empty(t, changes)
					exec("UPDATE accounts SET rate_multiplier=0.15 WHERE id=$1", a.ID)
					previous, target = 0.24, 0.2
				case "zero":
					exec("UPDATE accounts SET rate_multiplier=0 WHERE id=$1", a.ID)
					target = 0
				}
				exec("DELETE FROM scheduler_outbox WHERE group_id=$1", g.ID)
				u, err := client.User.Create().SetEmail("decrease-" + mode + "@example.invalid").SetPasswordHash("fixture-hash").Save(ctx)
				require.NoError(t, err)
				_, err = client.APIKey.Create().SetName("decrease").SetKey("isolated-decrease-" + mode).SetUserID(u.ID).SetGroupID(g.ID).Save(ctx)
				require.NoError(t, err)
				exec("DELETE FROM auth_cache_invalidation_outbox")
				changes, err := repo.SyncAutoRates(ctx, g.ID)
				require.NoError(t, err)
				require.Len(t, changes, 1)
				require.Equal(t, previous, changes[0].PreviousRate)
				require.Equal(t, target, rate(g))
				require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND applied_at IS NOT NULL AND immediate AND effective_at=applied_at", g.ID))
				require.Equal(t, 1, count("SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1", g.ID))
				require.Equal(t, 1, count("SELECT COUNT(*) FROM auth_cache_invalidation_outbox"))
				items, err := qqactivity.NewStore(db, nil).PublicGroupRates(ctx)
				require.NoError(t, err)
				found := false
				for _, item := range items {
					if item.ID == g.ID {
						found = true
						require.Equal(t, target, item.RateMultiplier)
						require.NotNil(t, item.AutoRateChange)
						require.NotNil(t, item.AutoRateChange.AppliedAt)
						require.True(t, item.AutoRateChange.Immediate)
						if fixture := os.Getenv("GROUP_AUTO_RATE_DECREASE_PUBLIC_FIXTURE"); fixture != "" && mode == "new" {
							publicJSON, err := json.Marshal(item)
							require.NoError(t, err)
							require.NoError(t, os.WriteFile(fixture, publicJSON, 0600))
						}
					}
				}
				require.True(t, found)
				changes, err = repo.SyncAutoRates(ctx, g.ID)
				require.NoError(t, err)
				require.Empty(t, changes, "unchanged next tick cannot emit another change")
				require.Equal(t, 1, count("SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1", g.ID))
			})
		}
	})
	t.Run("immediate decrease rolls price plan and cache events back together", func(t *testing.T) {
		g := create(true, 0.25, 0)
		account(g, 0.2, nil)
		exec("INSERT INTO group_auto_rate_changes(group_id,previous_multiplier,multiplier,effective_at) VALUES($1,0.8,0.27,NOW()+INTERVAL '30 minutes')", g.ID)
		exec(fmt.Sprintf("ALTER TABLE scheduler_outbox ADD CONSTRAINT decrease_reject CHECK (group_id <> %d) NOT VALID", g.ID))
		_, err := repo.SyncAutoRates(ctx, g.ID)
		require.Error(t, err)
		exec("ALTER TABLE scheduler_outbox DROP CONSTRAINT decrease_reject")
		require.Equal(t, 0.8, rate(g))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND applied_at IS NULL AND NOT immediate", g.ID))
		changes, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, changes, 1)
		require.Equal(t, 0.27, rate(g))
	})

	t.Run("revised price restarts notice and reversion disable deletion or empty pool cancels it", func(t *testing.T) {
		for _, mode := range []string{"revert", "disable", "empty", "delete", "invalid"} {
			g := create(true, 0.25, 0)
			a := account(g, 0.2, nil)
			exec("UPDATE groups SET rate_multiplier=0.24 WHERE id=$1", g.ID)
			_, err := repo.SyncAutoRates(ctx, g.ID)
			require.NoError(t, err)
			exec("UPDATE group_auto_rate_changes SET effective_at=NOW()-INTERVAL '1 minute' WHERE group_id=$1", g.ID)
			exec("UPDATE accounts SET rate_multiplier=0.21 WHERE id=$1", a.ID)
			changes, err := repo.SyncAutoRates(ctx, g.ID)
			require.NoError(t, err)
			require.Empty(t, changes)
			require.Equal(t, 0.24, rate(g))
			require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND multiplier=0.28 AND effective_at>NOW()+INTERVAL '29 minutes'", g.ID))
			switch mode {
			case "revert":
				exec("UPDATE accounts SET rate_multiplier=0.18 WHERE id=$1", a.ID)
			case "disable":
				exec("UPDATE groups SET auto_rate_enabled=FALSE WHERE id=$1", g.ID)
				require.Zero(t, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1", g.ID), "disable cancels in its own transaction")
				items, err := qqactivity.NewStore(db, nil).PublicGroupRates(ctx)
				require.NoError(t, err)
				for _, item := range items {
					if item.ID == g.ID {
						require.Nil(t, item.AutoRateChange)
					}
				}
			case "empty":
				exec("DELETE FROM account_groups WHERE group_id=$1", g.ID)
			case "delete":
				exec("UPDATE accounts SET deleted_at=NOW() WHERE id=$1", a.ID)
			case "invalid":
				exec("UPDATE accounts SET rate_multiplier=-1 WHERE id=$1", a.ID)
			}
			changes, err = repo.SyncAutoRates(ctx, g.ID)
			require.NoError(t, err)
			require.Empty(t, changes)
			require.Zero(t, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1", g.ID), mode)
			require.Equal(t, 0.24, rate(g))
		}
	})

	t.Run("matured notice and billing rollback together if outbox fails", func(t *testing.T) {
		g := create(true, 0.25, 0)
		account(g, 0.2, nil)
		exec("UPDATE groups SET rate_multiplier=0.24 WHERE id=$1", g.ID)
		_, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		exec("UPDATE group_auto_rate_changes SET effective_at=NOW()-INTERVAL '1 second' WHERE group_id=$1", g.ID)
		exec(fmt.Sprintf("ALTER TABLE scheduler_outbox ADD CONSTRAINT notice_reject CHECK (group_id <> %d) NOT VALID", g.ID))
		_, err = repo.SyncAutoRates(ctx, g.ID)
		require.Error(t, err)
		exec("ALTER TABLE scheduler_outbox DROP CONSTRAINT notice_reject")
		require.Equal(t, 0.24, rate(g))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND applied_at IS NULL", g.ID))
		changes, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, changes, 1)
		require.Equal(t, 0.27, rate(g))
	})

	t.Run("rapid disable and reenable cannot resurrect the previous deadline", func(t *testing.T) {
		g := create(true, 0.25, 0)
		account(g, 0.2, nil)
		exec("UPDATE groups SET rate_multiplier=0.24 WHERE id=$1", g.ID)
		_, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		exec("UPDATE group_auto_rate_changes SET effective_at=NOW()-INTERVAL '1 minute' WHERE group_id=$1", g.ID)
		exec("UPDATE groups SET auto_rate_enabled=FALSE WHERE id=$1", g.ID)
		exec("UPDATE groups SET auto_rate_enabled=TRUE WHERE id=$1", g.ID)
		changes, err := repo.SyncAutoRates(ctx, g.ID)
		require.NoError(t, err)
		require.Empty(t, changes)
		require.Equal(t, 0.24, rate(g))
		require.Equal(t, 1, count("SELECT COUNT(*) FROM group_auto_rate_changes WHERE group_id=$1 AND effective_at>NOW()+INTERVAL '29 minutes'", g.ID))
	})

}
