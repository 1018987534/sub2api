package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
)

const (
	firstTokenPriorityMinimumSamples = 20
	firstTokenPriorityFreshFor       = 6 * time.Hour
	firstTokenPriorityFastThreshold  = 30_000.0
	firstTokenPriorityProbeBase      = 2 * time.Minute
	firstTokenPriorityRecoveryProbe  = 30 * time.Second
	firstTokenPriorityProbeMax       = 6 * time.Hour
	firstTokenPriorityProbeLease     = 10 * time.Minute
	firstTokenPriorityManualProbeTTL = 10 * time.Minute
	firstTokenLatencyHiddenAccount   = "plus-xiaobaishu 生图"
	firstTokenLatencyHiddenGroup     = "PRO 监控专用"
)

var (
	ErrFirstTokenManualProbeUnavailable = errors.New("total-duration manual probe is unavailable")
	ErrFirstTokenManualProbeIneligible  = errors.New("account is not eligible for total-duration probing")
)

type firstTokenRankedAccount struct {
	id       int64
	stats    FirstTokenLatencyStats
	known    bool
	original int
}

type firstTokenProbeEligibilityContextKey struct{}

// WithFirstTokenProbeEligibility marks whether the current request can produce
// a completed streaming duration sample. Non-stream requests must not consume
// the shared probe lease because they cannot advance recovery confirmation.
func WithFirstTokenProbeEligibility(ctx context.Context, eligible bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, firstTokenProbeEligibilityContextKey{}, eligible)
}

func firstTokenProbeEligible(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	eligible, ok := ctx.Value(firstTokenProbeEligibilityContextKey{}).(bool)
	return ok && eligible
}

// firstTokenProbeAllowedForNewScheduling keeps adaptive probes out of an
// existing sticky session or previous-response chain. A probe may reorder only
// a fresh account assignment, where no affinity binding is already known.
func firstTokenProbeAllowedForNewScheduling(eligible bool, stickyAccountID, stickyPreviousAccountID int64) bool {
	return eligible && stickyAccountID <= 0 && stickyPreviousAccountID <= 0
}

type AccountFirstTokenLatencyMetric struct {
	StabilityRate                *float64                        `json:"stability_rate"`
	StabilitySuccessCount        int64                           `json:"stability_success_count"`
	StabilityFailureCount        int64                           `json:"stability_failure_count"`
	StabilityExcludedCount       int64                           `json:"stability_excluded_count"`
	StabilityWindowHours         int                             `json:"stability_window_hours"`
	StabilityReliable            bool                            `json:"stability_reliable"`
	AccountID                    int64                           `json:"account_id"`
	AccountName                  string                          `json:"account_name"`
	RequestedModel               string                          `json:"requested_model,omitempty"`
	ReasoningEffort              string                          `json:"reasoning_effort,omitempty"`
	PredictedMS                  float64                         `json:"predicted_ms"`
	NormalTotalMS                float64                         `json:"normal_total_ms"`
	P50MS                        float64                         `json:"p50_ms"`
	P90MS                        float64                         `json:"p90_ms"`
	HasPrediction                bool                            `json:"has_prediction"`
	IsFastPool                   bool                            `json:"is_fast_pool"`
	CircuitBroken                bool                            `json:"circuit_broken"`
	SchedulingRateMultiplier     *float64                        `json:"scheduling_rate_multiplier"`
	EffectiveInputRateMultiplier *float64                        `json:"effective_input_rate_multiplier"`
	Groups                       []AccountFirstTokenLatencyGroup `json:"groups"`
	SampleCount                  int64                           `json:"sample_count"`
	WindowHours                  int                             `json:"window_hours"`
	UpdatedAt                    time.Time                       `json:"updated_at"`
	SlowStreak                   int                             `json:"slow_streak"`
	RecoveryFastStreak           int                             `json:"recovery_fast_streak"`
	ProbeIntervalSeconds         int64                           `json:"probe_interval_seconds"`
	CacheRate                    *float64                        `json:"cache_rate"`
	CacheReadTokens              int64                           `json:"cache_read_tokens"`
	CacheRateDenominator         int64                           `json:"cache_rate_denominator"`
}

type AccountFirstTokenLatencyGroup struct {
	IntelligenceFallback     bool     `json:"intelligence_fallback,omitempty"`
	FallbackModels           []string `json:"fallback_models,omitempty"`
	GroupID                  int64    `json:"group_id"`
	GroupName                string   `json:"group_name"`
	IntelligenceBlocked      bool     `json:"intelligence_blocked,omitempty"`
	IntelligenceExempt       bool     `json:"intelligence_exempt,omitempty"`
	CostEffectivenessEnabled bool     `json:"cost_effectiveness_enabled"`
}

// AccountCacheRateMinContextTokens excludes short, often one-off requests from
// account cache-rate statistics. Context includes uncached input, cache creation,
// and cache reads, so a high cache hit rate never makes a long request look short.
const AccountCacheRateMinContextTokens int64 = 16_384

// AccountCacheStats is the rolling cache-token aggregate for requests meeting
// AccountCacheRateMinContextTokens. The denominator is uncached input plus cache
// creation and cache reads. A zero denominator means no qualifying samples.
type AccountCacheStats struct {
	CacheReadTokens      int64
	CacheRateDenominator int64
}

// AccountCacheStatsProvider is optional so existing test doubles and other
// UsageLogRepository implementations remain compatible.
type AccountCacheStatsProvider interface {
	GetAccountCacheStatsBatch(ctx context.Context, accountIDs []int64, startTime, endTime time.Time) (map[int64]AccountCacheStats, error)
}

// FirstTokenManualProbeCache adds an administrator-requested probe queue on top
// of the normal adaptive cadence without widening the hot-path cache contract.
type FirstTokenManualProbeCache interface {
	RequestManualProbe(ctx context.Context, accountID int64, ttl time.Duration) error
	TryClaimManualProbe(ctx context.Context, accountIDs []int64, lease time.Duration) (int64, bool, error)
}

// FirstTokenManualProbeQueue lets the scheduler inspect pending admin work
// without consuming it before the account has passed validation and acquired a slot.
type FirstTokenManualProbeQueue interface {
	FirstTokenManualProbeCache
	PendingManualProbeAccountIDs(ctx context.Context) ([]int64, error)
}

func isFirstTokenPriorityAccount(account *Account) bool {
	return account != nil && account.Platform == PlatformOpenAI && account.Type == AccountTypeAPIKey && account.IsActive() && account.Schedulable
}

func requestedReasoningEffortForScheduling(ctx context.Context) string {
	if effort := RequestedReasoningEffortFromContext(ctx); effort != nil {
		return *effort
	}
	return ""
}

func firstTokenStatsForRequest(ctx context.Context, cache FirstTokenLatencyStatsCache, accountIDs []int64, req *OpenAIAccountScheduleRequest) (map[int64]FirstTokenLatencyStats, error) {
	// Total-duration pool state is deliberately account-scoped. The request
	// model and reasoning effort remain useful for usage/audit records, but must
	// not fragment the scheduler's rolling sample set.
	_ = req
	if cache == nil {
		return map[int64]FirstTokenLatencyStats{}, nil
	}
	return cache.GetStatsBatch(ctx, accountIDs)
}

func claimFirstTokenProbeForRequest(ctx context.Context, cache FirstTokenLatencyStatsCache, accountID int64, req *OpenAIAccountScheduleRequest, lease time.Duration) (bool, error) {
	_ = req
	return cache.TryClaimProbe(ctx, accountID, lease)
}

func tryClaimManualProbeForRequest(ctx context.Context, cache FirstTokenLatencyStatsCache, legacy FirstTokenManualProbeCache, accountIDs []int64, req *OpenAIAccountScheduleRequest) (int64, bool, error) {
	_ = cache
	_ = req
	if legacy == nil {
		return 0, false, nil
	}
	return legacy.TryClaimManualProbe(ctx, accountIDs, firstTokenPriorityProbeLease)
}

func (s *RateLimitService) AccountFirstTokenLatencyMetrics(ctx context.Context, accounts []Account) ([]AccountFirstTokenLatencyMetric, error) {
	if s == nil || s.firstTokenLatencyStatsCache == nil || len(accounts) == 0 {
		return []AccountFirstTokenLatencyMetric{}, nil
	}
	now := time.Now()
	eligible := make([]Account, 0, len(accounts))
	accountIDs := make([]int64, 0, len(accounts))
	for _, account := range accounts {
		visible := account
		// Keep intelligence-paused accounts and their existing metrics visible in
		// the admin pool view. This copy is for display only, never for scheduling.
		if strings.HasPrefix(account.TempUnschedulableReason, "intelligence:") {
			visible.TempUnschedulableUntil = nil
		}
		if !isFirstTokenPriorityAccount(&account) || !visible.IsSchedulable() {
			continue
		}
		eligible = append(eligible, account)
		accountIDs = append(accountIDs, account.ID)
	}
	stats, err := firstTokenStatsForRequest(ctx, s.firstTokenLatencyStatsCache, accountIDs, nil)
	if err != nil {
		return nil, err
	}
	stabilityStats := s.accountStabilityStats(ctx, accountIDs)
	cacheStats := make(map[int64]AccountCacheStats)
	if provider, ok := s.usageRepo.(AccountCacheStatsProvider); ok {
		cacheStats, err = provider.GetAccountCacheStatsBatch(ctx, accountIDs, now.Add(-24*time.Hour), now)
		if err != nil {
			return nil, err
		}
	}
	fastestMS := 0.0
	for _, stat := range stats {
		if stat.PredictedMS > 0 && (fastestMS == 0 || stat.PredictedMS < fastestMS) {
			fastestMS = stat.PredictedMS
		}
	}
	accountByID := make(map[int64]*Account, len(eligible))
	for index := range eligible {
		accountByID[eligible[index].ID] = &eligible[index]
	}
	inputs := make([]struct {
		account *Account
		stat    FirstTokenLatencyStats
	}, 0, len(eligible))
	for _, account := range eligible {
		inputs = append(inputs, struct {
			account *Account
			stat    FirstTokenLatencyStats
		}{account: accountByID[account.ID], stat: stats[account.ID]})
	}
	metrics := make([]AccountFirstTokenLatencyMetric, 0, len(inputs))
	prioritySettings := s.fastPoolPrioritySettings(ctx)
	for _, input := range inputs {
		account := input.account
		if strings.EqualFold(strings.TrimSpace(account.Name), firstTokenLatencyHiddenAccount) {
			continue
		}
		accountCache := cacheStats[account.ID]
		groups, belongsToSchedulableGroup := firstTokenLatencyMetricGroups(account, accountCache, now)
		if !belongsToSchedulableGroup {
			continue
		}
		for i := range groups {
			if prioritySettings.CostEffectivenessEnabled(groups[i].GroupID) {
				groups[i].CostEffectivenessEnabled = true
				groups[i].IntelligenceBlocked = intelligenceIsolationActive(account, now)
				groups[i].IntelligenceExempt = false
			}
		}
		stat := input.stat
		hasPrediction := stat.PredictedMS > 0
		var schedulingRateMultiplier *float64
		if rate, found := openAIFreshUpstreamBillingRate(account, now); found {
			schedulingRateMultiplier = &rate
		}
		cacheRate := 1.0
		if accountCache.CacheRateDenominator > 0 {
			cacheRate = float64(accountCache.CacheReadTokens) / float64(accountCache.CacheRateDenominator)
		}
		metrics = append(metrics, AccountFirstTokenLatencyMetric{
			AccountID:                    account.ID,
			StabilityRate:                stabilityStats[account.ID].Rate(),
			StabilitySuccessCount:        stabilityStats[account.ID].SuccessCount,
			StabilityFailureCount:        stabilityStats[account.ID].FailureCount,
			StabilityExcludedCount:       stabilityStats[account.ID].ExcludedCount,
			StabilityWindowHours:         stabilityStats[account.ID].WindowHours,
			StabilityReliable:            stabilityStats[account.ID].Reliable(),
			AccountName:                  account.Name,
			PredictedMS:                  stat.PredictedMS,
			NormalTotalMS:                stat.PredictedMS,
			P50MS:                        stat.P50MS,
			P90MS:                        stat.P90MS,
			HasPrediction:                hasPrediction,
			IsFastPool:                   firstTokenPriorityStatsFast(stat, now),
			CircuitBroken:                stat.CircuitBroken,
			SchedulingRateMultiplier:     schedulingRateMultiplier,
			EffectiveInputRateMultiplier: effectiveInputRateMultiplier(schedulingRateMultiplier, accountCache),
			Groups:                       groups,
			SampleCount:                  stat.SampleCount,
			WindowHours:                  stat.WindowHours,
			UpdatedAt:                    stat.UpdatedAt,
			SlowStreak:                   stat.SlowStreak,
			RecoveryFastStreak:           stat.RecoveryFastStreak,
			ProbeIntervalSeconds:         int64(firstTokenPriorityProbeInterval(stat, fastestMS).Seconds()),
			CacheRate:                    &cacheRate,
			CacheReadTokens:              accountCache.CacheReadTokens,
			CacheRateDenominator:         accountCache.CacheRateDenominator,
		})
	}
	sort.SliceStable(metrics, func(i, j int) bool {
		if metrics[i].HasPrediction != metrics[j].HasPrediction {
			return metrics[i].HasPrediction
		}
		if metrics[i].PredictedMS == metrics[j].PredictedMS {
			return metrics[i].AccountID < metrics[j].AccountID
		}
		return metrics[i].PredictedMS < metrics[j].PredictedMS
	})
	return metrics, nil
}

func firstTokenLatencyMetricGroups(account *Account, cacheStats AccountCacheStats, now time.Time) ([]AccountFirstTokenLatencyGroup, bool) {
	if account == nil {
		return []AccountFirstTokenLatencyGroup{}, false
	}
	groupByID := make(map[int64]*Group, len(account.Groups)+len(account.AccountGroups))
	membershipIDs := make(map[int64]struct{}, len(account.GroupIDs)+len(account.AccountGroups))
	includeGroup := func(group *Group) bool {
		if group == nil ||
			strings.EqualFold(strings.TrimSpace(group.Name), firstTokenLatencyHiddenGroup) ||
			(group.Status != "" && group.Status != StatusActive) ||
			(group.Platform != "" && group.Platform != PlatformOpenAI) {
			return false
		}
		if validEnabledGroupMinCacheRate(group.MinCacheRate) && groupCacheRateBelowMinimum(cacheStats, group.MinCacheRate) {
			return false
		}
		reports := PreviewProfitAdmission([]ProfitPreviewGroupInput{{
			Group:    group,
			Accounts: []*Account{account},
		}}, now)
		return len(reports) == 1 && len(reports[0].Verdicts) == 1 &&
			reports[0].Verdicts[0].Class == ProfitPreviewClassAdmitted
	}
	for _, group := range account.Groups {
		if group == nil || group.ID <= 0 {
			continue
		}
		membershipIDs[group.ID] = struct{}{}
		groupByID[group.ID] = group
	}
	for _, accountGroup := range account.AccountGroups {
		if accountGroup.GroupID <= 0 {
			continue
		}
		membershipIDs[accountGroup.GroupID] = struct{}{}
		if accountGroup.Group != nil {
			groupByID[accountGroup.GroupID] = accountGroup.Group
		}
	}
	for _, groupID := range account.GroupIDs {
		if groupID > 0 {
			membershipIDs[groupID] = struct{}{}
		}
	}
	if len(membershipIDs) == 0 {
		return []AccountFirstTokenLatencyGroup{}, true
	}
	groups := make([]AccountFirstTokenLatencyGroup, 0, len(membershipIDs))
	for groupID := range membershipIDs {
		group := groupByID[groupID]
		if includeGroup(group) {
			eligible := IntelligenceProtectionGroupEligible(group)
			blocked := eligible && intelligenceIsolationActive(account, now)
			exempt := false
			groups = append(groups, AccountFirstTokenLatencyGroup{GroupID: groupID, GroupName: group.Name, IntelligenceBlocked: blocked, IntelligenceExempt: exempt})
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].GroupID < groups[j].GroupID })
	return groups, len(groups) > 0
}

func (s *RateLimitService) ObserveTotalDurationLatency(ctx context.Context, account *Account, usageLog *UsageLog) {
	if s == nil || s.firstTokenLatencyStatsCache == nil || !isFirstTokenPriorityAccount(account) || usageLog == nil || account.ID <= 0 || intelligenceIsolationActive(account, time.Now()) ||
		!usageLog.Stream || usageLog.EffectiveRequestType() != RequestTypeStream || usageLog.ActualCost <= 0 ||
		usageLog.DurationMs == nil || *usageLog.DurationMs <= 0 {
		return
	}
	// Keep requested model/reasoning effort on the usage record, but aggregate
	// scheduler samples at account scope so one account has one pool state.
	var err error
	if recorder, ok := s.firstTokenLatencyStatsCache.(TotalDurationLatencyPolicyRecorder); ok && s.settingService != nil {
		policy, policyErr := s.settingService.GetTotalDurationLatencyPolicy(ctx)
		if policyErr != nil {
			slog.Warn("total_duration_circuit_policy_read_failed", "error", policyErr)
		}
		err = recorder.RecordSampleWithPolicy(ctx, account.ID, usageLog.RequestID, *usageLog.DurationMs, policy)
	} else {
		err = s.firstTokenLatencyStatsCache.RecordSample(ctx, account.ID, usageLog.RequestID, *usageLog.DurationMs)
	}
	if err != nil {
		slog.Warn("total_duration_latency_stats_record_failed", "account_id", account.ID, "error", err)
	}
}

// RequestFirstTokenManualProbe queues the account for the next eligible real
// streaming request. It does not synthesize a billable upstream request.
func (s *RateLimitService) RequestFirstTokenManualProbe(ctx context.Context, account *Account) error {
	if !isFirstTokenPriorityAccount(account) || !account.IsSchedulable() || account.ID <= 0 {
		return ErrFirstTokenManualProbeIneligible
	}
	cache, ok := s.firstTokenLatencyStatsCache.(FirstTokenManualProbeCache)
	if !ok || cache == nil {
		return ErrFirstTokenManualProbeUnavailable
	}
	if err := cache.RequestManualProbe(ctx, account.ID, firstTokenPriorityManualProbeTTL); err != nil {
		return fmt.Errorf("request total-duration manual probe: %w", err)
	}
	return nil
}

func (s *RateLimitService) FirstTokenPriorityEnabled(ctx context.Context) bool {
	if s == nil || s.settingService == nil {
		return false
	}
	return s.settingService.FirstTokenPriorityEnabled(ctx)
}

func (s *SettingService) FirstTokenPriorityEnabled(ctx context.Context) bool {
	if s == nil || s.settingRepo == nil {
		return false
	}
	gateway := &OpenAIGatewayService{rateLimitService: &RateLimitService{settingService: s}}
	return gateway.openAIAdvancedSchedulerRuntimeSettings(ctx).firstTokenPriorityEnabled
}

// firstTokenPriorityOrder returns every candidate. The fast pool retains the
// caller's low-rate order, refined by the selected strategy and an optional
// cache-rate priority threshold within that pool.
// The slow pool uses normal total duration. When an adaptive probe is due,
// a shared lease promotes exactly one account across all gateway instances.
func firstTokenPriorityOrder(ctx context.Context, candidates []*Account, cache FirstTokenLatencyStatsCache) []int64 {
	return firstTokenPriorityOrderWithProbe(ctx, candidates, cache, true)
}

func firstTokenPriorityOrderWithProbe(ctx context.Context, candidates []*Account, cache FirstTokenLatencyStatsCache, allowProbe bool) []int64 {
	return firstTokenPriorityOrderWithProbeOptions(ctx, candidates, cache, allowProbe, allowProbe)
}

func firstTokenPriorityOrderWithProbeOptions(
	ctx context.Context,
	candidates []*Account,
	cache FirstTokenLatencyStatsCache,
	allowProbe bool,
	allowManualProbe bool,
) []int64 {
	return firstTokenPriorityOrderWithProbeOptionsForRequest(ctx, candidates, cache, allowProbe, allowManualProbe, nil, nil)
}

func firstTokenPriorityOrderWithProbeOptionsForRequest(
	ctx context.Context,
	candidates []*Account,
	cache FirstTokenLatencyStatsCache,
	allowProbe bool,
	allowManualProbe bool,
	req *OpenAIAccountScheduleRequest,
	cacheStatsService *RateLimitService,
) []int64 {
	accountIDs := make([]int64, 0, len(candidates))
	priorityAccountIDs := make([]int64, 0, len(candidates))
	fallbackAccountIDs := make([]int64, 0, len(candidates))
	for _, account := range candidates {
		if account != nil {
			accountIDs = append(accountIDs, account.ID)
			if isFirstTokenPriorityAccount(account) {
				priorityAccountIDs = append(priorityAccountIDs, account.ID)
			} else {
				fallbackAccountIDs = append(fallbackAccountIDs, account.ID)
			}
		}
	}
	if len(accountIDs) <= 1 || len(priorityAccountIDs) == 0 || cache == nil {
		return accountIDs
	}
	stats, err := firstTokenStatsForRequest(ctx, cache, priorityAccountIDs, req)
	if err != nil {
		return accountIDs
	}
	now := time.Now()
	allPriorityAccountsFast := true
	for _, accountID := range priorityAccountIDs {
		stat, found := stats[accountID]
		if !found || !firstTokenPriorityStatsFast(stat, now) {
			allPriorityAccountsFast = false
			break
		}
	}
	baseline := firstTokenPriorityOrderWithStats(priorityAccountIDs, stats, now, false)
	if cacheStatsService != nil {
		// The baseline puts confirmed fast accounts first. A slow, stale or
		// unmeasured fallback must not disable cache priority within that pool.
		fastPoolEnd := 0
		for _, accountID := range baseline {
			if !firstTokenPriorityStatsFast(stats[accountID], now) {
				break
			}
			fastPoolEnd++
		}
		settings := cacheStatsService.fastPoolPrioritySettings(ctx)
		if settings.CostEffectivenessEnabled(firstTokenSchedulingGroupID(ctx, req)) {
			orderCostEffectivePool(ctx, baseline[:fastPoolEnd], candidates, stats, cacheStatsService, now)
			orderCostEffectivePool(ctx, baseline[fastPoolEnd:], candidates, stats, cacheStatsService, now)
		} else if fastPoolEnd > 1 {
			orderFastPool(ctx, baseline[:fastPoolEnd], stats, settings, cacheStatsService)
		}
	}
	ordered := append(baseline, fallbackAccountIDs...)
	if allowManualProbe {
		if manualCache, ok := cache.(FirstTokenManualProbeCache); ok {
			manualAccountID, claimed, claimErr := tryClaimManualProbeForRequest(ctx, cache, manualCache, priorityAccountIDs, req)
			if claimErr == nil && claimed {
				if allPriorityAccountsFast {
					return promoteFirstTokenAccount(ordered, manualAccountID)
				}
				return promoteFirstTokenAccount(ordered, manualAccountID)
			}
		}
	}
	if allPriorityAccountsFast {
		return ordered
	}
	if !allowProbe {
		return ordered
	}
	for _, probeAccountID := range firstTokenPriorityProbeAccountIDs(priorityAccountIDs, stats, now) {
		claimed, err := claimFirstTokenProbeForRequest(ctx, cache, probeAccountID, req, firstTokenPriorityProbeLease)
		if err != nil {
			return ordered
		}
		if claimed {
			return promoteFirstTokenAccount(ordered, probeAccountID)
		}
	}
	return ordered
}

// orderFastPool first promotes measured cache rates meeting the optional
// inclusive threshold. Each tier then follows its own selected strategy, with
// ties retaining the caller's low-rate order. Unknown cache rates never qualify.
func orderFastPool(ctx context.Context, accountIDs []int64, latencyStats map[int64]FirstTokenLatencyStats, settings *FastPoolPrioritySettings, cacheStatsService *RateLimitService) {
	if len(accountIDs) <= 1 {
		return
	}
	stabilityStats := map[int64]AccountStabilityStats{}
	if settings.Mode == FastPoolPriorityStability || settings.BelowThresholdMode == FastPoolPriorityStability {
		stabilityStats = cacheStatsService.accountStabilityStats(ctx, accountIDs)
	}
	rates := make(map[int64]float64, len(accountIDs))
	if settings.Mode == FastPoolPriorityIntelligence || settings.CacheRateThresholdPercent != nil {
		stats := cacheStatsService.loadAccountCacheStatsCached(ctx, accountIDs)
		for _, accountID := range accountIDs {
			entry := stats[accountID]
			if entry.available && entry.stats.CacheRateDenominator > 0 {
				rates[accountID] = float64(entry.stats.CacheReadTokens) / float64(entry.stats.CacheRateDenominator)
			}
		}
	}
	sort.SliceStable(accountIDs, func(i, j int) bool {
		leftID, rightID := accountIDs[i], accountIDs[j]
		leftRate, leftKnown := rates[leftID]
		rightRate, rightKnown := rates[rightID]
		mode := settings.Mode
		if threshold := settings.CacheRateThresholdPercent; threshold != nil {
			leftPriority := leftKnown && leftRate >= *threshold/100
			rightPriority := rightKnown && rightRate >= *threshold/100
			if leftPriority != rightPriority {
				return leftPriority
			}
			if !leftPriority {
				mode = settings.BelowThresholdMode
				if mode == "" {
					mode = FastPoolPriorityIntelligence
				}
			}
		}
		switch mode {
		case FastPoolPriorityIntelligence:
			if leftKnown != rightKnown {
				return leftKnown
			}
			return leftRate > rightRate
		case FastPoolPriorityStability:
			left, right := stabilityStats[leftID], stabilityStats[rightID]
			if left.Reliable() != right.Reliable() {
				return left.Reliable()
			}
			if left.Reliable() && *left.Rate() != *right.Rate() {
				return *left.Rate() > *right.Rate()
			}
			return false
		case FastPoolPriorityLatency:
			return latencyStats[leftID].PredictedMS < latencyStats[rightID].PredictedMS
		default:
			return false
		}
	})
}

func promoteFirstTokenAccount(accountIDs []int64, accountID int64) []int64 {
	ordered := append([]int64(nil), accountIDs...)
	for index, candidateID := range ordered {
		if candidateID != accountID || index == 0 {
			continue
		}
		copy(ordered[1:index+1], ordered[:index])
		ordered[0] = accountID
		return ordered
	}
	return ordered
}

func firstTokenPriorityOrderWithStats(accountIDs []int64, stats map[int64]FirstTokenLatencyStats, now time.Time, explore bool) []int64 {
	ranked := make([]firstTokenRankedAccount, 0, len(accountIDs))
	allFastKnown := len(accountIDs) > 0
	fastKnownIDs := make(map[int64]struct{}, len(accountIDs))
	for index, accountID := range accountIDs {
		stat, found := stats[accountID]
		age := now.Sub(stat.UpdatedAt)
		known := found && firstTokenPriorityStatsReliable(stat) && age >= 0 && age <= firstTokenPriorityFreshFor && stat.PredictedMS > 0
		if !known || !firstTokenPriorityStatsFast(stat, now) {
			allFastKnown = false
		} else {
			fastKnownIDs[accountID] = struct{}{}
		}
		ranked = append(ranked, firstTokenRankedAccount{id: accountID, stats: stat, known: known, original: index})
	}
	// A confirmed account enters at 30 seconds and retains its pool through the
	// 33-second exit boundary. Keep the
	// caller's baseline order inside that pool (the scheduler has already
	// applied low-rate ordering), and put slower/unknown accounts behind it.
	// This preserves fast-pool priority even when one account remains slow.
	if len(fastKnownIDs) > 0 && !allFastKnown {
		fast := make([]int64, 0, len(fastKnownIDs))
		fastRanked := make([]firstTokenRankedAccount, 0, len(fastKnownIDs))
		slow := make([]firstTokenRankedAccount, 0, len(ranked))
		for _, accountID := range accountIDs {
			for _, item := range ranked {
				if item.id == accountID {
					if _, ok := fastKnownIDs[accountID]; ok {
						fast = append(fast, accountID)
						fastRanked = append(fastRanked, item)
					} else {
						slow = append(slow, item)
					}
					break
				}
			}
		}
		// Slow/unknown accounts still use total-duration ordering so the least-bad
		// fallback remains first, while the fast pool retains low-rate order.
		slow = stableFirstTokenRankedOrder(slow, now)
		if explore && len(slow) > 0 {
			fastestMS := fastRanked[0].stats.PredictedMS
			for _, item := range fastRanked[1:] {
				if item.stats.PredictedMS < fastestMS {
					fastestMS = item.stats.PredictedMS
				}
			}
			// The first item is a sentinel for the active fast pool. Probe selection
			// scans only the slow/unknown tail, so a higher-rate fast account can
			// never displace the low-rate winner merely because its probe is due.
			probeCandidates := append([]firstTokenRankedAccount{fastRanked[0]}, slow...)
			probeIndex := dynamicFirstTokenProbeIndex(probeCandidates, fastestMS, now)
			if probeIndex > 0 {
				probe := probeCandidates[probeIndex]
				// A due probe is intentionally moved ahead of the fast pool for
				// this request; the shared lease limits it to one gateway.
				return promoteFirstTokenAccount(append(fast, rankedIDs(slow)...), probe.id)
			}
		}
		ordered := append(fast, rankedIDs(slow)...)
		return ordered
	}
	// When every candidate is already confirmed fast, duration is no
	// longer the scarce signal. Preserve the caller's low-rate/baseline order.
	// Non-selected accounts become probe candidates only after their data ages
	// out of the fast pool, avoiding unnecessary traffic to a higher-rate fast
	// account while still guaranteeing eventual recovery checks.
	if allFastKnown {
		return append([]int64(nil), accountIDs...)
	}

	ranked = stableFirstTokenRankedOrder(ranked, now)

	if explore {
		fastestMS := 0.0
		if len(ranked) > 0 && ranked[0].known {
			fastestMS = ranked[0].stats.PredictedMS
		}
		probeIndex := dynamicFirstTokenProbeIndex(ranked, fastestMS, now)
		if probeIndex > 0 {
			probe := ranked[probeIndex]
			copy(ranked[1:probeIndex+1], ranked[0:probeIndex])
			ranked[0] = probe
		}
	}
	ordered := make([]int64, 0, len(ranked))
	for _, item := range ranked {
		ordered = append(ordered, item.id)
	}
	return ordered
}

func firstTokenPriorityProbeAccountIDs(accountIDs []int64, stats map[int64]FirstTokenLatencyStats, now time.Time) []int64 {
	if len(accountIDs) <= 1 {
		return nil
	}
	baseline := firstTokenPriorityOrderWithStats(accountIDs, stats, now, false)
	fastIDs := make(map[int64]struct{}, len(accountIDs))
	fastestMS := 0.0
	for _, accountID := range accountIDs {
		stat, found := stats[accountID]
		if !found || !firstTokenPriorityStatsFast(stat, now) {
			continue
		}
		fastIDs[accountID] = struct{}{}
		if fastestMS == 0 || stat.PredictedMS < fastestMS {
			fastestMS = stat.PredictedMS
		}
	}
	if len(fastIDs) == len(accountIDs) {
		return nil
	}

	probeRanked := make([]firstTokenRankedAccount, 0, len(baseline)+1)
	if len(fastIDs) > 0 {
		for _, accountID := range baseline {
			if _, fast := fastIDs[accountID]; fast {
				if len(probeRanked) == 0 {
					probeRanked = append(probeRanked, firstTokenRankedAccount{id: accountID, stats: stats[accountID], known: true})
				}
				continue
			}
			probeRanked = append(probeRanked, firstTokenRankedAccount{id: accountID, stats: stats[accountID]})
		}
	} else {
		for index, accountID := range baseline {
			stat, found := stats[accountID]
			age := now.Sub(stat.UpdatedAt)
			known := found && firstTokenPriorityStatsReliable(stat) && age >= 0 && age <= firstTokenPriorityFreshFor && stat.PredictedMS > 0
			probeRanked = append(probeRanked, firstTokenRankedAccount{id: accountID, stats: stat, known: known, original: index})
		}
		if len(probeRanked) > 0 && probeRanked[0].known {
			fastestMS = probeRanked[0].stats.PredictedMS
		}
	}

	indexes := dynamicFirstTokenProbeIndexes(probeRanked, fastestMS, now)
	result := make([]int64, 0, len(indexes))
	for _, index := range indexes {
		result = append(result, probeRanked[index].id)
	}
	return result
}

func rankedIDs(ranked []firstTokenRankedAccount) []int64 {
	ids := make([]int64, 0, len(ranked))
	for _, item := range ranked {
		ids = append(ids, item.id)
	}
	return ids
}

func firstTokenPriorityStatsReliable(stats FirstTokenLatencyStats) bool {
	if !stats.FastConfirmationTracked {
		return stats.SampleCount >= 3 && stats.PredictedMS > 0
	}
	return stats.SampleCount >= firstTokenPriorityMinimumSamples && stats.PredictedMS > 0
}

func firstTokenPriorityStatsFast(stats FirstTokenLatencyStats, now time.Time) bool {
	if stats.CircuitBroken {
		return false
	}
	age := now.Sub(stats.UpdatedAt)
	confirmed := stats.ReliableFast
	if !stats.FastConfirmationTracked {
		confirmed = stats.SampleCount >= 3 && stats.PredictedMS <= firstTokenPriorityFastThreshold
	}
	return confirmed && firstTokenPriorityStatsReliable(stats) && age >= 0 && age <= firstTokenPriorityFreshFor
}

// Hard session affinity is allowed only inside the current fast pool. A slow or
// stale sticky account must not jump ahead of a healthy fast-pool account.
func firstTokenPriorityDefaultStickyEligible(stats FirstTokenLatencyStats, now time.Time) bool {
	if stats.CircuitBroken {
		return false
	}
	return firstTokenPriorityStatsFast(stats, now)
}

// Slow-pool ordering is strictly normal-total-duration first. Unknown accounts
// stay behind measured accounts, with account ID as the deterministic tie-break.
func stableFirstTokenRankedOrder(ranked []firstTokenRankedAccount, _ time.Time) []firstTokenRankedAccount {
	known := make([]firstTokenRankedAccount, 0, len(ranked))
	unknown := make([]firstTokenRankedAccount, 0, len(ranked))
	for _, item := range ranked {
		if item.known {
			known = append(known, item)
		} else {
			unknown = append(unknown, item)
		}
	}
	sort.Slice(known, func(i, j int) bool {
		if known[i].stats.PredictedMS == known[j].stats.PredictedMS {
			return known[i].id < known[j].id
		}
		return known[i].stats.PredictedMS < known[j].stats.PredictedMS
	})
	sort.Slice(unknown, func(i, j int) bool { return unknown[i].id < unknown[j].id })
	return append(known, unknown...)
}

func dynamicFirstTokenProbeIndex(ranked []firstTokenRankedAccount, fastestMS float64, now time.Time) int {
	indexes := dynamicFirstTokenProbeIndexes(ranked, fastestMS, now)
	if len(indexes) == 0 {
		return -1
	}
	return indexes[0]
}

func dynamicFirstTokenProbeIndexes(ranked []firstTokenRankedAccount, fastestMS float64, now time.Time) []int {
	type dueProbe struct {
		index          int
		recoveryStreak int
		overdue        float64
	}
	due := make([]dueProbe, 0, len(ranked))
	for index := 1; index < len(ranked); index++ {
		item := ranked[index]
		interval := firstTokenPriorityProbeInterval(item.stats, fastestMS)
		age := firstTokenPriorityProbeMax
		if !item.stats.UpdatedAt.IsZero() {
			age = now.Sub(item.stats.UpdatedAt)
		}
		if age < interval {
			continue
		}
		due = append(due, dueProbe{
			index:          index,
			recoveryStreak: item.stats.RecoveryFastStreak,
			overdue:        float64(age) / float64(interval),
		})
	}
	sort.SliceStable(due, func(i, j int) bool {
		leftRecovering := due[i].recoveryStreak > 0
		rightRecovering := due[j].recoveryStreak > 0
		if leftRecovering != rightRecovering {
			return leftRecovering
		}
		if due[i].recoveryStreak != due[j].recoveryStreak {
			return due[i].recoveryStreak > due[j].recoveryStreak
		}
		return due[i].overdue > due[j].overdue
	})
	indexes := make([]int, 0, len(due))
	for _, probe := range due {
		indexes = append(indexes, probe.index)
	}
	return indexes
}

func firstTokenPriorityProbeInterval(stats FirstTokenLatencyStats, fastestMS float64) time.Duration {
	if stats.CircuitBroken || stats.RecoveryFastStreak > 0 {
		return firstTokenPriorityRecoveryProbe
	}
	if stats.SampleCount < firstTokenPriorityMinimumSamples {
		return firstTokenPriorityRecoveryProbe
	}
	ratio := 1.0
	if fastestMS > 0 && stats.PredictedMS > fastestMS {
		ratio = stats.PredictedMS / fastestMS
	}
	streak := stats.SlowStreak
	if streak > 8 {
		streak = 8
	}
	streakFactor := 1.0 + float64(streak)*0.75
	interval := time.Duration(float64(firstTokenPriorityProbeBase) * ratio * ratio * streakFactor)
	if interval > firstTokenPriorityProbeMax {
		return firstTokenPriorityProbeMax
	}
	return interval
}

func firstTokenPriorityRanksWithProbeOptions(
	ctx context.Context,
	candidates []*Account,
	cache FirstTokenLatencyStatsCache,
	allowProbe bool,
	allowManualProbe bool,
	cacheStatsService *RateLimitService,
) map[int64]int {
	ordered := firstTokenPriorityOrderWithProbeOptionsForRequest(ctx, candidates, cache, allowProbe, allowManualProbe, nil, cacheStatsService)
	ranks := make(map[int64]int, len(ordered))
	for rank, accountID := range ordered {
		ranks[accountID] = rank
	}
	return ranks
}

func firstTokenPriorityRanksWithProbeOptionsForRequest(
	ctx context.Context,
	candidates []*Account,
	cache FirstTokenLatencyStatsCache,
	allowProbe bool,
	allowManualProbe bool,
	req *OpenAIAccountScheduleRequest,
	cacheStatsService *RateLimitService,
) map[int64]int {
	ordered := firstTokenPriorityOrderWithProbeOptionsForRequest(ctx, candidates, cache, allowProbe, allowManualProbe, req, cacheStatsService)
	ranks := make(map[int64]int, len(ordered))
	for rank, accountID := range ordered {
		ranks[accountID] = rank
	}
	return ranks
}
