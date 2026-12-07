package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestInferenceHealthPersistsFailureUntilTwoCompletedProbes(t *testing.T) {
	mr, _, cache := newTotalLatencyTestCache(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mr.SetTime(now)
	key := service.InferenceHealthKey{AccountID: 12453, Model: "gpt-6.2-sol", Protocol: "responses"}
	first, err := cache.RecordInferenceFailure(ctx, key, "request-1", 502, 0)
	require.NoError(t, err)
	require.Equal(t, 1, first.FailureStreak)
	require.False(t, first.Blocks(now))
	duplicate, err := cache.RecordInferenceFailure(ctx, key, "request-1", 502, 0)
	require.NoError(t, err)
	require.Equal(t, 1, duplicate.FailureStreak)
	second, err := cache.RecordInferenceFailure(ctx, key, "request-2", 502, 0)
	require.NoError(t, err)
	require.Equal(t, 2, second.FailureStreak)
	require.True(t, second.Blocks(now))
	third, err := cache.RecordInferenceFailure(ctx, key, "request-3", 502, 0)
	require.NoError(t, err)
	require.True(t, third.Open)
	mr.SetTime(now.Add(90 * time.Second))
	shared, err := cache.GetInferenceHealth(ctx, []int64{12453})
	require.NoError(t, err)
	require.True(t, shared[12453][0].Blocks(now.Add(90*time.Second)))
	require.NoError(t, cache.RecordInferenceSuccess(ctx, key))
	shared, err = cache.GetInferenceHealth(ctx, []int64{12453})
	require.NoError(t, err)
	require.True(t, shared[12453][0].Open, "late user success must not clear a newer circuit")
	claims, err := cache.ClaimInferenceHealthProbes(ctx, 2, 45*time.Second)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	none, err := cache.ClaimInferenceHealthProbes(ctx, 2, 45*time.Second)
	require.NoError(t, err)
	require.Empty(t, none)
	state, err := cache.CompleteInferenceHealthProbe(ctx, claims[0], "success")
	require.NoError(t, err)
	require.True(t, state.Open)
	require.Equal(t, 1, state.RecoverySuccesses)
	mr.SetTime(now.Add(101 * time.Second))
	claims, err = cache.ClaimInferenceHealthProbes(ctx, 2, 45*time.Second)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	state, err = cache.CompleteInferenceHealthProbe(ctx, claims[0], "success")
	require.NoError(t, err)
	require.False(t, state.Open)
	require.False(t, state.Blocks(now.Add(101*time.Second)))
	require.Equal(t, 0, state.FailureStreak)
}

func TestInferenceHealthFencesExpiredLeaseAndNewFailure(t *testing.T) {
	mr, _, cache := newTotalLatencyTestCache(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mr.SetTime(now)
	key := service.InferenceHealthKey{AccountID: 1, Model: "gpt-6.2-sol", Protocol: "responses"}
	for i := 0; i < 3; i++ {
		_, err := cache.RecordInferenceFailure(ctx, key, fmt.Sprint(i), 502, 0)
		require.NoError(t, err)
	}
	mr.SetTime(now.Add(61 * time.Second))
	old, err := cache.ClaimInferenceHealthProbes(ctx, 1, time.Second)
	require.NoError(t, err)
	require.Len(t, old, 1)
	mr.SetTime(now.Add(63 * time.Second))
	newer, err := cache.ClaimInferenceHealthProbes(ctx, 1, 45*time.Second)
	require.NoError(t, err)
	require.Len(t, newer, 1)
	stale, err := cache.CompleteInferenceHealthProbe(ctx, old[0], "success")
	require.NoError(t, err)
	require.Zero(t, stale.AccountID)
	_, err = cache.RecordInferenceFailure(ctx, key, "newer-failure", 503, 0)
	require.NoError(t, err)
	stale, err = cache.CompleteInferenceHealthProbe(ctx, newer[0], "success")
	require.NoError(t, err)
	require.Zero(t, stale.AccountID)
	shared, err := cache.GetInferenceHealth(ctx, []int64{1})
	require.NoError(t, err)
	require.True(t, shared[1][0].Open)
	require.Zero(t, shared[1][0].RecoverySuccesses)
}

func TestInferenceHealthUnlistedDefersOnlyClaimedDimension(t *testing.T) {
	mr, _, cache := newTotalLatencyTestCache(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	mr.SetTime(now)
	key := service.InferenceHealthKey{AccountID: 1, Model: "fixture-unlisted", Protocol: "responses"}
	other := service.InferenceHealthKey{AccountID: 1, Model: "fixture-listed", Protocol: "responses"}
	for i := 0; i < 3; i++ {
		_, err := cache.RecordInferenceFailure(ctx, key, fmt.Sprint(i), 503, 0)
		require.NoError(t, err)
		_, err = cache.RecordInferenceFailure(ctx, other, fmt.Sprint(i), 502, 3*time.Minute)
		require.NoError(t, err)
	}
	mr.SetTime(now.Add(61 * time.Second))
	claims, err := cache.ClaimInferenceHealthProbes(ctx, 2, 45*time.Second)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, key, claims[0].InferenceHealthKey)
	state, err := cache.CompleteInferenceHealthProbe(ctx, claims[0], "model_not_listed")
	require.NoError(t, err)
	require.True(t, state.Open)
	require.Equal(t, 3, state.FailureStreak)
	require.Equal(t, claims[0].LastFailureAt, state.LastFailureAt)
	require.Equal(t, claims[0].Generation, state.Generation)
	require.True(t, state.LastSuccessAt.IsZero())
	require.Zero(t, state.RecoverySuccesses)
	require.Empty(t, state.LeaseToken)
	require.True(t, state.NextProbeAt.After(now.Add(61*time.Second)))
	all, err := cache.GetInferenceHealth(ctx, []int64{key.AccountID})
	require.NoError(t, err)
	require.Len(t, all[key.AccountID], 2)
	for _, state := range all[key.AccountID] {
		if state.InferenceHealthKey == other {
			require.Equal(t, 502, state.StatusCode)
			require.Equal(t, 3, state.FailureStreak)
			require.True(t, state.Open)
			require.WithinDuration(t, now.Add(3*time.Minute), state.NextProbeAt, time.Millisecond)
		}
	}
}

func TestInferenceHealthFailureBackoffAndDimensions(t *testing.T) {
	mr, _, cache := newTotalLatencyTestCache(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mr.SetTime(now)
	key := service.InferenceHealthKey{AccountID: 1, Model: "gpt-6.2-sol", Protocol: "responses"}
	for i := 0; i < 3; i++ {
		_, err := cache.RecordInferenceFailure(ctx, key, fmt.Sprint(i), 502, 0)
		require.NoError(t, err)
	}
	other := key
	other.Protocol = "chat_completions"
	state, err := cache.RecordInferenceFailure(ctx, other, "a", 502, 0)
	require.NoError(t, err)
	require.False(t, state.Open)
	other = key
	other.Model = "gpt-6.1-sol"
	state, err = cache.RecordInferenceFailure(ctx, other, "a", 502, 0)
	require.NoError(t, err)
	require.False(t, state.Open)
	mr.SetTime(now.Add(61 * time.Second))
	claims, err := cache.ClaimInferenceHealthProbes(ctx, 2, 45*time.Second)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	state, err = cache.CompleteInferenceHealthProbe(ctx, claims[0], "failure")
	require.NoError(t, err)
	require.WithinDuration(t, now.Add(181*time.Second), state.NextProbeAt, time.Millisecond)
	mr.SetTime(now.Add(182 * time.Second))
	claims, err = cache.ClaimInferenceHealthProbes(ctx, 2, 45*time.Second)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	state, err = cache.CompleteInferenceHealthProbe(ctx, claims[0], "failure")
	require.NoError(t, err)
	require.WithinDuration(t, now.Add(482*time.Second), state.NextProbeAt, time.Millisecond)
}

func TestInferenceHealthConcurrentClaimIsExclusive(t *testing.T) {
	mr, _, cache := newTotalLatencyTestCache(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mr.SetTime(now)
	key := service.InferenceHealthKey{AccountID: 1, Model: "gpt-6.2-sol", Protocol: "responses"}
	for i := 0; i < 3; i++ {
		_, err := cache.RecordInferenceFailure(ctx, key, fmt.Sprint(i), 502, 0)
		require.NoError(t, err)
	}
	mr.SetTime(now.Add(61 * time.Second))
	var wg sync.WaitGroup
	results := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claims, err := cache.ClaimInferenceHealthProbes(ctx, 1, 45*time.Second)
			if err != nil {
				results <- 100
			} else {
				results <- len(claims)
			}
		}()
	}
	wg.Wait()
	close(results)
	total := 0
	for count := range results {
		total += count
	}
	require.Equal(t, 1, total)
}
