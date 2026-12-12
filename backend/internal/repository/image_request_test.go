package repository

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestImageRequestRedisRetryOwnershipAndDeadline(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	gateway := func() *service.OpenAIGatewayService {
		return service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, NewGatewayCache(client), &config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	}
	a, b := gateway(), gateway()
	ctx := context.Background()
	begin := func(g *service.OpenAIGatewayService) *service.ImageRequestLease {
		l, r, err := g.BeginImageRequest(ctx, "test", "legacy", "", 1)
		require.NoError(t, err)
		require.Nil(t, r)
		require.NotNil(t, l)
		return l
	}
	l := begin(a)
	require.True(t, l.Renew(ctx))
	l.PreferAlternativeTo(11)
	l.Finish(ctx, service.ImageFailed, nil)
	for i := range 2 {
		server.FastForward(10 * time.Second)
		l = begin(b)
		require.Contains(t, l.PreviousFailures(), int64(11))
		other, replay, err := a.BeginImageRequest(ctx, "test", "legacy", "", 1)
		require.NoError(t, err)
		require.Nil(t, other)
		require.Equal(t, service.ImageProcessing, replay.State)
		l.Finish(ctx, "", nil) // no viable account, no dispatch
		left := server.TTL(imageRequestPrefix + "test")
		require.Positive(t, left)
		require.LessOrEqual(t, left, time.Duration(2-i)*10*time.Second)
	}
	server.FastForward(11 * time.Second)
	l = begin(a)
	require.Empty(t, l.PreviousFailures())
	require.True(t, l.Renew(ctx))
	l.Finish(ctx, service.ImageDelivered, []byte(`{"data":[{"url":"test"}]}`))
	for _, tc := range []struct {
		g     *service.OpenAIGatewayService
		state string
	}{{a, service.ImageDelivered}, {b, service.ImageUnavailable}} {
		other, replay, err := tc.g.BeginImageRequest(ctx, "test", "legacy", "", 1)
		require.NoError(t, err)
		require.Nil(t, other)
		require.Equal(t, tc.state, replay.State)
	}
	require.NoError(t, client.Close())
	lease, _, err := a.BeginImageRequest(ctx, "uncached", "legacy", "", 1)
	require.Error(t, err)
	require.Nil(t, lease, "do not dispatch independently if the shared journal fails")
}

func TestImageRequestRedisSingleOwnerFixedExpiryAndLegacy(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &gatewayCache{rdb: client}
	ctx := context.Background()
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value, _, err := cache.ClaimImageRequest(ctx, "image", "old", "processing:a", time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			if value == "" {
				wins.Add(1)
			} else if value != "processing:a" {
				t.Error(value)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, wins.Load())
	transition := func(claim, next string) bool {
		ok, err := cache.TransitionImageRequest(ctx, "image", claim, next, time.Minute)
		require.NoError(t, err)
		return ok
	}
	require.False(t, transition("processing:b", ""))
	require.True(t, transition("processing:a", service.ImageTimeout+":a"))
	for i := 1; i <= 2; i++ {
		server.FastForward(25 * time.Second)
		value, left, err := cache.ClaimImageRequest(ctx, "image", "old", "processing:b", time.Hour)
		require.NoError(t, err)
		require.Equal(t, "timeout:a", value)
		require.Equal(t, time.Minute-time.Duration(i)*25*time.Second, left)
	}
	server.FastForward(11 * time.Second)
	value, _, err := cache.ClaimImageRequest(ctx, "image", "old", "processing:b", time.Hour)
	require.NoError(t, err)
	require.Empty(t, value)
	require.False(t, transition("processing:a", ""))
	require.True(t, transition("processing:b", ""))
	require.NoError(t, client.SAdd(ctx, openAIRequestFailoverPrefix+"old", 8).Err())
	require.NoError(t, client.Expire(ctx, openAIRequestFailoverPrefix+"old", time.Minute).Err())
	server.FastForward(30 * time.Second)
	value, left, err := cache.ClaimImageRequest(ctx, "image", "old", "processing:c", time.Hour)
	require.NoError(t, err)
	require.Equal(t, "uncertain:", value)
	require.Equal(t, 30*time.Second, left)
	require.Equal(t, left, server.TTL(openAIRequestFailoverPrefix+"old"))
}
