//go:build unit

package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const unavailableRetryFrame = "event: response.failed\n" +
	`data: {"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","message":"The service is temporarily unavailable. Please retry later."}}}` + "\n\n"

type unavailableRetryUpstream struct {
	service.HTTPUpstream
	bodies   []string
	calls    []int64
	requests [][]byte
	cancel   context.CancelFunc
	statuses []int
}

const unavailableWhitespacePreamble = "event: response.created\n" +
	"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_placeholder\"}}\n\n" +
	"data: {\"type\":\"response.output_text.delta\",\"delta\":\" \"}\n\n" +
	"data: {\"type\":\"response.output_item.done\",\"item\":{\"id\":\"msg_placeholder\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\" \"}]}}\n\n"

const unavailableHTTP2Frame = "event: response.failed\n" +
	"data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"upstream_http2_stream_error\",\"message\":\"Upstream HTTP/2 stream failed\"}}}\n\n"

func (u *unavailableRetryUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.calls = append(u.calls, accountID)
	u.requests = append(u.requests, body)
	if u.cancel != nil {
		u.cancel()
	}
	status := http.StatusOK
	if len(u.statuses) >= len(u.calls) {
		status = u.statuses[len(u.calls)-1]
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(u.bodies[len(u.calls)-1]))}, nil
}

func TestOpenAIResponsesTransportErrorDirectSwitch(t *testing.T) {
	for _, retryCount := range []int{0, 3} {
		for _, tc := range []struct{ name, frame string }{
			{"flat_http2", "event: error\n" + `data: {"type":"error","code":"upstream_http2_stream_error","message":"Upstream HTTP/2 stream failed"}` + "\n\n"},
			{"nested_read", "event: error\n" + `data: {"type":"error","error":{"code":"upstream_stream_read_error","message":"Upstream response stream was interrupted"}}` + "\n\n"},
			{"failed_truncated", "event: response.failed\n" + `data: {"type":"response.failed","response":{"error":{"code":"upstream_stream_truncated","message":"Upstream response stream ended before completion"}}}` + "\n\n"},
		} {
			t.Run(tc.name+"/pool_retry_"+string(rune('0'+retryCount)), func(t *testing.T) {
				upstream := &unavailableRetryUpstream{bodies: []string{tc.frame, openAIPassthroughKeepaliveSuccessSSE}}
				h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{poolRetryCount: &retryCount})
				h.maxAccountSwitches = 50
				c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
				c.Request.Body = io.NopCloser(strings.NewReader(`{"model":"gpt-6.1-sol","stream":true,"reasoning":{"effort":"max"},"input":"hello"}`))
				h.Responses(c)
				t.Logf("accounts=%v completed=%t model=gpt-6.1-sol effort=max pool_retry_count=%d", upstream.calls, strings.Contains(rec.Body.String(), "response.completed"), retryCount)
				require.Equal(t, []int64{1, 2}, upstream.calls)
				require.Contains(t, rec.Body.String(), "response.completed")
				require.NotContains(t, rec.Body.String(), "response.failed")
				require.NotContains(t, rec.Body.String(), "Upstream HTTP/2")
				for _, request := range upstream.requests {
					require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(request, "model").String())
					require.Equal(t, "max", gjson.GetBytes(request, "reasoning.effort").String())
					require.JSONEq(t, string(upstream.requests[0]), string(request))
				}
			})
		}
	}
}

func TestOpenAIResponsesUpstreamToolsCapabilityRetry(t *testing.T) {
	const capabilityError = "{\"type\":\"invalid_request_error\",\"message\":\"gpt-6.1-sol requires Responses for tool calls; this account only supports Chat Completions\"}"
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"http", "{\"error\":" + capabilityError + "}", http.StatusBadRequest},
		{"sse", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":" + capabilityError + "}}\n\n", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &unavailableRetryUpstream{bodies: []string{tc.body, openAIPassthroughKeepaliveSuccessSSE}, statuses: []int{tc.status, http.StatusOK}}
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream)
			h.maxAccountSwitches = 50
			c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
			c.Request.Body = io.NopCloser(strings.NewReader("{\"model\":\"gpt-6.1-sol\",\"stream\":true,\"reasoning\":{\"effort\":\"max\"},\"input\":\"hello\"}"))
			h.Responses(c)
			require.Equal(t, []int64{1, 2}, upstream.calls)
			require.Contains(t, rec.Body.String(), "response.completed")
			require.NotContains(t, rec.Body.String(), "requires Responses")
			require.NotContains(t, rec.Body.String(), "response.failed")
			for _, request := range upstream.requests {
				require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(request, "model").String())
				require.Equal(t, "max", gjson.GetBytes(request, "reasoning.effort").String())
				require.JSONEq(t, string(upstream.requests[0]), string(request))
			}
		})
	}
}

func TestOpenAIResponsesTemporaryUnavailableRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		streams   []string
		max       int
		cancel    bool
		calls     []int64
		completed bool
	}{
		{"next_account_succeeds", []string{unavailableRetryFrame, openAIPassthroughKeepaliveSuccessSSE}, 2, false, []int64{1, 2}, true},
		{"whitespace_then_temporary", []string{unavailableWhitespacePreamble + unavailableRetryFrame, openAIPassthroughKeepaliveSuccessSSE}, 50, false, []int64{1, 2}, true},
		{"whitespace_then_http2", []string{unavailableWhitespacePreamble + unavailableHTTP2Frame, openAIPassthroughKeepaliveSuccessSSE}, 50, false, []int64{1, 2}, true},
		{"whitespace_then_eof", []string{unavailableWhitespacePreamble, openAIPassthroughKeepaliveSuccessSSE}, 50, false, []int64{1, 2}, true},
		{"switch_limit_exhausted", []string{unavailableRetryFrame, unavailableRetryFrame, openAIPassthroughKeepaliveSuccessSSE}, 1, false, []int64{1, 2}, false},
		{"no_more_candidates", []string{unavailableRetryFrame, unavailableRetryFrame, unavailableRetryFrame}, 50, false, []int64{1, 2, 3}, false},
		{"client_canceled", []string{unavailableRetryFrame, openAIPassthroughKeepaliveSuccessSSE}, 2, true, []int64{1}, false},
		{"after_output_stops", []string{`data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n" + unavailableRetryFrame, openAIPassthroughKeepaliveSuccessSSE}, 2, false, []int64{1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &unavailableRetryUpstream{bodies: tc.streams}
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream)
			h.maxAccountSwitches = tc.max
			c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
			request := []byte(`{"model":"gpt-6.1-sol","stream":true,"reasoning":{"effort":"max"},"input":"hello"}`)
			c.Request.Body = io.NopCloser(bytes.NewReader(request))
			if tc.cancel {
				ctx, cancel := context.WithCancel(c.Request.Context())
				defer cancel()
				c.Request = c.Request.WithContext(ctx)
				upstream.cancel = cancel
			}
			h.Responses(c)
			require.Equal(t, tc.calls, upstream.calls, "body=%s", rec.Body.String())
			for _, body := range upstream.requests {
				require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(body, "model").String())
				require.Equal(t, "max", gjson.GetBytes(body, "reasoning.effort").String())
				require.True(t, gjson.GetBytes(body, "stream").Bool())
				require.JSONEq(t, string(upstream.requests[0]), string(body), "normalized request must stay identical across accounts")
			}
			require.Equal(t, tc.completed, strings.Contains(rec.Body.String(), "event: response.completed"))
			if tc.completed {
				require.NotContains(t, rec.Body.String(), "response.failed")
				require.NotContains(t, rec.Body.String(), "temporarily unavailable")
				require.NotContains(t, rec.Body.String(), "msg_placeholder")
				require.NotContains(t, rec.Body.String(), "resp_placeholder")
			}
			if !tc.completed && !tc.cancel {
				require.NotEmpty(t, rec.Body.String(), "exhaustion must return a terminal error")
			}
		})
	}
}
