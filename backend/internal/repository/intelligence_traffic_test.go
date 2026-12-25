package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGatewayIntelligenceTraffic(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	cache := NewGatewayCache(client).(service.IntelligenceTrafficCache)
	k := service.IntelligenceScope{GroupID: 79, Model: "gpt-6.3-astra", Protocol: "responses"}
	key := intelligenceTrafficKey(k)
	require.NoError(t, client.RPush(ctx, key, "invalid").Err())
	e := service.IntelligenceSuccess{AccountID: 2, At: time.Now().Unix(), Session: "digest"}
	require.NoError(t, cache.AddIntelligenceSuccess(ctx, k, e))
	got, err := cache.RecentIntelligenceSuccesses(ctx, k)
	require.NoError(t, err)
	require.Equal(t, []service.IntelligenceSuccess{e}, got)
	for _, other := range []service.IntelligenceScope{{GroupID: 79, Model: k.Model, Protocol: k.Protocol, Admin: true}, {GroupID: 79, Model: k.Model, Protocol: "messages"}, {GroupID: 79, Model: "other", Protocol: k.Protocol}, {GroupID: 78, Model: k.Model, Protocol: k.Protocol}} {
		got, err = cache.RecentIntelligenceSuccesses(ctx, other)
		require.NoError(t, err)
		require.Empty(t, got)
	}
	for i := 0; i < maxIntelligenceSuccesses; i++ {
		e.At++
		require.NoError(t, cache.AddIntelligenceSuccess(ctx, k, e))
	}
	got, err = cache.RecentIntelligenceSuccesses(ctx, k)
	require.NoError(t, err)
	require.Len(t, got, maxIntelligenceSuccesses)
	require.Equal(t, e, got[0])
	require.Len(t, mr.Keys(), 1)
	mr.FastForward(service.IntelligenceTrafficWindow)
	require.Empty(t, mr.Keys())
}

func TestGatewayIntelligenceRotationCASAndScope(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	cache := NewGatewayCache(client).(service.IntelligenceRotationCache)
	k := service.IntelligenceScope{GroupID: 12, Model: "model", Protocol: "responses"}
	read := func(key service.IntelligenceScope) string {
		v, err := cache.IntelligenceRotationState(ctx, key)
		require.NoError(t, err)
		return v
	}
	require.Empty(t, read(k))
	require.NoError(t, cache.AdvanceIntelligenceRotation(ctx, k, "", "first"))
	require.ErrorContains(t, cache.AdvanceIntelligenceRotation(ctx, k, "", "race"), "rotation_conflict")
	admin := k
	admin.Admin = true
	require.Equal(t, "first", read(admin))
	require.NoError(t, cache.AdvanceIntelligenceRotation(ctx, admin, "first", "second"))
	require.ErrorContains(t, cache.AdvanceIntelligenceRotation(ctx, k, "first", "stale"), "rotation_conflict")
	require.Equal(t, "second", read(k))
	for _, other := range []service.IntelligenceScope{{GroupID: 13, Model: k.Model, Protocol: k.Protocol}, {GroupID: 12, Model: "other", Protocol: k.Protocol}, {GroupID: 12, Model: k.Model, Protocol: "messages"}} {
		require.Empty(t, read(other))
		require.NoError(t, cache.AdvanceIntelligenceRotation(ctx, other, "", "other"))
		require.Equal(t, "second", read(k))
	}
	mr.FastForward(service.IntelligenceTrafficWindow)
	require.Equal(t, "second", read(k))
	mr.FastForward(service.IntelligenceRotationRetention)
	require.Empty(t, read(k))
	require.NoError(t, cache.AdvanceIntelligenceRotation(ctx, k, "", "fresh"))
}

func TestGatewayIntelligenceLastChecksScope(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	now := time.Now().UTC()
	since := now.Add(-service.IntelligenceRotationRetention)
	scope := service.IntelligenceScope{GroupID: 7, Model: "model", Protocol: "responses"}
	mock.ExpectQuery("SELECT account_id,MAX.*group_id=.*checked_at >=.*config_snapshot->>'model'=.*config_snapshot->>'protocol'=.*GROUP BY account_id ORDER BY last_checked,account_id").WithArgs(scope.GroupID, since, scope.Model, scope.Protocol).WillReturnRows(sqlmock.NewRows([]string{"account_id", "last_checked"}).AddRow(13, now))
	result, err := (&accountRepository{sql: db}).IntelligenceLastChecks(t.Context(), scope, since)
	require.NoError(t, err)
	require.Equal(t, []service.IntelligenceLastCheck{{AccountID: 13, At: now}}, result)
	require.NoError(t, mock.ExpectationsWereMet())
}
