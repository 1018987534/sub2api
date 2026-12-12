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
			ok, err := cache.ClaimOpenAIRequestAccount(ctx, "request-a", id, "first", 30*time.Minute)
			if err != nil || !ok {
				t.Errorf("claim %d: %t %v", id, ok, err)
				return
			}
			errors <- cache.FinishOpenAIRequestAccount(ctx, "request-a", id, "first", true, 30*time.Minute)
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
	ok, err := cache.ClaimOpenAIRequestAccount(ctx, "request-a", 1, "another", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.FinishOpenAIRequestAccount(ctx, "request-a", 1, "another", true, time.Minute))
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
			claimed, err := cache.ClaimOpenAIRequestAccount(context.Background(), "request-a", 1, "owner", time.Minute)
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
	require.NoError(t, cache.FinishOpenAIRequestAccount(context.Background(), "request-a", 1, "owner", false, time.Minute))
	claimed, err := cache.ClaimOpenAIRequestAccount(context.Background(), "request-a", 1, "owner", time.Minute)
	require.NoError(t, err)
	require.True(t, claimed)
}

func TestOpenAIRequestFailoverCacheIndependentOwnersAndReadDoesNotRenew(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &gatewayCache{rdb: client}
	ctx := context.Background()
	claim := func(id int64, owner string, want bool) {
		t.Helper()
		ok, err := cache.ClaimOpenAIRequestAccount(ctx, "active", id, owner, 30*time.Minute)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	claim(1, "first", true)
	require.NoError(t, cache.FinishOpenAIRequestAccount(ctx, "active", 1, "first", true, 30*time.Minute))
	claim(1, "second", true)
	server.FastForward(20 * time.Minute)
	ids, err := cache.GetOpenAIRequestFailedAccounts(ctx, "active")
	require.NoError(t, err)
	require.Equal(t, []int64{1}, ids)
	claim(1, "blocked", false)
	claim(2, "other", true)
	server.FastForward(11 * time.Minute)
	ids, err = cache.GetOpenAIRequestFailedAccounts(ctx, "active")
	require.NoError(t, err)
	require.Empty(t, ids)
	claim(1, "third", true)
	require.NoError(t, cache.FinishOpenAIRequestAccount(ctx, "active", 1, "second", true, time.Minute))
	require.NoError(t, cache.ClearOpenAIRequestFailedAccounts(ctx, "active"))
	claim(1, "blocked", false)
	claim(2, "blocked", false)
	require.NoError(t, client.SAdd(ctx, openAIRequestFailoverPrefix+"active", 3).Err())
	require.NoError(t, client.Expire(ctx, openAIRequestFailoverPrefix+"active", time.Minute).Err())
	claim(3, "legacy", false)
	server.FastForward(61 * time.Second)
	claim(3, "after-expiry", true)
}
