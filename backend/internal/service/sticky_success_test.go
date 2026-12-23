//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestStickySuccessCommitScope(t *testing.T) {
	for _, tt := range []struct {
		name                            string
		initial, mark, concurrent, want int64
		write                           bool
	}{
		{name: "temporary spillover keeps original", initial: 1, mark: 2, want: 1},
		{name: "confirmed failed route can move", initial: 1, mark: 1, want: 2, write: true},
		{name: "concurrent replacement survives successful failover", initial: 1, mark: 1, concurrent: 3, want: 3},
		{name: "empty session binds only after success", want: 2, write: true},
		{name: "newer session survives even when it points to the failed account", mark: 1, concurrent: 1, want: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{}}
			ctx := WithStickySuccessOnly(context.Background())
			group := int64(41)
			key := "gateway:test"
			if tt.initial > 0 {
				cache.sessionBindings[key] = tt.initial
			}
			observeSticky(ctx, &group, key, tt.initial)
			failure := &UpstreamFailoverError{StatusCode: 503}
			recordStickyFailover(ctx, &group, key, tt.mark, failure)
			// Neither a local veto nor another group's failure authorizes a move.
			other := group + 1
			recordStickyFailover(ctx, &other, key, tt.initial, failure)
			recordStickyFailover(ctx, &group, key, tt.initial, &UpstreamFailoverError{Stage: GatewayFailureStageRequestCompatibility})
			require.Equal(t, tt.initial, cache.sessionBindings[key])
			if tt.concurrent > 0 {
				cache.sessionBindings[key] = tt.concurrent
			}
			wrote, _, err := commitServedSticky(ctx, cache, &group, key, key, 2, nil, time.Hour)
			require.NoError(t, err)
			require.Equal(t, tt.write, wrote)
			require.Equal(t, tt.want, cache.sessionBindings[key])
		})
	}
}

func TestStickySuccessLegacyFallbackAndWSTurns(t *testing.T) {
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:old": 1}}
	svc := &OpenAIGatewayService{cache: cache}
	ctx := WithWSStickySuccessOnly(context.Background(), withOpenAILegacySessionHash(context.Background(), "old"))
	id, err := svc.getStickySessionAccountID(ctx, nil, "current")
	require.NoError(t, err)
	require.Equal(t, int64(1), id)
	require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, nil, "current", 2))
	require.NoError(t, svc.CommitOpenAISticky(ctx, nil, "current", 2)) // price-only spillover
	require.NotContains(t, cache.sessionBindings, "openai:current")
	svc.RecordStickyFailover(ctx, nil, "current", 1, &UpstreamFailoverError{StatusCode: 503})
	require.NoError(t, svc.CommitOpenAISticky(ctx, nil, "current", 2))
	require.Equal(t, int64(2), cache.sessionBindings["openai:old"])
	require.Equal(t, int64(2), cache.sessionBindings["openai:current"])
	// The next turn can fail back. A concurrent rebind blocks BOTH writes.
	svc.RecordStickyFailover(ctx, nil, "current", 2, &UpstreamFailoverError{StatusCode: 502})
	cache.sessionBindings["openai:current"] = 3
	require.NoError(t, svc.CommitOpenAISticky(ctx, nil, "current", 1))
	require.Equal(t, int64(3), cache.sessionBindings["openai:current"])
	require.Equal(t, int64(2), cache.sessionBindings["openai:old"])
}

func TestStickySuccessDeepSeekFirstAttempt(t *testing.T) {
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	accounts := []Account{
		{ID: 1, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, RateMultiplier: floatPtr(1)},
		{ID: 2, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, RateMultiplier: floatPtr(0.1)},
	}
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:s": 2}}
	svc := &OpenAIGatewayService{accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cfg: &config.Config{}, cache: cache, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("false")}
	pick := func(ctx context.Context, excluded map[int64]struct{}) int64 {
		sel, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, nil, "", "s", "deepseek-flash", excluded, OpenAIUpstreamTransportAny, "", false, false, true, PlatformDeepseek)
		require.NoError(t, err)
		require.NotNil(t, sel)
		if sel.ReleaseFunc != nil {
			defer sel.ReleaseFunc()
		}
		return sel.Account.ID
	}
	ctx := WithStickySuccessOnly(context.Background())
	require.Equal(t, int64(2), pick(ctx, nil))
	svc.RecordStickyFailover(ctx, nil, "s", 2, &UpstreamFailoverError{StatusCode: 503})
	require.Equal(t, int64(1), pick(ctx, map[int64]struct{}{2: {}}))
	require.Equal(t, int64(2), cache.sessionBindings["openai:s"], "an exhausted request must not publish the tentative choice")
	require.NoError(t, svc.CommitOpenAISticky(ctx, nil, "s", 1))
	require.Equal(t, int64(1), pick(WithStickySuccessOnly(context.Background()), nil))
}

func TestStickySuccessInvalidationAndConcurrentOwner(t *testing.T) {
	for _, concurrent := range []bool{false, true} {
		for _, antigravity := range []bool{false, true} {
			ctx := WithStickySuccessOnly(context.Background())
			group := int64(42)
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"s": 1}}
			gw := &GatewayService{cache: cache}
			observeSticky(ctx, &group, "gateway:s", 1)
			if concurrent {
				cache.sessionBindings["s"] = 3
			}
			if antigravity {
				clearRateLimitedSticky(ctx, cache, group, "s", 1)
			} else {
				gw.clearUnavailableSticky(ctx, &group, "s", 1)
				// Clearing a stale route alone is not a failed forward.
				gw.RecordStickyFailover(ctx, &group, "s", 1, &UpstreamFailoverError{StatusCode: 503})
			}
			require.NoError(t, gw.BindStickySessionUnlessRebound(ctx, &group, "s", 2, nil))
			want := int64(2)
			if concurrent {
				want = 3
			}
			require.Equal(t, want, cache.sessionBindings["s"])
		}
	}
}

func TestStickySuccessBeforeWeightedTopK(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	group := int64(44)
	accounts := []Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{group}},
		{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{group}, Priority: 100},
	}
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 10
	svc := &OpenAIGatewayService{accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cfg: cfg, cache: &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:w": 2}}, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true", "true"), concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
	selection, decision, err := svc.SelectAccountWithScheduler(WithStickySuccessOnly(context.Background()), &group, "", "w", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	if selection.ReleaseFunc != nil {
		defer selection.ReleaseFunc()
	}
	require.Equal(t, int64(2), selection.Account.ID)
	require.True(t, decision.StickySessionHit)
}
