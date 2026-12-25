package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	probeCreated   = "data: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}\n\n"
	probeThinking  = "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"thinking\"}\n\n"
	probePartial   = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"98324\"}\n\n"
	probeTemporary = "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"type\":\"server_error\",\"code\":\"server_error\",\"message\":\"Temporary server error, please retry private-example\"}}}\n\n"
	probeLimit     = "data: {\"type\":\"error\",\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"Too many pending requests\"}}\n\n"
)

type probeStreamCase struct {
	name, wire, code            string
	question, failures, retries int
	success                     bool
}

func TestIntelligenceProbeStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []probeStreamCase{
		{"before_output", probeCreated + probeTemporary, "stream_temporary", 1, 1, 1, true},
		{"after_reasoning", probeCreated + probeThinking + probeTemporary, "stream_temporary", 1, 1, 1, true},
		{"second_after_text", probePartial + probeTemporary, "stream_temporary", 2, 1, 1, true},
		{"short_read", probeCreated + probePartial, "stream_interrupted", 1, 1, 1, true},
		{"unexpected_eof", probeCreated + probePartial, "stream_interrupted", 1, 1, 1, true},
		{"limit", probePartial + probeLimit, "stream_limited", 1, 1, 1, true},
		{"limited_before_output", probeCreated + probeLimit, "stream_limited", 1, 1, 1, true},
		{"slot_changed", probePartial + probeTemporary, "stream_temporary", 1, 1, 0, false},
		{"long_cooldown", probePartial + probeLimit, "stream_limited", 1, 1, 0, false},
		{"tenth_success", probePartial + probeTemporary, "stream_temporary", 2, 10, 10, true},
		{"exhausted", probePartial + probeTemporary, "stream_temporary", 1, 11, 10, false},
		{"bad_parameter", probeCreated + "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"type\":\"invalid_request_error\",\"message\":\"Missing required parameter: input\"}}}\n\n", "stream_invalid_request", 1, 1, 0, false},
		{"quota", probePartial + "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"type\":\"server_error\",\"code\":\"insufficient_quota\"}}}\n\n", "stream_rejected", 1, 1, 0, false},
		{"unknown", probePartial + "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"unspecified\"}}}\n\n", "stream_failed", 1, 1, 0, false},
	} {
		for _, passthrough := range []bool{false, true} {
			for _, recovery := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/passthrough=%t/recovery=%t", tc.name, passthrough, recovery), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						tc.check(t, passthrough, recovery)
					})
				})
			}
		}
	}
}

func (tc probeStreamCase) check(t *testing.T, passthrough, recovery bool) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	svc, claim, u, account := recoveryRetryFixture(t)
	claim.Config.Protocol = "responses"
	claim.Config.Model = "gpt-6.3-astra"
	claim.Config.TimeoutSeconds = 900
	account.Extra["openai_passthrough"] = passthrough
	var released []int64
	svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{releasedIDs: &released})
	u.payloads = map[int]string{}
	for i := tc.question; i < tc.question+tc.failures; i++ {
		u.payloads[i] = tc.wire
	}
	u.beforeReply = func(ctx context.Context, n int, r *http.Response) error {
		if n != tc.question {
			return nil
		}
		switch tc.name {
		case "slot_changed":
			changed := *account
			changed.Schedulable = false
			svc.accountRepo = &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{changed}}}
		case "after_reasoning":
			time.Sleep(14779 * time.Millisecond)
		case "unexpected_eof":
			r.Body = io.NopCloser(io.MultiReader(r.Body, iotest.ErrReader(io.ErrUnexpectedEOF)))
		case "limit":
			r.Header.Set("Retry-After", "15")
		case "long_cooldown":
			r.Header.Set("Retry-After", "75")
		}
		return nil
	}
	scorer := func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{"normal"}, nil }
	var r intelligence.Record
	if recovery {
		r = svc.runIntelligenceRecovery(context.Background(), claim, scorer)
		require.Empty(t, r.Answer)
		require.Nil(t, r.Fingerprint)
	} else {
		g := Group{ID: claim.Config.GroupID, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
		account.GroupIDs = []int64{g.ID}
		account.Groups = []*Group{&g}
		delete(account.Extra, intelligencePauseUntilKey)
		delete(account.Extra, intelligenceRecoveryRequiredKey)
		r = svc.runIntelligenceCheck(context.Background(), claim.Config, &g, scorer)
		require.NotNil(t, r.Fingerprint)
		require.GreaterOrEqual(t, len(r.Fingerprint.Samples), tc.question)
		s := r.Fingerprint.Samples[tc.question-1]
		require.Len(t, s.Retries, tc.retries, s.ErrorCode)
		for i, retry := range s.Retries {
			require.Equal(t, tc.code, retry.ErrorCode)
			require.Zero(t, retry.HTTPStatus)
			require.Positive(t, retry.DelayMS)
			require.Equal(t, fmt.Sprintf("fixture-%d", tc.question+i), retry.RequestID)
		}
		require.Equal(t, fmt.Sprintf("fixture-%d", tc.question+tc.retries), s.RequestID)
		require.NotContains(t, r.Answer, "private-example")
		if tc.success {
			require.Equal(t, "21", s.Answer)
			require.Len(t, r.Fingerprint.Samples, 3)
		} else {
			require.Equal(t, "degraded", r.Status)
			require.Equal(t, tc.code, s.ErrorCode)
			require.Zero(t, s.HTTPStatus)
			require.Empty(t, s.Answer)
		}
		r.Config = &claim.Config
		r.Fingerprint = nil
		p := intelligence.NewPublicRecordDetail(r)
		if !tc.success {
			require.Equal(t, "error", p.Status)
			require.True(t, p.Unscorable)
			require.NotNil(t, p.Fingerprint)
			require.Nil(t, p.Fingerprint.Probability)
		}
		b, err := json.Marshal(p)
		require.NoError(t, err)
		for _, priv := range []string{"private-example", "fixture-", tc.code, "request_id", "account_id", "retries"} {
			require.NotContains(t, string(b), priv)
		}
	}
	calls := tc.question + tc.retries
	if tc.success {
		calls = 3 + tc.retries
		require.Equal(t, "normal", r.Status)
	} else if recovery {
		require.Equal(t, "error", r.Status)
	}
	require.Len(t, u.ids, calls)
	require.Equal(t, []int64{account.ID}, released)
	for _, id := range u.ids {
		require.Equal(t, account.ID, id)
	}
	for i := 0; i < tc.retries; i++ {
		require.Equal(t, u.bodies[tc.question-1], u.bodies[tc.question+i])
	}
	if tc.name == "limit" {
		require.GreaterOrEqual(t, u.at[1].Sub(u.at[0]), 15*time.Second)
	}
}

func TestIntelligenceProbeStreamStops(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	c.Request.Header.Set("X-Intelligence-Stream", "true")
	require.Nil(t, startIntelligenceStream(c, nil))
	for _, kind := range []string{"response.completed", "response.done", "response.incomplete", "response.cancelled", "response.refusal.delta", "response.refusal.done"} {
		p := &intelligenceProbeStream{}
		p.observe(kind, nil, nil)
		p.interrupted(nil, nil)
		require.Zero(t, p.delay, kind)
	}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		p := &intelligenceProbeStream{}
		p.interrupted(err, nil)
		require.Zero(t, p.delay)
	}
	for _, code := range []string{"invalid_api_key", "content_filter", "permission_denied", "usage_limit_reached", "model_not_found", "refusal"} {
		payload := []byte(fmt.Sprintf("{\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":%q}}", code))
		p := &intelligenceProbeStream{}
		p.observe("error", payload, nil)
		p.observe("response.failed", []byte(strings.TrimPrefix(probeTemporary, "data: ")), nil)
		p.interrupted(nil, nil)
		require.Zero(t, p.delay, code)
	}
	p := &intelligenceProbeStream{delay: time.Second}
	for _, f := range []*UpstreamFailoverError{{transportOutcomeUnknown: true}, {NextAccountAction: NextAccountStop}, {Stage: GatewayFailureStageAccountAuth}, {Stage: GatewayFailureStageRequestCompatibility}, {BoundUpstreamPassthrough: true}} {
		d, _ := p.retryWindow(f)
		require.Zero(t, d)
	}
}

func TestIntelligenceProbeStreamHistory(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	p := &intelligenceProbeStream{}
	ctx := context.WithValue(context.Background(), intelligenceStreamKey{}, p)
	c.Request = httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", nil)
	for _, id := range []string{"", "id\r\nunsuitable", "Bearer private", "sk-test", strings.Repeat("a", 129)} {
		startIntelligenceStream(c, http.Header{"X-Request-Id": {id}})
		require.Empty(t, p.requestID)
		trace := intelligenceAttemptTrace(&p.requestID)
		require.True(t, strings.HasPrefix(p.requestID, "probe:"))
		require.Len(t, trace, 24)
		require.Equal(t, trace, intelligenceAttemptTrace(&p.requestID))
	}
	startIntelligenceStream(c, http.Header{"X-Request-Id": {"fixture-3"}})
	require.Equal(t, "fixture-3", p.requestID)
	require.NotContains(t, intelligenceAttemptTrace(&p.requestID), "fixture")
}

func TestIntelligenceProbeStreamMultipleFrames(t *testing.T) {
	for _, item := range []string{`{"item":{"type":"function_call"}}`, `{"item":{"type":"message","content":[{"type":"refusal"}]}}`} {
		p := &intelligenceProbeStream{}
		p.observe("response.output_item.added", []byte(item), nil)
		p.interrupted(nil, nil)
		require.Zero(t, p.delay)
	}
	for _, hint := range []string{"19", "75"} {
		p := &intelligenceProbeStream{}
		p.observe("error", []byte(fmt.Sprintf(`{"type":"error","error":{"code":"rate_limit_exceeded","headers":{"retry-after":"%s"}}}`, hint)), nil)
		p.observe("response.failed", []byte(strings.TrimPrefix(probeTemporary, "data: ")), nil)
		if hint == "75" {
			require.Zero(t, p.delay)
		} else {
			require.GreaterOrEqual(t, p.delay, 19*time.Second)
		}
	}
}
