package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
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
	ids    []int64
	failAt int
}

func (u *fixedFingerprintUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	u.ids = append(u.ids, id)
	code := 200
	if u.failAt == len(u.ids) {
		code = 500
	}
	u.responses = []*http.Response{{StatusCode: code, Header: http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"fixture-sample-request"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"21\"}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"))}}
	return u.httpUpstreamRecorder.Do(req, proxy, id, concurrency)
}
func (u *fixedFingerprintUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestIntelligenceCheckLocksOneAccountForThreeSamples(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		for _, status := range []string{"normal", "degraded", "error", "sample_failed"} {
			t.Run(protocol+"/"+status, func(t *testing.T) {
				resetOpenAIAdvancedSchedulerSettingCacheForTest()
				t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
				group := Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
				accounts := []Account{}
				for _, id := range []int64{1, 2} {
					accounts = append(accounts, Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*Group{&group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}})
				}
				repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}}
				upstream := &fixedFingerprintUpstream{}
				if status == "sample_failed" {
					upstream.failAt = 2
				}
				acquired, released := []int64{}, []int64{}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: upstream, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released})}
				c := intelligence.DefaultConfig(79)
				c.Protocol = protocol
				c.ReasoningEffort = "low"
				r := svc.runIntelligenceCheck(context.Background(), c, &group, func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{status}, nil })
				want, calls := status, 3
				if status == "sample_failed" {
					want, calls = "error", 2
				}
				require.Equal(t, want, r.Status)
				require.Len(t, upstream.ids, calls)
				if status == "sample_failed" {
					require.Equal(t, "sample_failed", r.Error)
					require.Equal(t, "http_error", r.Fingerprint.Samples[1].ErrorCode)
					require.Equal(t, 500, r.Fingerprint.Samples[1].HTTPStatus)
					require.Equal(t, "fixture-sample-request", r.Fingerprint.Samples[1].RequestID)
				}
				require.Positive(t, r.AccountID)
				require.Equal(t, []int64{r.AccountID}, acquired, "acquire once for the complete round")
				require.Equal(t, []int64{r.AccountID}, released, "release once after all samples, also on error")
				for i, id := range upstream.ids {
					require.Equal(t, r.AccountID, id)
					require.Equal(t, r.AccountID, r.Fingerprint.Samples[i].AccountID)
					require.Contains(t, string(upstream.bodies[i]), c.Model)
					require.Contains(t, string(upstream.bodies[i]), "low")
				}
				t.Logf("protocol=%s status=%s account=%d calls=%v acquire=%v release=%v", protocol, r.Status, r.AccountID, upstream.ids, acquired, released)
			})
		}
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
