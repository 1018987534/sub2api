package service

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAccountStabilityClassification(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		message   string
		transport bool
		want      AccountStabilityOutcome
	}{
		{"model500", 500, "model gpt-test is not supported", false, AccountStabilityExcluded},
		{"model404", 404, "model_not_found", false, AccountStabilityExcluded},
		{"tool protocol", 400, "requires Responses for tool calls; this account only supports Chat Completions", false, AccountStabilityExcluded},
		{"context", 400, "context_length_exceeded", false, AccountStabilityExcluded},
		{"policy", 403, "content_policy_violation", false, AccountStabilityExcluded},
		{"parameter", 400, "missing required parameter", false, AccountStabilityExcluded},
		{"cancel", 499, "context canceled", false, AccountStabilityExcluded},
		{"http2 wrapped invalid", 400, "invalid_request_error upstream_http2_stream_error", true, AccountStabilityFailure},
		{"unavailable", 503, "temporarily unavailable", false, AccountStabilityFailure},
		{"capability temporary", 503, "model not supported: temporarily unavailable", false, AccountStabilityFailure},
		{"rate", 429, "rate limited", false, AccountStabilityFailure},
		{"auth", 401, "invalid api key", false, AccountStabilityFailure},
		{"upstream quota", 403, "insufficient balance", false, AccountStabilityFailure},
		{"read", 200, "unexpected EOF", false, AccountStabilityFailure},
		{"timeout", 504, "gateway timeout", false, AccountStabilityFailure},
		{"unknown", 400, "request rejected", false, AccountStabilityExcluded},
		{"model text cannot hide transport", 502, "model gpt-test is not supported", true, AccountStabilityFailure},
		{"generic wrapper cannot hide outage", 503, "invalid_request_error internal error", false, AccountStabilityFailure},
		{"rate cannot hide behind input code", 429, "invalid request unsupported model", false, AccountStabilityFailure},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := classifyAccountStability(tc.status, tc.message, tc.transport)
			require.Equal(t, tc.want, got)
		})
	}
}

type stabilityMemoryCache struct {
	staticFirstTokenLatencyStatsCache
	stability map[int64]AccountStabilityStats
	outcomes  map[string]AccountStabilityOutcome
	records   []AccountStabilityOutcome
}

func (c *stabilityMemoryCache) RecordAccountStability(_ context.Context, id int64, token string, outcome AccountStabilityOutcome) error {
	if c.outcomes == nil {
		c.outcomes = map[string]AccountStabilityOutcome{}
	}
	c.outcomes[token] = outcome
	c.records = append(c.records, outcome)
	return nil
}
func (c *stabilityMemoryCache) GetAccountStabilityBatch(_ context.Context, _ []int64) (map[int64]AccountStabilityStats, error) {
	return c.stability, nil
}
func TestAccountStabilityForwardOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *OpenAIForwardResult
		err    error
		want   AccountStabilityOutcome
	}{
		{"complete", &OpenAIForwardResult{}, nil, AccountStabilitySuccess},
		{"nil is not success", nil, nil, AccountStabilityExcluded},
		{"read", nil, io.ErrUnexpectedEOF, AccountStabilityFailure},
		{"client cancel", nil, context.Canceled, AccountStabilityExcluded},
		{"ws idle", nil, wrapOpenAIWSIngressTurnError("idle_timeout", errors.New("client websocket idle timeout"), false), AccountStabilityExcluded},
		{"ws client read", nil, wrapOpenAIWSIngressTurnError("read_client", io.EOF, false), AccountStabilityExcluded},
		{"client disconnect", &OpenAIForwardResult{ClientDisconnect: true}, nil, AccountStabilityExcluded},
		{"deadline", nil, context.DeadlineExceeded, AccountStabilityFailure},
		{"ws incomplete", &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.incomplete"}, nil, AccountStabilityFailure},
		{"ws missing terminal", &OpenAIForwardResult{OpenAIWSMode: true}, nil, AccountStabilityFailure},
		{"ws completed", &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"}, nil, AccountStabilitySuccess},
		{"model5xx", nil, &UpstreamFailoverError{StatusCode: 502, ResponseBody: []byte(`{"error":{"code":"model_not_supported","message":"The requested model is not supported"}}`)}, AccountStabilityExcluded},
		{"model access 403", nil, &UpstreamFailoverError{StatusCode: 403, ResponseBody: []byte(`{"error":{"code":"model_access_denied","message":"This account cannot access model gpt-test"}}`)}, AccountStabilityExcluded},
		{"policy code only", nil, &UpstreamFailoverError{StatusCode: 403, ResponseBody: []byte(`{"error":{"code":"content_policy_violation"}}`)}, AccountStabilityExcluded},
		{"input echo cannot hide auth", nil, &UpstreamFailoverError{StatusCode: 401, ResponseBody: []byte(`{"error":{"message":"invalid API key"},"request":{"message":"model not supported"}}`)}, AccountStabilityFailure},
		{"conflicting capacity wins", nil, &UpstreamFailoverError{StatusCode: 503, ResponseBody: []byte(`{"error":{"code":"capacity_exhausted","message":"model gpt-test is not supported"}}`)}, AccountStabilityFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &stabilityMemoryCache{}
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{firstTokenLatencyStatsCache: cache}}
			c, _ := newNonStreamingFailoverContext(t)
			svc.RememberOpenAIRequestFailure(c, "round", &Account{ID: 1, Platform: PlatformOpenAI}, tc.err, tc.result)
			require.Equal(t, []AccountStabilityOutcome{tc.want}, cache.records)
		})
	}
}

func TestAccountStabilityInBandFailureCannotBecomeSuccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal OpsStreamError
		want   AccountStabilityOutcome
	}{
		{"service failure under HTTP200", OpsStreamError{Code: "server_error", Message: "backend failed", IntendedStatus: 502, CountTowardsSLA: true}, AccountStabilityFailure},
		{"model rejection under HTTP200", OpsStreamError{Code: "model_not_found", IntendedStatus: 404, CountTowardsSLA: true}, AccountStabilityExcluded},
		{"policy rejection under HTTP200", OpsStreamError{Code: "content_policy_violation", IntendedStatus: 403, RequestScoped: true}, AccountStabilityExcluded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &stabilityMemoryCache{}
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{firstTokenLatencyStatsCache: cache}}
			c, _ := newNonStreamingFailoverContext(t)
			tc.signal.AccountID = 1
			c.Set(OpsStreamErrorKey, tc.signal)
			svc.RememberOpenAIRequestFailure(c, "round", &Account{ID: 1, Platform: PlatformOpenAI}, nil, &OpenAIForwardResult{})
			require.Equal(t, []AccountStabilityOutcome{tc.want}, cache.records)
		})
	}
}

func TestAccountStabilitySchedulerUsesSavedMode(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	now := time.Now()
	groupID := int64(48200)
	accounts := make([]Account, 0, 3)
	cache := &stabilityMemoryCache{stability: map[int64]AccountStabilityStats{
		1: {SuccessCount: 10, FailureCount: 10},
		2: {SuccessCount: 99, FailureCount: 1},
		3: {SuccessCount: 100},
	}}
	cache.stats = make(map[int64]FirstTokenLatencyStats)
	for i, rate := range []float64{0.05, 0.10, 0.50} {
		account := upstreamCostTestAccount(int64(i+1), UpstreamBillingProbeStatusOK, rate, now.Add(-time.Minute), 30*time.Minute)
		account.Status, account.Schedulable, account.Concurrency = StatusActive, true, 1
		account.GroupIDs = []int64{groupID}
		accounts = append(accounts, *account)
		duration := 5000.0
		if account.ID == 3 {
			duration = 35000
		}
		cache.stats[account.ID] = FirstTokenLatencyStats{PredictedMS: duration, SampleCount: 20, UpdatedAt: now, ReliableFast: account.ID != 3, FastConfirmationTracked: true}
	}
	repo := &fastPoolPrioritySettingsRepo{openAIAdvancedSchedulerSettingRepoStub: openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyFirstTokenPriorityEnabled: "true"}}}
	settings := NewSettingService(repo, &config.Config{})
	_, err := settings.UpdateFastPoolPrioritySettings(context.Background(), FastPoolPriorityStability, nil, FastPoolPriorityStability)
	require.NoError(t, err)
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cache: &schedulerTestGatewayCache{}, cfg: &config.Config{},
		rateLimitService:   &RateLimitService{settingService: settings, firstTokenLatencyStatsCache: cache},
		concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
	}
	selection, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	if selection.ReleaseFunc != nil {
		defer selection.ReleaseFunc()
	}
	require.EqualValues(t, 2, selection.Account.ID, "stable fast account beats cheaper failure-prone account and stable slow account")
}

func TestAccountStabilityWSErrorBeforeDownstreamWrite(t *testing.T) {
	for _, tc := range []struct {
		code string
		want AccountStabilityOutcome
	}{
		{"model_access_denied", AccountStabilityExcluded},
		{"model_not_found", AccountStabilityExcluded},
		{"content_policy_violation", AccountStabilityExcluded},
		{"server_error", AccountStabilityFailure},
	} {
		t.Run(tc.code, func(t *testing.T) {
			cache := &stabilityMemoryCache{}
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{firstTokenLatencyStatsCache: cache}}
			c, _ := newNonStreamingFailoverContext(t)
			account := &Account{ID: 1, Platform: PlatformOpenAI}
			BeginAccountStabilityTurn(c, 1)
			rememberAccountStabilityWSError(c, account, []byte(`{"type":"response.failed","response":{"error":{"code":"`+tc.code+`","message":"rejected"}}}`))
			svc.RememberOpenAIRequestFailure(c, "round", account, nil, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.failed"})
			require.Equal(t, tc.want, cache.records[0])
			BeginAccountStabilityTurn(c, 2)
			svc.RememberOpenAIRequestFailure(c, "round", account, nil, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"})
			require.Equal(t, AccountStabilitySuccess, cache.records[1])
		})
	}
}
func TestAccountStabilityFailureAfterOutputAndWSTurnIsolation(t *testing.T) {
	cache := &stabilityMemoryCache{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{firstTokenLatencyStatsCache: cache}}
	account := &Account{ID: 1, Platform: PlatformOpenAI}
	c, _ := newNonStreamingFailoverContext(t)
	BeginAccountStabilityTurn(c, 1)
	c.Set(OpsUpstreamErrorsKey, []*OpsUpstreamErrorEvent{{AccountID: 1, Kind: openAIStreamFailedAfterOutputKind, UpstreamStatusCode: 200, Message: "Upstream temporarily unavailable"}})
	svc.RememberOpenAIRequestFailure(c, "round", account, errors.New("upstream response failed"), &OpenAIForwardResult{})
	require.Equal(t, AccountStabilityFailure, cache.records[0])
	BeginAccountStabilityTurn(c, 2)
	svc.RememberOpenAIRequestFailure(c, "round", account, nil, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"})
	require.Equal(t, AccountStabilitySuccess, cache.records[1])
	require.Len(t, cache.outcomes, 2)
	FinishAccountStabilityTurn(c, 3)
	svc.RememberOpenAIRequestFailure(c, "round", account, wrapOpenAIWSIngressTurnError("idle_timeout", errors.New("client websocket idle timeout"), false))
	require.Equal(t, AccountStabilityExcluded, cache.records[2])
	require.Len(t, cache.outcomes, 3, "idle close must not correct the preceding success")
}
func TestAccountStabilitySortPreservesCacheTiersAndSmallSamples(t *testing.T) {
	cache := &stabilityMemoryCache{stability: map[int64]AccountStabilityStats{1: {SuccessCount: 18, FailureCount: 2}, 2: {SuccessCount: 99, FailureCount: 1}, 3: {SuccessCount: 1}}}
	s := &RateLimitService{firstTokenLatencyStatsCache: cache}
	ids := []int64{1, 3, 2, 4}
	settings := &FastPoolPrioritySettings{Mode: FastPoolPriorityStability, BelowThresholdMode: FastPoolPriorityStability}
	orderFastPool(context.Background(), ids, nil, settings, s)
	require.Equal(t, []int64{2, 1, 3, 4}, ids)
	settings.Mode = FastPoolPriorityRate
	ids = []int64{1, 3, 2, 4}
	orderFastPool(context.Background(), ids, nil, settings, s)
	require.Equal(t, []int64{1, 3, 2, 4}, ids)
	threshold := 80.0
	settings.Mode = FastPoolPriorityStability
	settings.CacheRateThresholdPercent = &threshold
	s.usageRepo = accountCacheStatsUsageRepo{stats: map[int64]AccountCacheStats{1: {CacheReadTokens: 90, CacheRateDenominator: 100}, 2: {CacheReadTokens: 70, CacheRateDenominator: 100}}}
	ids = []int64{2, 1, 3, 4}
	orderFastPool(context.Background(), ids, nil, settings, s)
	require.Equal(t, []int64{1, 2, 3, 4}, ids)
	require.Nil(t, (AccountStabilityStats{}).Rate())
	require.False(t, (AccountStabilityStats{SuccessCount: 19}).Reliable())
}
func TestAccountStabilityMetricsMatchSharedStatistics(t *testing.T) {
	cache := &stabilityMemoryCache{stability: map[int64]AccountStabilityStats{1: {SuccessCount: 18, FailureCount: 2, ExcludedCount: 4, WindowHours: 24}}}
	cache.stats = map[int64]FirstTokenLatencyStats{1: {PredictedMS: 5000, SampleCount: 20, UpdatedAt: time.Now()}}
	svc := &RateLimitService{firstTokenLatencyStatsCache: cache}
	metrics, err := svc.AccountFirstTokenLatencyMetrics(context.Background(), []Account{{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}})
	require.NoError(t, err)
	require.Len(t, metrics, 1)
	require.Equal(t, 0.9, *metrics[0].StabilityRate)
	require.EqualValues(t, 4, metrics[0].StabilityExcludedCount)
	require.True(t, metrics[0].StabilityReliable)
}
