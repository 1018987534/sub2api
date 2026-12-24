package repository

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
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
