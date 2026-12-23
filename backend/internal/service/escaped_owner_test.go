//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// The first upstream attempt need not be the account stored in Redis. A slow
// owner C is skipped, the fast A fails, and only the slower B serves the turn.
func TestStickySuccessEscapedOwner(t *testing.T) {
	const a, b, c, d int64 = 1, 2, 3, 4
	for _, tc := range []struct {
		name, escape string
		status       int
		concurrent   int64
		want         int64
	}{
		{"ttft429", "ttft", 429, 0, b}, {"error503", "error", 503, 0, b},
		{"busy429", "busy", 429, 0, b}, {"circuit503", "circuit", 503, 0, b},
		{"onlySpillover", "ttft", 0, 0, c}, {"notForwardFailure", "ttft", 400, 0, c},
		{"concurrentRebind", "ttft", 429, d, d}, {"concurrentToFailed", "ttft", 503, a, a},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			group := int64(41)
			const name = "turns"
			const key = "openai:" + name
			var accounts []Account
			stats := &staticFirstTokenLatencyStatsCache{stats: map[int64]FirstTokenLatencyStats{}}
			for _, id := range []int64{a, b, c, d} {
				accounts = append(accounts, Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{group}})
				stats.stats[id] = FirstTokenLatencyStats{SampleCount: 24, UpdatedAt: time.Now(), PredictedMS: float64(id) * 20000, CircuitBroken: id == c && tc.escape == "circuit"}
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{key: c}}
			repo := &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyTotalDurationPriorityEnabled: "true"}}
			svc := &OpenAIGatewayService{
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cache: cache, cfg: &config.Config{},
				rateLimitService:   &RateLimitService{settingService: NewSettingService(repo, &config.Config{}), firstTokenLatencyStatsCache: stats},
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{c: tc.escape != "busy"}}),
				openaiAccountStats: newOpenAIAccountRuntimeStats(),
			}
			switch tc.escape {
			case "ttft":
				slow := 21000
				svc.openaiAccountStats.report(c, true, &slow)
			case "error":
				for i := 0; i < 5; i++ {
					svc.openaiAccountStats.report(c, false, nil)
				}
			}
			pick := func(ctx context.Context, exclude map[int64]struct{}) int64 {
				sel, _, err := svc.SelectAccountWithScheduler(ctx, &group, "", name, "gpt-5.1", exclude, OpenAIUpstreamTransportHTTPSSE, false)
				require.NoError(t, err)
				require.NotNil(t, sel)
				if sel.ReleaseFunc != nil {
					sel.ReleaseFunc()
				}
				return sel.Account.ID
			}
			ctx := WithStickySuccessOnly(context.Background())
			first := pick(ctx, nil)
			require.Equal(t, a, first)
			winner := first
			if tc.status != 0 {
				failure := &UpstreamFailoverError{StatusCode: tc.status}
				if tc.status == 400 {
					failure.Stage = GatewayFailureStageRequestCompatibility
				}
				svc.RecordStickyFailover(ctx, &group, name, first, failure)
				winner = pick(ctx, map[int64]struct{}{a: {}})
				require.Equal(t, b, winner)
			}
			require.Equal(t, c, cache.sessionBindings[key], "never publish an attempt before terminal success")
			if tc.concurrent != 0 {
				cache.sessionBindings[key] = tc.concurrent
			}
			require.NoError(t, svc.CommitOpenAISticky(ctx, &group, name, winner))
			next := pick(WithStickySuccessOnly(context.Background()), nil)
			t.Logf("C=3 first=%d status=%d success=%d binding=%d next=%d", first, tc.status, winner, cache.sessionBindings[key], next)
			require.Equal(t, tc.want, cache.sessionBindings[key])
			if tc.want != c {
				require.Equal(t, tc.want, next)
			}
		})
	}
}
