package service

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/gin-gonic/gin"
)

// Keep this profile separate from the administrator's GPT scheduler settings.
// It uses the official continuous score, without fast/slow pools or probes.
func nonGPTSchedulingPlatform(platform string) bool {
	return platform != PlatformOpenAI && domain.IsConcretePlatform(platform)
}

func nonGPTSchedulerWeights() GatewayOpenAIWSSchedulerScoreWeightsView {
	return GatewayOpenAIWSSchedulerScoreWeightsView{
		Priority: 1, Load: 1, Queue: 0.7, ErrorRate: 0.8, TTFT: 4, UpstreamCost: 3,
	}
}

func mergeAccountSchedulerMetrics(a, b OpenAIAccountSchedulerMetricsSnapshot) OpenAIAccountSchedulerMetricsSnapshot {
	combined := OpenAIAccountSchedulerMetricsSnapshot{
		SelectTotal:              a.SelectTotal + b.SelectTotal,
		StickyPreviousHitTotal:   a.StickyPreviousHitTotal + b.StickyPreviousHitTotal,
		StickySessionHitTotal:    a.StickySessionHitTotal + b.StickySessionHitTotal,
		LoadBalanceSelectTotal:   a.LoadBalanceSelectTotal + b.LoadBalanceSelectTotal,
		AccountSwitchTotal:       a.AccountSwitchTotal + b.AccountSwitchTotal,
		SchedulerLatencyMsTotal:  a.SchedulerLatencyMsTotal + b.SchedulerLatencyMsTotal,
		RuntimeStatsAccountCount: a.RuntimeStatsAccountCount + b.RuntimeStatsAccountCount,
	}
	if combined.SelectTotal > 0 {
		total := float64(combined.SelectTotal)
		combined.SchedulerLatencyMsAvg = float64(combined.SchedulerLatencyMsTotal) / total
		combined.StickyHitRatio = (a.StickyHitRatio*float64(a.SelectTotal) + b.StickyHitRatio*float64(b.SelectTotal)) / total
		combined.AccountSwitchRate = float64(combined.AccountSwitchTotal) / total
		combined.LoadSkewAvg = (a.LoadSkewAvg*float64(a.SelectTotal) + b.LoadSkewAvg*float64(b.SelectTotal)) / total
	}
	return combined
}

// Equal official scores retain the native gateways' LRU/OAuth preferences.
// This also avoids pinning cold accounts to the smallest ID indefinitely.
func nonGPTCandidateBetter(a, b openAIAccountCandidateScore) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	if a.account.Priority != b.account.Priority {
		return a.account.Priority < b.account.Priority
	}
	if a.loadInfo.LoadRate != b.loadInfo.LoadRate {
		return a.loadInfo.LoadRate < b.loadInfo.LoadRate
	}
	if a.loadInfo.WaitingCount != b.loadInfo.WaitingCount {
		return a.loadInfo.WaitingCount < b.loadInfo.WaitingCount
	}
	if (a.account.LastUsedAt == nil) != (b.account.LastUsedAt == nil) {
		return a.account.LastUsedAt == nil
	}
	if a.account.LastUsedAt != nil && !a.account.LastUsedAt.Equal(*b.account.LastUsedAt) {
		return a.account.LastUsedAt.Before(*b.account.LastUsedAt)
	}
	if a.account.Platform == PlatformGemini && b.account.Platform == PlatformGemini && a.account.Type != b.account.Type {
		if a.account.Type == AccountTypeOAuth || b.account.Type == AccountTypeOAuth {
			return a.account.Type == AccountTypeOAuth
		}
	}
	return a.account.ID < b.account.ID
}

func nonGPTSchedulingRate(account *Account, now time.Time) (float64, bool) {
	if account == nil || !nonGPTSchedulingPlatform(account.Platform) {
		return 0, false
	}
	if rate, ok := openAIFreshUpstreamBillingRate(account, now); ok {
		return rate, rate >= 0 && !math.IsNaN(rate) && !math.IsInf(rate, 0)
	}
	rate := account.BillingRateMultiplier()
	return rate, rate >= 0 && !math.IsNaN(rate) && !math.IsInf(rate, 0)
}

func (s *RateLimitService) nonGPTAccountRuntimeStats() *openAIAccountRuntimeStats {
	if s == nil {
		return nil
	}
	s.nonGPTStatsOnce.Do(func() { s.nonGPTStats = newOpenAIAccountRuntimeStats() })
	return s.nonGPTStats
}

func (s *OpenAIGatewayService) accountSchedulerForPlatform(ctx context.Context, platform string) OpenAIAccountScheduler {
	if !nonGPTSchedulingPlatform(platform) {
		return s.getOpenAIAccountScheduler(ctx)
	}
	return s.getNonGPTAccountScheduler()
}

func (s *OpenAIGatewayService) getNonGPTAccountScheduler() OpenAIAccountScheduler {
	s.nonGPTSchedulerOnce.Do(func() {
		s.nonGPTScheduler = newDefaultOpenAIAccountScheduler(s, s.rateLimitService.nonGPTAccountRuntimeStats())
	})
	return s.nonGPTScheduler
}

// Candidates have already passed the owning gateway's eligibility checks.
// Reusing the official scorer here keeps routing, quota and privacy gates intact.
func (s *RateLimitService) nonGPTAccountOrder(ctx context.Context, platform string, accounts []*Account, loads map[int64]*AccountLoadInfo) []*Account {
	if !nonGPTSchedulingPlatform(platform) || len(accounts) == 0 {
		return nil
	}
	scheduler := &defaultOpenAIAccountScheduler{stats: s.nonGPTAccountRuntimeStats()}
	plan := scheduler.buildOpenAIAccountLoadPlan(ctx, OpenAIAccountScheduleRequest{Platform: platform, UseUpstreamTokenCost: true}, accounts, loads)
	ordered := make([]*Account, 0, len(plan.selectionOrder))
	for _, candidate := range plan.selectionOrder {
		ordered = append(ordered, candidate.account)
	}
	return ordered
}

func (s *RateLimitService) sortNonGPTAccountLoads(ctx context.Context, platform string, candidates []accountWithLoad) bool {
	if !nonGPTSchedulingPlatform(platform) {
		return false
	}
	accounts := make([]*Account, 0, len(candidates))
	loads := make(map[int64]*AccountLoadInfo, len(candidates))
	byID := make(map[int64]accountWithLoad, len(candidates))
	for _, candidate := range candidates {
		accounts = append(accounts, candidate.account)
		loads[candidate.account.ID] = candidate.loadInfo
		byID[candidate.account.ID] = candidate
	}
	for i, account := range s.nonGPTAccountOrder(ctx, platform, accounts, loads) {
		candidates[i] = byID[account.ID]
	}
	return true
}

type nonGPTForwardObservationKey struct{}

// Some validation-only callers use a nil Gemini service. Keep observation
// optional so these requests can still return before accessing dependencies.
func (s *GeminiMessagesCompatService) trackNonGPTForward(ctx context.Context, c *gin.Context, account *Account) (context.Context, func(*ForwardResult, error)) {
	var rateLimit *RateLimitService
	if s != nil {
		rateLimit = s.rateLimitService
	}
	return rateLimit.trackNonGPTForward(ctx, c, account)
}

func nonGPTUpstreamFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var failure *UpstreamFailoverError
	if errors.As(err, &failure) {
		outcome, _ := classifyAccountStability(failure.StatusCode, accountStabilityErrorText(failure.ResponseBody), failure.ConnectionResetBeforeOutput)
		return outcome == AccountStabilityFailure
	}
	_, _, streamFailure := OpenAIUpstreamStreamReadErrorDetails(err)
	var network net.Error
	return streamFailure || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &network)
}

// Converted protocols can call another Forward method. Only the outer attempt
// records a sample; client cancellations and local validation errors are ignored.
func (s *RateLimitService) trackNonGPTForward(ctx context.Context, c *gin.Context, account *Account) (context.Context, func(*ForwardResult, error)) {
	noop := func(*ForwardResult, error) {}
	if s == nil || account == nil || !nonGPTSchedulingPlatform(account.Platform) || ctx.Value(nonGPTForwardObservationKey{}) != nil {
		return ctx, noop
	}
	streamFloor := len(GetOpsStreamErrors(c))
	return context.WithValue(ctx, nonGPTForwardObservationKey{}, true), func(result *ForwardResult, err error) {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || (result != nil && result.ClientDisconnect) {
			return
		}
		stats := s.nonGPTAccountRuntimeStats()
		streamErrors := GetOpsStreamErrors(c)
		if streamFloor > len(streamErrors) {
			streamFloor = len(streamErrors)
		}
		for _, streamErr := range streamErrors[streamFloor:] {
			if streamErr.RequestScoped {
				return
			}
			if streamErr.AccountID != account.ID {
				continue
			}
			outcome, _ := classifyAccountStability(streamErr.IntendedStatus, streamErr.Code+" "+streamErr.Message, false)
			if outcome == AccountStabilityFailure {
				stats.report(account.ID, false, nil)
			}
			return
		}
		if err == nil && result != nil {
			var ttft *int
			if result.Stream {
				ttft = result.FirstTokenMs
			}
			stats.report(account.ID, true, ttft)
			return
		}
		if nonGPTUpstreamFailure(err) {
			stats.report(account.ID, false, nil)
		}
	}
}
