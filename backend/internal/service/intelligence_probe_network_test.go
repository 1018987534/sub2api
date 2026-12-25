package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the real forwarding adapter. The network failure is injected at Do,
// before an HTTP response exists, not as a fabricated HTTP 502.
func TestIntelligenceProbeNetwork(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name                        string
		question, failures, retries int
		success                     bool
	}{
		{"third_interrupted_then_timeout", 3, 2, 2, true},
		{"third_tenth_success", 3, 10, 10, true},
		{"first_timeout", 1, 1, 1, true},
		{"dial_eof", 1, 1, 1, true},
		{"closed_connection", 1, 1, 1, true},
		{"http2_goaway", 1, 1, 1, true},
		{"http2_closed", 1, 1, 1, true},
		{"persistent_reset", 1, 11, 10, false},
		{"dns_temporary", 1, 1, 1, true},
		{"stream_deadline", 1, 1, 1, true},
		{"done_without_completion", 1, 1, 1, true},
		{"cooldown", 1, 1, 1, true},
		{"account_changed", 1, 1, 0, false},
		{"cancelled", 1, 1, 0, false},
		{"plugin_sent", 1, 1, 0, false},
		{"unclassified", 1, 1, 0, false},
		{"permanent", 1, 1, 0, false},
	} {
		for _, passthrough := range []bool{false, true} {
			for _, recovery := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/pass=%t/recovery=%t", tc.name, passthrough, recovery), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						resetOpenAIAdvancedSchedulerSettingCacheForTest()
						t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
						svc, claim, u, a := recoveryRetryFixture(t)
						claim.Config.TimeoutSeconds = 900
						a.Extra["openai_passthrough"] = passthrough
						var acquired, released []int64
						svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released})
						if tc.question == 3 {
							u.payloads = map[int]string{3: probeCreated + probePartial}
						}
						parent, cancel := context.WithCancel(context.Background())
						defer cancel()
						u.beforeReply = func(ctx context.Context, n int, resp *http.Response) error {
							if n < tc.question || n >= tc.question+tc.failures || (tc.question == 3 && n == 3) {
								return nil
							}
							switch tc.name {
							case "stream_deadline":
								resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(probePartial), iotest.ErrReader(context.DeadlineExceeded)))
								return nil
							case "done_without_completion":
								resp.Body = io.NopCloser(strings.NewReader(probePartial + "data: [DONE]\n\n"))
								return nil
							case "cooldown":
								reset := time.Now().Add(19 * time.Second)
								a.TempUnschedulableUntil = &reset
								a.TempUnschedulableReason = "upstream transport error (proxy/network): private-fixture"
							case "account_changed":
								a.Schedulable = false
							case "cancelled":
								cancel()
								return context.Canceled
							case "plugin_sent":
								return &PluginTransportError{Code: "timeout", Message: "private-fixture", RequestSent: true}
							case "unclassified":
								return errors.New("private-fixture")
							case "permanent":
								return &url.Error{Op: "Post", URL: "https://private-fixture", Err: errors.New("tls: failed to verify certificate")}
							case "dns_temporary":
								return &net.DNSError{IsTemporary: true, Err: "private-fixture"}
							case "dial_eof":
								return &net.OpError{Op: "dial", Net: "tcp", Err: io.EOF}
							case "closed_connection":
								return fmt.Errorf("private-fixture: %w", net.ErrClosed)
							case "http2_goaway":
								return errors.New("http2: server sent GOAWAY and closed the connection")
							case "http2_closed":
								return &url.Error{Op: "Post", URL: "https://private-fixture", Err: errors.New("http2: client conn not usable")}
							case "persistent_reset", "third_tenth_success":
								return fmt.Errorf("private-fixture: %w", syscall.ECONNRESET)
							}
							time.Sleep(10 * time.Second)
							return &url.Error{Op: "Post", URL: "https://private-fixture", Err: context.DeadlineExceeded}
						}
						var r intelligence.Record
						if recovery {
							r = svc.runIntelligenceRecovery(parent, claim, recoverySolScorer)
							require.Nil(t, r.Fingerprint)
						} else {
							g := Group{ID: claim.Config.GroupID, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
							a.GroupIDs = []int64{g.ID}
							a.Groups = []*Group{&g}
							delete(a.Extra, intelligencePauseUntilKey)
							delete(a.Extra, intelligenceRecoveryRequiredKey)
							r = svc.runIntelligenceCheck(parent, claim.Config, &g, recoverySolScorer)
						}
						calls := tc.question + tc.retries
						if tc.success {
							calls = 3 + tc.retries
						}
						require.Len(t, u.ids, calls, tc.name)
						require.Equal(t, []int64{a.ID}, acquired)
						require.Equal(t, acquired, released)
						for i := tc.question; i < tc.question+tc.retries; i++ {
							require.Equal(t, u.bodies[tc.question-1], u.bodies[i])
							require.Equal(t, a.ID, u.ids[i])
							require.True(t, u.at[i].After(u.at[i-1]))
						}
						if tc.name == "cooldown" {
							require.GreaterOrEqual(t, u.at[1].Sub(u.at[0]), 19*time.Second)
						}
						if tc.success {
							require.Equal(t, "normal", r.Status)
						} else if recovery || tc.name == "cancelled" {
							require.Equal(t, "error", r.Status)
						} else {
							require.Equal(t, "degraded", r.Status)
						}
						if recovery {
							return
						}
						require.NotContains(t, r.Answer, "private-fixture")
						require.NotNil(t, r.Fingerprint)
						s := r.Fingerprint.Samples[tc.question-1]
						require.Len(t, s.Retries, tc.retries)
						if tc.success {
							require.Len(t, r.Fingerprint.Samples, 3)
							require.Equal(t, "21", s.Answer)
						} else {
							require.Empty(t, s.Answer)
						}
						if tc.question == 3 {
							require.Equal(t, "fixture-1", r.Fingerprint.Samples[0].RequestID)
							require.Equal(t, "fixture-2", r.Fingerprint.Samples[1].RequestID)
							require.Equal(t, "stream_interrupted", s.Retries[0].ErrorCode)
						}
						switch tc.name {
						case "account_changed":
							require.Equal(t, "account_changed", s.StopReason)
						case "unclassified", "permanent":
							require.Equal(t, "unconfirmed_transport", s.StopReason)
						}
						if tc.name == "persistent_reset" {
							require.Equal(t, "retry_limit", s.StopReason)
							require.Equal(t, "network_error", s.ErrorCode)
							require.True(t, strings.HasPrefix(s.RequestID, "probe:"))
						}
						seen := map[string]bool{s.RequestID: true}
						for i, retry := range s.Retries {
							if (tc.question == 3 && i == 0) || tc.name == "done_without_completion" || tc.name == "stream_deadline" {
								continue
							}
							require.Equal(t, "network_error", retry.ErrorCode)
							require.Zero(t, retry.HTTPStatus)
							require.True(t, strings.HasPrefix(retry.RequestID, "probe:"))
							require.False(t, seen[retry.RequestID])
							seen[retry.RequestID] = true
						}
						r.Config = &claim.Config
						b, err := json.Marshal(intelligence.NewPublicRecordDetail(r))
						require.NoError(t, err)
						require.NotContains(t, string(b), "probe:")
						require.NotContains(t, string(b), "private-fixture")
						require.NotContains(t, string(b), "stop_reason")
					})
				})
			}
		}
	}
}
func TestIntelligenceProbeRetryAcrossProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		for _, passthrough := range []bool{false, true} {
			for _, status := range []int{0, 408, 425, 429, 500, 502, 503, 504, 520, 521, 522, 523, 524, 529, 400, 401, 403, 404, 413, 501} {
				t.Run(fmt.Sprintf("%s/pass=%t/status=%d", protocol, passthrough, status), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						svc, claim, u, a := recoveryRetryFixture(t)
						claim.Config.Protocol = protocol
						// Pin endpoint capability so a 404 cannot negotiate a different endpoint.
						a.Extra["openai_responses_supported"] = true
						a.Extra["openai_passthrough"] = passthrough
						if status == 0 {
							u.beforeReply = func(_ context.Context, n int, _ *http.Response) error {
								if n == 1 {
									return io.EOF
								}
								return nil
							}
						} else {
							u.statuses[1] = status
						}
						result := svc.runIntelligenceRecovery(context.Background(), claim, recoverySolScorer)
						switch status {
						case 400, 401, 403, 404, 413, 501:
							require.Len(t, u.ids, 1)
							require.Equal(t, "error", result.Status)
						default:
							require.Len(t, u.ids, 4)
							require.Equal(t, "normal", result.Status)
							require.Equal(t, u.bodies[0], u.bodies[1])
							require.GreaterOrEqual(t, u.at[1].Sub(u.at[0]), time.Second)
						}
					})
				})
			}
		}
	}
}

func TestIntelligenceProbeBufferedInterruptions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"chat_completions", "messages"} {
		for _, tc := range []struct {
			name, wire string
			readErr    error
			retry      bool
		}{
			{"partial", probePartial, nil, true},
			{"done", probeThinking + "data: [DONE]\n\n", nil, true},
			{"reset", probePartial, io.ErrUnexpectedEOF, true},
			{"closed", probePartial, net.ErrClosed, true},
			{"deadline", probePartial, context.DeadlineExceeded, true},
			{"temporary", probePartial + probeTemporary, nil, true},
			{"refused", "data: {\"type\":\"response.refusal.delta\",\"delta\":\"no\"}\n\n", nil, false},
			{"unknown", probePartial, errors.New("unclassified"), false},
		} {
			t.Run(protocol+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					svc, claim, u, _ := recoveryRetryFixture(t)
					claim.Config.Protocol = protocol
					u.payloads = map[int]string{3: tc.wire}
					if tc.readErr != nil {
						u.beforeReply = func(_ context.Context, n int, r *http.Response) error {
							if n == 3 {
								r.Body = io.NopCloser(io.MultiReader(r.Body, iotest.ErrReader(tc.readErr)))
							}
							return nil
						}
					}
					result := svc.runIntelligenceRecovery(context.Background(), claim, recoverySolScorer)
					if tc.retry {
						require.Len(t, u.ids, 4)
						require.Equal(t, "normal", result.Status)
						require.Equal(t, u.bodies[2], u.bodies[3])
					} else {
						require.Len(t, u.ids, 3)
						require.Equal(t, "error", result.Status)
					}
				})
			})
		}
	}
}

func TestIntelligenceProbeGatewayTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		svc, claim, u, a := recoveryRetryFixture(t)
		a.Extra["openai_passthrough"] = false
		svc.cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 8
		u.beforeReply = func(ctx context.Context, n int, r *http.Response) error {
			if n == 1 {
				reader, writer := io.Pipe()
				r.Body = reader
				go func() {
					defer writer.Close()
					_, _ = io.WriteString(writer, probeCreated)
					<-ctx.Done()
				}()
			}
			return nil
		}
		r := svc.runIntelligenceRecovery(context.Background(), claim, recoverySolScorer)
		require.Len(t, u.ids, 4)
		require.Equal(t, "normal", r.Status)
		require.Equal(t, u.bodies[0], u.bodies[1])
		require.Less(t, u.at[1].Sub(u.at[0]), 10*time.Second)
	})
}

func TestIntelligenceProbeExplicitOverload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, tc := range []struct {
			code  string
			calls int
		}{
			{"server_is_overloaded", 4}, {"invalid_api_key", 1}, {"missing_required_parameter", 1}, {"content_policy_violation", 1},
		} {
			t.Run(fmt.Sprintf("%s/pass=%t", tc.code, passthrough), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					svc, claim, u, a := recoveryRetryFixture(t)
					a.Extra["openai_passthrough"] = passthrough
					u.statuses[1] = http.StatusBadRequest
					u.failureBody = fmt.Sprintf(`{"error":{"code":%q,"message":"The service is temporarily unavailable. Please retry later."}}`, tc.code)
					r := svc.runIntelligenceRecovery(context.Background(), claim, recoverySolScorer)
					require.Len(t, u.ids, tc.calls)
					require.Equal(t, tc.calls == 4, r.Status == "normal")
				})
			})
		}
	}
}
