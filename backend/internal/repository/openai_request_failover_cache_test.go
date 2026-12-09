package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestOpenAIRequestFailoverCacheAtomicMergeAndExpiry(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &gatewayCache{rdb: client}
	ctx := context.Background()
	errors := make(chan error, 50)
	var wg sync.WaitGroup
	for id := int64(1); id <= 50; id++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errors <- cache.AddOpenAIRequestFailedAccount(ctx, "request-a", id, 30*time.Minute)
		}()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	other := &gatewayCache{rdb: client}
	ids, err := other.GetOpenAIRequestFailedAccounts(ctx, "request-a")
	require.NoError(t, err)
	require.Len(t, ids, 50)
	isolation, err := other.GetOpenAIRequestFailedAccounts(ctx, "request-b")
	require.NoError(t, err)
	require.Empty(t, isolation)
	server.FastForward(31 * time.Minute)
	ids, err = other.GetOpenAIRequestFailedAccounts(ctx, "request-a")
	require.NoError(t, err)
	require.Empty(t, ids)
	require.NoError(t, cache.AddOpenAIRequestFailedAccount(ctx, "request-a", 1, time.Minute))
	require.NoError(t, other.ClearOpenAIRequestFailedAccounts(ctx, "request-a"))
	ids, err = cache.GetOpenAIRequestFailedAccounts(ctx, "request-a")
	require.NoError(t, err)
	require.Empty(t, ids)
}

func TestOpenAIRequestFailoverCacheConcurrentReservation(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &gatewayCache{rdb: client}
	results := make(chan bool, 50)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := cache.ClaimOpenAIRequestAccount(context.Background(), "request-a", 1, time.Minute)
			require.NoError(t, err)
			results <- claimed
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for claimed := range results {
		if claimed {
			winners++
		}
	}
	require.Equal(t, 1, winners)
	require.NoError(t, cache.ReleaseOpenAIRequestAccount(context.Background(), "request-a", 1))
	claimed, err := cache.ClaimOpenAIRequestAccount(context.Background(), "request-a", 1, time.Minute)
	require.NoError(t, err)
	require.True(t, claimed)
}

func TestOpenAIRequestFailoverCacheActivityExtendsExpiry(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &gatewayCache{rdb: client}
	ctx := context.Background()
	claimed, err := cache.ClaimOpenAIRequestAccount(ctx, "active", 1, 30*time.Minute)
	require.NoError(t, err)
	require.True(t, claimed)
	for range 3 {
		server.FastForward(20 * time.Minute)
		ids, err := cache.GetOpenAIRequestFailedAccounts(ctx, "active")
		require.NoError(t, err)
		require.Equal(t, []int64{1}, ids)
	}
	server.FastForward(31 * time.Minute)
	ids, err := cache.GetOpenAIRequestFailedAccounts(ctx, "active")
	require.NoError(t, err)
	require.Empty(t, ids)
}
