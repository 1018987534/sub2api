package repository

import (
	"context"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"sync"
	"testing"
	"time"
)

func TestAccountStabilitySharedAtomicDedupe(t *testing.T) {
	_, rdb, cache := newTotalLatencyTestCache(t)
	ctx := context.Background()
	other := &firstTokenLatencyStatsCache{rdb: rdb}
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- cache.RecordAccountStability(ctx, 1, "same", service.AccountStabilityFailure)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.NoError(t, other.RecordAccountStability(ctx, 1, "same", service.AccountStabilitySuccess))
	require.NoError(t, cache.RecordAccountStability(ctx, 1, "excluded", service.AccountStabilityExcluded))
	for i := 0; i < 19; i++ {
		require.NoError(t, other.RecordAccountStability(ctx, 1, fmt.Sprint("ok", i), service.AccountStabilitySuccess))
	}
	stats, err := other.GetAccountStabilityBatch(ctx, []int64{1, 2})
	require.NoError(t, err)
	require.EqualValues(t, 1, stats[1].FailureCount)
	require.EqualValues(t, 19, stats[1].SuccessCount)
	require.EqualValues(t, 1, stats[1].ExcludedCount)
	require.Equal(t, 6, stats[1].WindowHours)
	require.InDelta(t, 0.95, *stats[1].Rate(), 0.000001)
	require.Nil(t, stats[2].Rate())
}
func TestAccountStabilityRollingWindowsAndUnknown(t *testing.T) {
	_, rdb, cache := newTotalLatencyTestCache(t)
	ctx := context.Background()
	now := time.Now()
	keys := accountStabilityKeys(1)
	for i := 0; i < 20; i++ {
		require.NoError(t, recordAccountStabilityScript.Run(ctx, rdb, keys, now.Add(-7*time.Hour).UnixMilli(), fmt.Sprint("old", i), 1).Err())
	}
	require.NoError(t, cache.RecordAccountStability(ctx, 1, "current", service.AccountStabilityFailure))
	stats, err := cache.GetAccountStabilityBatch(ctx, []int64{1})
	require.NoError(t, err)
	require.Equal(t, 24, stats[1].WindowHours)
	require.EqualValues(t, 20, stats[1].SuccessCount)
	for i := 0; i < 19; i++ {
		require.NoError(t, cache.RecordAccountStability(ctx, 1, fmt.Sprint("new", i), service.AccountStabilitySuccess))
	}
	stats, err = cache.GetAccountStabilityBatch(ctx, []int64{1})
	require.NoError(t, err)
	require.Equal(t, 6, stats[1].WindowHours)
	require.EqualValues(t, 19, stats[1].SuccessCount)
	require.EqualValues(t, 1, stats[1].FailureCount)
	require.NoError(t, rdb.ZAdd(ctx, keys[1], redis.Z{Score: float64(now.Add(-25 * time.Hour).UnixMilli()), Member: "expired"}).Err())
	require.NoError(t, cache.RecordAccountStability(ctx, 1, "trim", service.AccountStabilityExcluded))
	require.False(t, rdb.ZScore(ctx, keys[1], "expired").Val() > 0)
	for _, key := range keys {
		require.Greater(t, rdb.TTL(ctx, key).Val(), 24*time.Hour)
	}
}
