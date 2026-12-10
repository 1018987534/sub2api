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
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Never use an application database. This runs on a disposable local database,
// including the real forward migrations, Ent persistence and auth projection.
func TestUserAccountBlacklistPostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_BLACKLIST_TEST_DSN")
	if dsn == "" {
		t.Skip("set SUB2API_BLACKLIST_TEST_DSN to disposable local PostgreSQL")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var database string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&database))
	require.True(t, strings.HasPrefix(database, "sub2api_blacklist_test"), "disposable database required")
	require.NoError(t, ApplyMigrations(ctx, db))
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	repo := newUserRepositoryWithSQL(client, db)
	createUser := func(email string) *service.User {
		u := &service.User{Email: email, PasswordHash: "fixture-hash", Role: service.RoleUser, Status: service.StatusActive, Concurrency: 5, Balance: 10}
		require.NoError(t, repo.Create(ctx, u))
		return u
	}
	user := createUser("blocked@example.invalid")
	other := createUser("other@example.invalid")
	a, err := client.Account.Create().SetName("fixture-A").SetPlatform(service.PlatformOpenAI).SetType(service.AccountTypeAPIKey).SetCredentials(map[string]any{"api_key": "fixture"}).Save(ctx)
	require.NoError(t, err)
	keyRepo := NewAPIKeyRepository(client, db)
	key := &service.APIKey{UserID: user.ID, Key: "fixture-user-key", Name: "fixture", Status: service.StatusActive}
	require.NoError(t, keyRepo.Create(ctx, key))
	key2 := &service.APIKey{UserID: user.ID, Key: "fixture-second-key", Name: "fixture2", Status: service.StatusActive}
	require.NoError(t, keyRepo.Create(ctx, key2))
	otherKey := &service.APIKey{UserID: other.ID, Key: "fixture-other-key", Name: "other", Status: service.StatusActive}
	require.NoError(t, keyRepo.Create(ctx, otherKey))
	var before int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM auth_cache_invalidation_outbox").Scan(&before))
	stale, err := repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	user.BlockedAccountIDs = []int64{a.ID}
	require.NoError(t, repo.Update(ctx, user, service.UserUpdateFields{BlockedAccountIDs: true}))
	got, err := repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{a.ID}, got.BlockedAccountIDs)
	var after int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM auth_cache_invalidation_outbox").Scan(&after))
	require.Equal(t, before+2, after, "both keys of only the edited user are durably invalidated")
	for _, k := range []*service.APIKey{key, key2} {
		auth, err := keyRepo.GetByKeyForAuth(ctx, k.Key)
		require.NoError(t, err)
		require.Equal(t, []int64{a.ID}, auth.User.BlockedAccountIDs)
	}
	auth, err := keyRepo.GetByKeyForAuth(ctx, otherKey.Key)
	require.NoError(t, err)
	require.Empty(t, auth.User.BlockedAccountIDs)
	// A stale profile save cannot erase a concurrent blacklist update.
	stale.Username = "updated"
	require.NoError(t, repo.Update(ctx, stale, service.UserUpdateFields{Username: true}))
	got, err = repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{a.ID}, got.BlockedAccountIDs)
	require.Equal(t, 10.0, got.Balance)
	users, _, err := repo.List(ctx, pagination.PaginationParams{Page: 1, PageSize: 10})
	require.NoError(t, err)
	found := false
	for _, u := range users {
		if u.ID == user.ID {
			require.Equal(t, []int64{a.ID}, u.BlockedAccountIDs)
			found = true
		}
	}
	require.True(t, found)
	var schedulable bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id=$1", a.ID).Scan(&schedulable))
	require.True(t, schedulable)
	got.BlockedAccountIDs = []int64{}
	require.NoError(t, repo.Update(ctx, got, service.UserUpdateFields{BlockedAccountIDs: true}))
	auth, err = keyRepo.GetByKeyForAuth(ctx, key.Key)
	require.NoError(t, err)
	require.Empty(t, auth.User.BlockedAccountIDs)
	t.Log("saved/read back; both keys excluded; other user unchanged; stale profile preserved policy; global schedulable true; clear restored")
}
