package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type fixedFingerprintScorer struct{ status string }

func (f fixedFingerprintScorer) BuiltAt() string { return "fixture" }
func (f fixedFingerprintScorer) Analyze(outputs []lmfpd.Output, _ bool) (*lmfpd.Analysis, error) {
	p, q, scope := .98, .02, "reference-closed-set"
	prediction, other := "gpt-6.3-astra", "fixture-other"
	if f.status == "sol" {
		prediction = "gpt-6-astra" // Pinned reference class for the 6.1-sol test.
	}
	if f.status == "degraded" {
		prediction, other = other, prediction
	}
	if f.status == "error" {
		p = .5
	}
	return &lmfpd.Analysis{Decision: "scored", UsedOutputs: len(outputs), Prediction: prediction, Probability: &p, ProbabilityStatus: "reference_calibrated", ProbabilityScope: &scope, Results: []lmfpd.AnalysisResult{{Model: prediction, Probability: &p}, {Model: other, Probability: &q}}}, nil
}

type fixedFingerprintUpstream struct {
	httpUpstreamRecorder
	payloads    map[int]string
	ids         []int64
	statuses    map[int]int
	retryAfter  string
	failureBody string
	beforeReply func(context.Context, int, *http.Response) error
	at          []time.Time
}

func (u *fixedFingerprintUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	u.ids = append(u.ids, id)
	u.at = append(u.at, time.Now())
	n := len(u.ids)
	code := u.statuses[n]
	h := http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {fmt.Sprintf("fixture-%d", n)}}
	payload := `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"21"}]}],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
	if code == 0 {
		code = 200
		if v, ok := u.payloads[n]; ok {
			payload = v
		}
	} else {
		h.Set("Content-Type", "application/json")
		if u.retryAfter != "" {
			h.Set("Retry-After", u.retryAfter)
		}
		payload = `{"error":{"message":"private-error"}}`
		if u.failureBody != "" {
			payload = u.failureBody
		}
	}
	u.responses = []*http.Response{{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(payload))}}
	resp, err := u.httpUpstreamRecorder.Do(req, proxy, id, concurrency)
	if err == nil && u.beforeReply != nil {
		err = u.beforeReply(req.Context(), n, resp)
	}
	return resp, err
}
func (u *fixedFingerprintUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestIntelligenceFixedAccountCompletedText(t *testing.T) {
	if os.Getenv("DUBIAS_CONFORMANCE") != "1" {
		t.Skip("opt-in real reference data check")
	}
	gin.SetMode(gin.TestMode)
	completed := func(text string) string {
		return fmt.Sprintf(`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":1,"output_tokens":1}}}`+"\n\n", text)
	}
	// The event stream can be large while its final message is short.
	progress := `data: {"type":"response.in_progress","padding":"` + strings.Repeat("a", 4096) + "\"}\n\n"
	answers := []string{strings.Repeat("12, ", 18) + "uma", "letters", "中文 abc"}
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		t.Run(protocol, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			upstream := &fixedFingerprintUpstream{payloads: map[int]string{1: completed(answers[0]), 2: completed(answers[1]), 3: completed(answers[2])}}
			if protocol == "responses" {
				upstream.payloads[2] = strings.Repeat(progress, 513) + upstream.payloads[2]
				require.Greater(t, len(upstream.payloads[2]), intelligence.MaxProbePayloadBytes)
				upstream.payloads[3] = `data: {"type":"response.output_text.delta","delta":"中文 abc"}` + "\n\n" +
					`data: {"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
			}
			group := Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
			account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*Group{&group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}}
			repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{account}}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: upstream, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
			c := intelligence.DefaultConfig(79)
			c.Protocol = protocol
			r := svc.runIntelligenceCheck(context.Background(), c, &group, nil)
			require.Equal(t, "degraded", r.Status, r.Error)
			require.Equal(t, "unscorable_answers", r.Fingerprint.Reason)
			require.Equal(t, []int64{1, 1, 1}, upstream.ids)
			require.Len(t, r.Fingerprint.Analysis.Diagnostics, 3)
			require.Nil(t, r.Fingerprint.Analysis.Probability)
			for i, sample := range r.Fingerprint.Samples {
				require.Equal(t, answers[i], sample.Answer)
				require.Empty(t, sample.Retries)
			}
			r.Config = &c
			public := intelligence.NewPublicRecordDetail(r)
			require.Equal(t, 18, *public.Fingerprint.Samples[0].ParsedNumbers)
			require.Empty(t, public.Fingerprint.Samples[0].Answer)
			require.Equal(t, "error", public.Status)
			require.True(t, public.Unscorable)
			require.Contains(t, public.Answer, "无法判定")
			require.NotContains(t, public.Answer, "降智")
		})
	}
}

func TestIntelligenceCheckLocksOneAccountForThreeSamples(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		for _, status := range []string{"normal", "degraded", "error", "sample_failed", "rate_limited", "server_error", "pending"} {
			t.Run(protocol+"/"+status, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					resetOpenAIAdvancedSchedulerSettingCacheForTest()
					t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
					group := Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
					accounts := []Account{}
					for _, id := range []int64{1, 2} {
						accounts = append(accounts, Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*Group{&group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}})
					}
					repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}}
					upstream := &fixedFingerprintUpstream{}
					switch status {
					case "sample_failed":
						upstream.statuses = map[int]int{}
						for i := 2; i <= 12; i++ {
							upstream.statuses[i] = 500
						}
					case "pending":
						upstream.statuses = map[int]int{}
						for i := 1; i <= 11; i++ {
							upstream.statuses[i] = 429
						}
						upstream.failureBody = `{"error":{"message":"Too many pending requests private-error"}}`
					case "rate_limited":
						upstream.statuses = map[int]int{2: 429}
						upstream.retryAfter = "7"
					case "server_error":
						upstream.statuses = map[int]int{2: 503}
					}
					acquired, released := []int64{}, []int64{}
					svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: upstream, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released})}
					c := intelligence.DefaultConfig(79)
					c.Protocol = protocol
					c.ReasoningEffort = "low"
					r := svc.runIntelligenceCheck(context.Background(), c, &group, func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{status}, nil })
					want, calls := status, 3
					if status == "sample_failed" {
						want, calls = "degraded", 12
					} else if status == "pending" {
						want, calls = "degraded", 11
					} else if status == "rate_limited" || status == "server_error" {
						want, calls = "normal", 4
					}
					require.Equal(t, want, r.Status)
					require.Len(t, upstream.ids, calls)
					if status == "pending" {
						require.Equal(t, "sample_failed", r.Error)
						require.Nil(t, r.Fingerprint.Analysis)
						require.Len(t, r.Fingerprint.Samples, 1)
						sample := r.Fingerprint.Samples[0]
						require.Equal(t, "pending_requests", sample.LimitReason)
						require.Len(t, sample.Retries, 10)
						require.Equal(t, "pending_requests", sample.Retries[0].LimitReason)
						require.GreaterOrEqual(t, sample.Retries[0].DelayMS, int64(10_000))
						require.GreaterOrEqual(t, sample.Retries[1].DelayMS, int64(20_000))
						require.Equal(t, upstream.bodies[0], upstream.bodies[10])
						require.NotContains(t, r.Answer, "private-error")
						r.Config = &c
						detail := intelligence.NewPublicRecordDetail(r)
						require.Equal(t, "error", detail.Status)
						require.True(t, detail.Unscorable)
						require.NotContains(t, detail.Answer, "指纹不一致")
					} else if status == "sample_failed" {
						require.Equal(t, "sample_failed", r.Error)
						require.Equal(t, "http_error", r.Fingerprint.Samples[1].ErrorCode)
						require.Equal(t, 500, r.Fingerprint.Samples[1].HTTPStatus)
						require.Equal(t, "fixture-12", r.Fingerprint.Samples[1].RequestID)
						require.Len(t, r.Fingerprint.Samples, 2)
						require.Nil(t, r.Fingerprint.Analysis)
						require.Len(t, r.Fingerprint.Samples[1].Retries, 10)
						require.Equal(t, upstream.bodies[1], upstream.bodies[11])
					} else {
						require.Len(t, r.Fingerprint.Samples, 3)
						require.Equal(t, 3, r.Fingerprint.Analysis.UsedOutputs)
					}
					if status == "rate_limited" || status == "server_error" {
						sample := r.Fingerprint.Samples[1]
						require.Empty(t, sample.ErrorCode)
						require.Zero(t, sample.HTTPStatus)
						require.Len(t, sample.Retries, 1)
						require.Equal(t, upstream.statuses[2], sample.Retries[0].HTTPStatus)
						require.Equal(t, "fixture-2", sample.Retries[0].RequestID)
						require.NotEqual(t, "fixture-2", sample.RequestID)
						require.Equal(t, upstream.bodies[1], upstream.bodies[2], "only the failed question repeats")
						if status == "rate_limited" {
							require.GreaterOrEqual(t, upstream.at[2].Sub(upstream.at[1]), 7*time.Second)
						}
						require.NotContains(t, r.Answer, "private-error")
						require.Equal(t, sample.Retries, intelligence.DecodeDubias(r.Answer).Samples[1].Retries)
					}
					require.Positive(t, r.AccountID)
					require.Equal(t, []int64{r.AccountID}, acquired, "acquire once for the complete round")
					require.Equal(t, []int64{r.AccountID}, released, "release once after all samples, also on error")
					for _, sample := range r.Fingerprint.Samples {
						require.Equal(t, r.AccountID, sample.AccountID)
					}
					for i, id := range upstream.ids {
						require.Equal(t, r.AccountID, id)

						require.Contains(t, string(upstream.bodies[i]), c.Model)
						require.Contains(t, string(upstream.bodies[i]), "low")
					}
					t.Logf("protocol=%s status=%s account=%d calls=%v acquire=%v release=%v", protocol, r.Status, r.AccountID, upstream.ids, acquired, released)
				})
			})
		}
	}
}

func TestIntelligenceGroupRetriesShareRoundBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		resetOpenAIAdvancedSchedulerSettingCacheForTest()
		t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
		group := Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
		account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*Group{&group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}}
		repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{account}}}
		// Two retries on the first question leave eight for the second.
		upstream := &fixedFingerprintUpstream{statuses: map[int]int{1: 500, 2: 500}}
		for i := 4; i <= 12; i++ {
			upstream.statuses[i] = 500
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: upstream, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
		c := intelligence.DefaultConfig(79)
		r := svc.runIntelligenceCheck(context.Background(), c, &group, func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{"normal"}, nil })

		require.Equal(t, "degraded", r.Status)
		require.Equal(t, "sample_failed", r.Error)
		require.Len(t, upstream.ids, 12)
		require.Len(t, r.Fingerprint.Samples, 2)
		require.Len(t, r.Fingerprint.Samples[0].Retries, 2)
		require.Len(t, r.Fingerprint.Samples[1].Retries, 8)
		require.Equal(t, "fixture-3", r.Fingerprint.Samples[0].RequestID)
		require.Equal(t, "fixture-12", r.Fingerprint.Samples[1].RequestID)
		require.Equal(t, 500, r.Fingerprint.Samples[1].Retries[0].HTTPStatus)
	})
}

func TestIntelligenceRetryDelayRejectsNonReplayableFailures(t *testing.T) {
	tests := []struct {
		name    string
		failure *UpstreamFailoverError
		want    bool
	}{
		{name: "temporary server error", failure: &UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, ResponseBody: []byte(`{"error":{"message":"temporary upstream outage"}}`)}, want: true},
		{name: "quota code", failure: &UpstreamFailoverError{StatusCode: http.StatusTooManyRequests, ResponseBody: []byte(`{"error":{"code":"insufficient_quota"}}`)}, want: false},
		{name: "invalid credential", failure: &UpstreamFailoverError{StatusCode: http.StatusUnauthorized, Stage: GatewayFailureStageAccountAuth}, want: false},
		{name: "invalid credential body", failure: &UpstreamFailoverError{StatusCode: http.StatusInternalServerError, ResponseBody: []byte(`{"error":{"code":"invalid_api_key"}}`)}, want: false},
		{name: "model capability", failure: &UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, ResponseBody: []byte(`{"error":{"type":"model_not_found","message":"model not found"}}`)}, want: false},
		{name: "silent refusal", failure: &UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: []byte(`{"error":{"code":"openai_silent_refusal"}}`)}, want: false},
		{name: "partial stream", failure: &UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, ResponseBody: []byte(`{"error":{"message":"temporary upstream outage"}}`), StreamFailedFrame: &OpenAIStreamFailedFrame{}}, want: false},
		{name: "unknown transport", failure: &UpstreamFailoverError{StatusCode: http.StatusBadGateway, transportOutcomeUnknown: true}, want: false},
		{name: "request scoped retry disabled", failure: &UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, ResponseBody: []byte(`{"error":{"message":"temporary upstream outage"}}`), RequestScopedTransient: true, RetryableOnSameAccount: false}, want: false},
		{name: "account selected stop", failure: &UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, NextAccountAction: NextAccountStop}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			delay := intelligenceRetryDelay(tt.failure, 0)
			if tt.want {
				require.Greater(t, delay, time.Duration(0))
			} else {
				require.Zero(t, delay)
			}
		})
	}
}

func TestIntelligenceStandbyRecoveryKeepsOriginalConfiguration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, status := range []string{"normal", "degraded", "error"} {
		t.Run(status, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			group := Group{ID: 79, Name: "不降智", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
			a := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*Group{&group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}}
			repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{a}}, groups: []Group{group}}
			cache := &intelligenceResetCache{}
			settings := &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyTotalDurationPriorityEnabled: "true"}}
			upstream := &fixedFingerprintUpstream{}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: upstream, rateLimitService: &RateLimitService{firstTokenLatencyStatsCache: cache, settingService: &SettingService{settingRepo: settings}}}
			c := intelligence.DefaultConfig(79)
			c.ReasoningEffort = "low"
			c.TimeoutSeconds = 111
			paused, err := svc.ProtectDegradedIntelligenceAccount(context.Background(), &group, 1, c.Model, 0, c)
			require.NoError(t, err)
			require.True(t, paused)
			require.Equal(t, c, repo.accounts[0].Extra[intelligenceRecoveryConfigKey])
			// A second protection callback must not overwrite the episode's configuration.
			other := c
			other.Model = "different-model"
			other.ReasoningEffort = "high"
			_, err = svc.ProtectDegradedIntelligenceAccount(context.Background(), &group, 1, other.Model, 0, other)
			require.NoError(t, err)
			require.Equal(t, c, repo.accounts[0].Extra[intelligenceRecoveryConfigKey])
			generation := time.Now().Add(-time.Minute).Format(time.RFC3339Nano)
			repo.accounts[0].Extra[intelligencePauseUntilKey] = generation
			result := svc.runIntelligenceRecovery(context.Background(), &intelligence.RecoveryClaim{AccountID: 1, Generation: generation, Config: c}, func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{status}, nil })
			require.Equal(t, status, result.Status)
			require.Equal(t, []int64{1, 1, 1}, upstream.ids)
			require.Empty(t, result.Answer)
			require.Nil(t, result.Fingerprint)
			// The store invokes recovery only for normal; failed/uncertain probes stay isolated.
			if result.Status == "normal" {
				require.NoError(t, svc.RecoverIntelligenceAccount(context.Background(), 1))
				require.False(t, intelligenceIsolationActive(&repo.accounts[0], time.Now()))
				require.Nil(t, repo.accounts[0].Extra[intelligenceRecoveryConfigKey])
			} else {
				require.True(t, intelligenceIsolationActive(&repo.accounts[0], time.Now()))
			}
		})
	}
}

func TestIntelligenceRetryRechecksExtendedCooldown(t *testing.T) {
	for _, mode := range []string{"extend", "too_long", "deadline", "isolated", "disabled", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				initial := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
				current := initial
				reset := time.Now().Add(13 * time.Second)
				deadline := time.Now().Add(90 * time.Second)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				switch mode {
				case "too_long":
					reset = time.Now().Add(65 * time.Second)
				case "deadline":
					deadline = time.Now().Add(12 * time.Second)
				case "isolated":
					current.Extra = map[string]any{intelligencePauseUntilKey: time.Now().Add(time.Hour).Format(time.RFC3339Nano)}
				case "disabled":
					current.Schedulable = false
				case "cancelled":
					cancel()
				}
				current.RateLimitResetAt = &reset
				repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{current}}}
				svc := &OpenAIGatewayService{accountRepo: repo}
				svc.openaiAccountRuntimeBlockUntil.Store(initial.ID, time.Now().Add(14*time.Second))
				start := time.Now()
				waited, _ := svc.waitIntelligenceRetry(ctx, &initial, "model", 10*time.Second, deadline)
				if mode == "extend" {
					require.GreaterOrEqual(t, waited, 14*time.Second)
					require.Less(t, waited, 15*time.Second)
				} else {
					require.Zero(t, waited)
					require.LessOrEqual(t, time.Since(start), 10*time.Second)
				}
				require.Equal(t, &reset, repo.accounts[0].RateLimitResetAt)
			})
		})
	}
}

func TestIntelligenceFailedSampleScope(t *testing.T) {
	for _, code := range []string{"http_error", "timeout", "request_failed", "network_error", "response_invalid", "response_too_large",
		"stream_temporary", "stream_limited", "stream_interrupted", "stream_rejected", "stream_invalid_request", "stream_failed",
		"cancelled", "credential_unavailable", "endpoint_unavailable", "request_invalid", "platform_unconfirmed", "fixed_account_admission_rejected", ""} {
		r := intelligence.Record{Status: "error", Fingerprint: &intelligence.DubiasResult{Reason: "sample_failed", Samples: []intelligence.DubiasSample{{AccountID: 9}, {AccountID: 9, ErrorCode: code}}}}
		expected := code != "" && code != "cancelled" && code != "credential_unavailable" && code != "endpoint_unavailable" && code != "request_invalid" && code != "platform_unconfirmed" && code != "fixed_account_admission_rejected"
		require.Equal(t, expected, failedIntelligenceSample(r, 9), code)
		candy := intelligence.Record{Status: "error", Candy: &intelligence.CandyResult{Reason: "sample_failed", Sample: intelligence.DubiasSample{AccountID: 9, ErrorCode: code}}}
		require.Equal(t, expected, failedIntelligenceSample(candy, 9), "candy: "+code)
		require.False(t, failedIntelligenceSample(candy, 0))
		require.False(t, failedIntelligenceSample(candy, 1))
		candy.Status = "normal"
		require.False(t, failedIntelligenceSample(candy, 9))
		r.Fingerprint.Samples[0].AccountID = 1
		require.False(t, failedIntelligenceSample(r, 9))
		require.False(t, failedIntelligenceSample(r, 0))
	}
	for _, reason := range []string{"low_confidence", "cancelled_or_timeout", "analysis_failed", "reference_unavailable", "challenge_failed"} {
		require.False(t, failedIntelligenceSample(intelligence.Record{Status: "error", Fingerprint: &intelligence.DubiasResult{Reason: reason}}, 9))
	}
}

func TestIntelligenceGroupWaitsBeforeSelectionAndRecoversOnTenthRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		resetOpenAIAdvancedSchedulerSettingCacheForTest()
		t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
		svc, claim, u, account := recoveryRetryFixture(t)
		group := Group{ID: claim.Config.GroupID, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
		account.GroupIDs = []int64{group.ID}
		account.Groups = []*Group{&group}
		account.Extra = map[string]any{"use_responses_api": true, "openai_passthrough": true}

		var released []int64
		svc.concurrencyService = NewConcurrencyService(intelligenceBusySlots{schedulerTestConcurrencyCache{releasedIDs: &released}, time.Now().Add(2 * time.Second)})

		for i := 1; i <= 10; i++ {
			u.statuses[i] = 429
		}
		u.failureBody = `{"error":{"message":"Too many pending requests"}}`
		r := svc.runIntelligenceCheck(context.Background(), claim.Config, &group, recoverySolScorer)
		require.Equal(t, "normal", r.Status, r.Error)
		require.Len(t, u.ids, 13)
		require.Equal(t, []int64{1}, released)
		require.GreaterOrEqual(t, u.at[0].Sub(claim.StartedAt), 5*time.Second)
		require.Len(t, r.Fingerprint.Samples, 3)
		require.Len(t, r.Fingerprint.Samples[0].Retries, 10)
		require.Len(t, intelligence.DecodeDubias(r.Answer).Samples[0].Retries, 10)
		for i := 1; i <= 10; i++ {
			require.Equal(t, u.bodies[0], u.bodies[i])
		}
	})
}
