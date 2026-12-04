package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGatewaySessionLastRouteIsolationOrderAndExpiry(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewGatewayCache(client).(service.GatewaySessionLastRouteCache)
	ctx := context.Background()
	const session = "openai:conversation"
	first := service.SessionLastRoute{GroupID: 1, AccountID: 11, StartedAt: 1796400000000001}
	second := service.SessionLastRoute{GroupID: 2, AccountID: 22, StartedAt: first.StartedAt + 1}
	require.NoError(t, store.SetSessionLastRoute(ctx, 42, session, first, time.Hour))
	require.NoError(t, store.SetSessionLastRoute(ctx, 42, session, second, time.Hour))
	require.NoError(t, store.SetSessionLastRoute(ctx, 42, session, first, time.Hour))
	got, err := store.GetSessionLastRoute(ctx, 42, session)
	require.NoError(t, err)
	require.Equal(t, &second, got, "late admission from old request must not undo a switch")
	for _, scope := range []struct {
		user    int64
		session string
	}{{43, session}, {42, "openai:other"}, {42, "gateway:conversation"}} {
		got, err := store.GetSessionLastRoute(ctx, scope.user, scope.session)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	require.NotContains(t, sessionLastRouteKey(42, session), "conversation")
	mr.FastForward(time.Hour + time.Second)
	got, err = store.GetSessionLastRoute(ctx, 42, session)
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestGatewaySessionLastRouteReplacesMalformedRecord(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewGatewayCache(client).(service.GatewaySessionLastRouteCache)
	ctx := context.Background()
	mr.Set(sessionLastRouteKey(42, "conversation"), "malformed")
	_, err := store.GetSessionLastRoute(ctx, 42, "conversation")
	require.Error(t, err)
	route := service.SessionLastRoute{GroupID: 2, AccountID: 22, StartedAt: time.Now().UnixMicro()}
	require.NoError(t, store.SetSessionLastRoute(ctx, 42, "conversation", route, time.Hour))
	got, err := store.GetSessionLastRoute(ctx, 42, "conversation")
	require.NoError(t, err)
	require.Equal(t, &route, got)
}
