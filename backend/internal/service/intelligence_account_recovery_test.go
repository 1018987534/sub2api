package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestIntelligenceRecoveryTargetsPausedAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		for _, status := range []string{"normal", "degraded", "error", "cooldown", "stale", "paused"} {
			t.Run(protocol+"/"+status, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					generation := time.Now().Add(-time.Minute).Format(time.RFC3339Nano)
					if status == "paused" {
						generation = time.Now().Add(20 * time.Minute).Format(time.RFC3339Nano)
					}
					account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
						Credentials: map[string]any{"api_key": "sk-fixture", "base_url": "https://example.com"},
						Extra:       map[string]any{"use_responses_api": true, intelligencePauseUntilKey: generation, intelligenceRecoveryRequiredKey: true}}
					repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{account}}}
					body := `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"21"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`
					if status == "degraded" {
						body = strings.Replace(body, "21", "wrong", 1)
					}
					code := 200
					if status == "error" {
						code = 500
					}
					body = "data: {\"type\":\"response.completed\",\"response\":" + body + "}\n\n"
					upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}}
					cfg := &config.Config{}
					svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, accountRepo: repo}
					template := intelligence.DefaultConfig(79)
					template.Protocol = protocol
					template.Prompt = "fixture question"
					claim := &intelligence.RecoveryClaim{AccountID: 1, Generation: generation, Config: template}
					if status == "cooldown" {
						until := time.Now().Add(time.Hour)
						repo.accounts[0].TempUnschedulableUntil = &until
						repo.accounts[0].TempUnschedulableReason = "unrelated"
					}
					if status == "stale" {
						claim.Generation = "old generation"
					}
					result := svc.runIntelligenceRecovery(context.Background(), claim, nil)
					want := "error"
					if status == "normal" || status == "degraded" {
						want = "degraded"
					}
					require.Equal(t, want, result.Status)
					require.Empty(t, result.Answer)
					require.Empty(t, result.RequestID)
					if status == "cooldown" || status == "stale" || status == "paused" {
						require.Nil(t, upstream.lastReq)
					} else {
						require.NotNil(t, upstream.lastReq)
						require.Equal(t, "Bearer sk-fixture", upstream.lastReq.Header.Get("Authorization"))
						require.Equal(t, "example.com", upstream.lastReq.URL.Host)
						raw, err := io.ReadAll(upstream.lastReq.Body)
						require.NoError(t, err)
						require.Contains(t, string(raw), template.Model)
					}
					require.True(t, intelligenceIsolationActive(&repo.accounts[0], time.Now()))
					t.Logf("fixed_account=1 result=%s public_answer=empty latency_samples=0", result.Status)
				})
			})
		}
	}
}

func TestIntelligenceRecoveryCancellationAndResponseLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), intelligenceRecoveryContextKey{}, true))
	stream, _ := detachStreamUpstreamContext(ctx, true)
	upstream, _ := detachUpstreamContext(ctx)
	cancel()
	require.ErrorIs(t, stream.Err(), context.Canceled)
	require.ErrorIs(t, upstream.Err(), context.Canceled)
	limited, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &intelligenceRecoveryWriter{header: make(http.Header), cancel: cancel}
	_, err := w.Write(make([]byte, 2*1024*1024+1))
	require.Error(t, err)
	require.Zero(t, w.body.Len())
	require.ErrorIs(t, limited.Err(), context.Canceled)
}

// Change fixture state synchronously at the next repository read. Advancing
// the test clock alone does not synchronize access to shared maps.
type intelligenceRefreshRepo struct {
	AccountRepository
	read   bool
	change func()
}

func (r *intelligenceRefreshRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if r.read && r.change != nil {
		r.change()
		r.change = nil
	}
	r.read = true
	return r.AccountRepository.GetByID(ctx, id)
}

type intelligenceBusySlots struct {
	schedulerTestConcurrencyCache
	busyUntil time.Time
}

func (c intelligenceBusySlots) AcquireAccountSlot(ctx context.Context, id int64, limit int, requestID string) (bool, error) {
	ok, err := c.schedulerTestConcurrencyCache.AcquireAccountSlot(ctx, id, limit, requestID)
	return ok && !time.Now().Before(c.busyUntil), err
}

func recoveryRetryFixture(t *testing.T) (*OpenAIGatewayService, *intelligence.RecoveryClaim, *fixedFingerprintUpstream, *Account) {
	t.Helper()
	generation := time.Now().Add(-time.Minute).Format(time.RFC3339Nano)
	account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-fixture", "base_url": "https://fixed.example.com"},
		Extra:       map[string]any{"use_responses_api": true, intelligencePauseUntilKey: generation, intelligenceRecoveryRequiredKey: true}}
	repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{account}}}
	upstream := &fixedFingerprintUpstream{statuses: map[int]int{}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}
	claim := &intelligence.RecoveryClaim{AccountID: 1, Generation: generation, Config: intelligence.DefaultConfig(103), StartedAt: time.Now()}
	claim.Config.Model, claim.Config.ReasoningEffort = "gpt-6.1-sol", "low"
	return svc, claim, upstream, &repo.accounts[0]
}

func recoverySolScorer(context.Context) (intelligence.DubiasScorer, error) {
	return fixedFingerprintScorer{"sol"}, nil
}

func TestIntelligenceRecoveryRetryBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name   string
		calls  int
		status string
	}{
		{"ten_429_then_success", 11, "normal"}, {"ten_502_then_success", 11, "normal"}, {"persistent_502", 11, "error"},
		{"stop_after_first_completed_sample", 4, "normal"}, {"quota", 1, "error"}, {"long_retry_after", 1, "error"}, {"round_deadline", 2, "error"}, {"episode_ended", 1, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc, claim, u, account := recoveryRetryFixture(t)
				var acquired, released []int64
				svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released})
				switch tc.name {
				case "ten_429_then_success":
					u.failureBody = `{"error":{"message":"Too many pending requests"}}`
					for i := 1; i <= 10; i++ {
						u.statuses[i] = 429
					}
				case "ten_502_then_success":
					for i := 1; i <= 10; i++ {
						u.statuses[i] = 502
					}
				case "persistent_502":
					for i := 1; i <= 12; i++ {
						u.statuses[i] = 502
					}
				case "stop_after_first_completed_sample":
					for i := 1; i <= 13; i++ {
						if i != 4 && i != 9 {
							u.statuses[i] = 503
						}
					}
				case "quota":
					u.statuses[1] = 429
					u.failureBody = `{"error":{"code":"insufficient_quota"}}`
				case "long_retry_after":
					u.statuses[1] = 429
					u.retryAfter = "75"
				case "round_deadline":
					u.statuses[1] = 429
					u.statuses[2] = 429
					claim.Config.TimeoutSeconds = 15
				case "episode_ended":
					u.statuses[1] = 429
					svc.accountRepo = &intelligenceRefreshRepo{AccountRepository: svc.accountRepo, change: func() { account.Extra[intelligenceRecoveryRequiredKey] = false }}
				}
				r := svc.runIntelligenceRecovery(context.Background(), claim, recoverySolScorer)
				require.Equal(t, tc.status, r.Status)
				require.Len(t, u.ids, tc.calls)
				require.Empty(t, r.Answer)
				require.Empty(t, r.Error)
				require.Nil(t, r.Fingerprint)
				require.Equal(t, []int64{1}, acquired)
				require.Equal(t, acquired, released)
				for i, id := range u.ids {
					require.Equal(t, claim.AccountID, id)
					if i > 0 && u.statuses[i] != 0 {
						require.Equal(t, u.bodies[i-1], u.bodies[i])
					}
				}
				if tc.name == "ten_429_then_success" {
					require.Equal(t, u.bodies[0], u.bodies[1])
					for i, d := range []time.Duration{10, 20, 40, 60, 60, 60, 60, 60, 60, 60} {
						elapsed := u.at[i+1].Sub(u.at[i])
						require.GreaterOrEqual(t, elapsed, d*time.Second)
						require.Less(t, elapsed, (d+1)*time.Second)
					}
				}
			})
		})
	}
}

func TestIntelligenceRecoveryAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"short_limit", "busy", "extended", "changed", "cancelled", "long_limit", "expired"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc, claim, u, a := recoveryRetryFixture(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				reset := time.Now().Add(1800 * time.Millisecond)
				a.RateLimitResetAt = &reset
				var busyUntil time.Time
				var acquired, released []int64

				wait := 2 * time.Second
				switch mode {
				case "busy":
					a.RateLimitResetAt = nil
					busyUntil = time.Now().Add(time.Second)
					wait = 5 * time.Second
				case "extended":
					svc.accountRepo = &intelligenceRefreshRepo{AccountRepository: svc.accountRepo, change: func() { later := claim.StartedAt.Add(6 * time.Second); a.RateLimitResetAt = &later }}
					wait = 6 * time.Second
				case "changed":
					svc.accountRepo = &intelligenceRefreshRepo{AccountRepository: svc.accountRepo, change: func() { a.Extra[intelligencePauseUntilKey] = "replacement" }}
				case "cancelled":
					time.AfterFunc(time.Second, cancel)
				case "long_limit":
					reset = time.Now().Add(2 * time.Minute)
				case "expired":
					a.AutoPauseOnExpired = true
					expired := time.Now().Add(-time.Hour)
					a.ExpiresAt = &expired
				}
				svc.concurrencyService = NewConcurrencyService(intelligenceBusySlots{schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released}, busyUntil})
				r := svc.runIntelligenceRecovery(ctx, claim, recoverySolScorer)
				if mode == "short_limit" || mode == "busy" || mode == "extended" {
					require.Equal(t, "normal", r.Status)
					require.Len(t, u.ids, 1)
					require.GreaterOrEqual(t, u.at[0].Sub(claim.StartedAt), wait)
					require.GreaterOrEqual(t, r.DurationMS, wait.Milliseconds())
					require.Equal(t, []int64{1}, released)
					if mode == "busy" {
						require.Len(t, acquired, 2)
					} else {
						require.Len(t, acquired, 1)
					}
				} else {
					require.Equal(t, "error", r.Status)
					require.Empty(t, u.ids)
					require.Empty(t, acquired)
					require.Empty(t, released)
				}
			})
		})
	}
}

// The real Responses path buffers metadata and can emit keepalive comments
// while waiting for the first answer. Neither should consume the whole round.
func TestIntelligenceSilentAttempt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"headers", "keepalive", "slow_answer", "cancel", "short_round"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc, claim, u, a := recoveryRetryFixture(t)
				a.Extra["openai_passthrough"] = true
				svc.cfg.Gateway.StreamKeepaliveInterval = 10
				parent, cancel := context.WithCancel(context.Background())
				defer cancel()
				if mode == "cancel" {
					time.AfterFunc(2*time.Second, cancel)
				}
				if mode == "short_round" {
					claim.Config.TimeoutSeconds = 200
				}
				u.beforeReply = func(ctx context.Context, n int, resp *http.Response) error {
					if n != 1 {
						return nil
					}
					if mode != "keepalive" && mode != "slow_answer" {
						<-ctx.Done()
						return ctx.Err()
					}
					original := resp.Body
					reader, writer := io.Pipe()
					resp.Body = reader
					go func() {
						defer original.Close()
						defer writer.Close()
						if mode == "slow_answer" {
							_, _ = io.WriteString(writer, `data: {"type":"response.output_text.delta","delta":"21"}`+"\n\n")
						}
						select {
						case <-ctx.Done():
							_ = writer.CloseWithError(ctx.Err())
						case <-time.After(190 * time.Second):
							_, _ = io.Copy(writer, original)
						}
					}()
					return nil
				}
				r := svc.runIntelligenceRecovery(parent, claim, recoverySolScorer)
				switch mode {
				case "headers", "keepalive":
					require.Equal(t, "normal", r.Status)
					require.Len(t, u.ids, 2)
					require.Equal(t, u.bodies[0], u.bodies[1])
					require.Equal(t, 181*time.Second, u.at[1].Sub(u.at[0]))
				case "slow_answer":
					require.Equal(t, "normal", r.Status)
					require.Len(t, u.ids, 1)
					require.Equal(t, int64(190000), r.DurationMS)
				case "cancel", "short_round":
					require.Equal(t, "error", r.Status)
					require.Len(t, u.ids, 1)
				}
			})
		})
	}
}

// A synthetic challenge can receive headers and partial SSE frames without a
// terminal answer. Only the unfinished question may be repeated.
func TestIntelligenceSingleQuestionProgress(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name  string
		first string
		wait  time.Duration
	}{
		{"stalled_text", `data: {"type":"response.output_text.delta","delta":"777"}`, 241 * time.Second},
		{"reasoning_only", `data: {"type":"response.reasoning_summary_text.delta","delta":"thinking"}`, 181 * time.Second},
		{"refusal", `data: {"type":"response.refusal.delta","delta":"refused"}`, 0},
		{"slow_progress", `data: {"type":"response.output_text.delta","delta":"2"}`, 0},
		{"cancel_after_partial", `data: {"type":"response.output_text.delta","delta":"2"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc, claim, u, a := recoveryRetryFixture(t)
				a.Extra["openai_passthrough"] = true
				claim.Config.TimeoutSeconds = 900
				svc.cfg.Gateway.StreamKeepaliveInterval = 10
				parent, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tc.name == "cancel_after_partial" {
					time.AfterFunc(10*time.Second, cancel)
				}
				u.beforeReply = func(ctx context.Context, n int, resp *http.Response) error {
					if n != 1 {
						return nil
					}
					original := resp.Body
					reader, writer := io.Pipe()
					resp.Body = reader
					go func() {
						defer original.Close()
						defer writer.Close()
						_, _ = io.WriteString(writer, tc.first+"\n\n")
						for i := 0; ; i++ {
							select {
							case <-ctx.Done():
								_ = writer.CloseWithError(ctx.Err())
								return
							case <-time.After(100 * time.Second):
								if tc.name == "slow_progress" && i == 3 {
									_, _ = io.Copy(writer, original)
									return
								}
								if tc.name == "slow_progress" {
									_, _ = io.WriteString(writer, tc.first+"\n\n")
								} else {
									_, _ = io.WriteString(writer, ": heartbeat\n\n")
								}
							}
						}
					}()
					return nil
				}
				r := svc.runIntelligenceRecovery(parent, claim, recoverySolScorer)
				if tc.wait != 0 {
					require.Equal(t, "normal", r.Status)
					require.Len(t, u.ids, 2)
					require.Equal(t, u.bodies[0], u.bodies[1])
					require.Equal(t, tc.wait, u.at[1].Sub(u.at[0]))
				} else {
					require.Len(t, u.ids, 1)
					if tc.name == "slow_progress" {
						require.Equal(t, "normal", r.Status)
						require.Equal(t, int64(400000), r.DurationMS)
					} else {
						require.Equal(t, "error", r.Status)
					}
				}
			})
		})
	}
}
