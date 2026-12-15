package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// The same fixture also observes the pre-feature source without changing it.
func TestGroupAutoDisableComparison(t *testing.T) {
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
	// On the baseline only, supply the identical opt-in input as fixture schema.
	_, err = db.ExecContext(ctx, "ALTER TABLE groups ADD COLUMN IF NOT EXISTS auto_disable_enabled BOOLEAN NOT NULL DEFAULT FALSE, ADD COLUMN IF NOT EXISTS auto_disable_next_check_at TIMESTAMPTZ")
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	repo := newGroupRepositoryWithSQL(client, db)
	g := &service.Group{Name: fmt.Sprintf("auto-disable-comparison-%d", os.Getpid()), Platform: service.PlatformDeepseek, RateMultiplier: 1, Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, g))
	defer func() { _, _ = db.ExecContext(ctx, "DELETE FROM groups WHERE id=$1", g.ID) }()

	claim := reflect.ValueOf(repo).MethodByName("ClaimAutoDisableChecks")
	record := reflect.ValueOf(repo).MethodByName("RecordAutoDisableCheck")
	supported := claim.IsValid() && record.IsValid()
	run := func() {
		if supported {
			for i := 0; i < 3; i++ {
				_, err := db.ExecContext(ctx, "UPDATE groups SET auto_disable_next_check_at=NULL WHERE id=$1", g.ID)
				require.NoError(t, err)
				result := claim.Call([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(g.ID)})
				require.True(t, result[1].IsNil())
				checks := result[0]
				for n := 0; n < checks.Len(); n++ {
					failed := false
					out := record.Call([]reflect.Value{reflect.ValueOf(ctx), checks.Index(n), reflect.ValueOf(&failed)})
					require.True(t, out[1].IsNil())
				}
			}
		}
	}
	status := func() string {
		var value string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT status FROM groups WHERE id=$1", g.ID).Scan(&value))
		return value
	}
	run()
	off := status()
	_, err = db.ExecContext(ctx, "UPDATE groups SET auto_disable_enabled=TRUE WHERE id=$1", g.ID)
	require.NoError(t, err)
	run()
	empty := status()
	a, err := client.Account.Create().SetName("comparison-recovered").SetPlatform(service.PlatformDeepseek).SetType(service.AccountTypeAPIKey).SetCredentials(map[string]any{}).SetStatus(service.StatusActive).SetSchedulable(true).Save(ctx)
	require.NoError(t, err)
	defer func() { _, _ = db.ExecContext(ctx, "DELETE FROM accounts WHERE id=$1", a.ID) }()
	_, err = client.AccountGroup.Create().SetGroupID(g.ID).SetAccountID(a.ID).Save(ctx)
	require.NoError(t, err)
	run()
	recovered := status()
	fmt.Printf("AUTO_DISABLE_BEHAVIOR off=%s empty=%s recovered=%s supported=%t\n", off, empty, recovered, supported)
	require.Equal(t, service.StatusActive, off)
	if supported {
		require.Equal(t, "inactive", empty)
		require.Equal(t, "inactive", recovered)
	}
}
