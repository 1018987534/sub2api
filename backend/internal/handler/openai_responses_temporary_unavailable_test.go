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
}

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
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(u.bodies[len(u.calls)-1]))}, nil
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
			}
			if !tc.completed && !tc.cancel {
				require.NotEmpty(t, rec.Body.String(), "exhaustion must return a terminal error")
			}
		})
	}
}
