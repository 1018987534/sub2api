//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

const toolHistoryConflict = `{"error":{"type":"invalid_request_error","code":"tool_call_duplicate_result","message":"Conflicting or ambiguous tool history. Resend one matching call and result."}}`

func TestPreoutputRotationResponses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses []int
		errors   []string
		want     []int64
		accounts int
		budget   int
		success  bool
	}{
		{"tool_conflict", []int{400}, []string{toolHistoryConflict}, []int64{1, 2}, 2, 5, true},
		{"rate_limit_then_conflict", []int{429, 400}, []string{`{"error":{"type":"rate_limit_error"}}`, toolHistoryConflict}, []int64{1, 2, 3}, 3, 5, true},
		{"failed_event", []int{200}, []string{`data: {"type":"response.failed","response":` + toolHistoryConflict + "}\n\n"}, []int64{1, 2}, 2, 5, true},
		{"flat_error", []int{200}, []string{`data: {"type":"error","code":"tool_call_duplicate_result","message":"tool history conflict"}` + "\n\n"}, []int64{1, 2}, 2, 5, true},
		{"unknown_rejection", []int{400}, []string{`{"error":{"type":"invalid_request_error","message":"Unsupported request format on this route"}}`}, []int64{1, 2}, 2, 5, true},
		{"no_other_candidate", []int{400}, []string{toolHistoryConflict}, []int64{1}, 1, 50, false},
		{"incompatible_pool", []int{400, 400}, []string{toolHistoryConflict, toolHistoryConflict}, []int64{1, 2}, 2, 50, false},
		{"budget", []int{429, 400}, []string{`{"error":{"type":"rate_limit_error"}}`, toolHistoryConflict}, []int64{1, 2}, 3, 1, false},
		{"submitted_output", []int{200}, []string{`data: {"type":"response.output_text.delta","delta":"already sent"}` + "\n\n" + `data: {"type":"response.failed","response":` + toolHistoryConflict + "}\n\n"}, []int64{1}, 2, 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			poolRetries := 3
			upstream := &unavailableRetryUpstream{statuses: tc.statuses, bodies: append(tc.errors, openAIPassthroughKeepaliveSuccessSSE)}
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{accountCount: tc.accounts, poolRetryCount: &poolRetries, forceResponses: true})
			h.maxAccountSwitches = tc.budget
			c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
			c.Request = c.Request.WithContext(service.WithAccountRotation(c.Request.Context()))
			h.Responses(c)
			require.Equal(t, tc.want, upstream.calls)
			if tc.success {
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.completed"`), rec.Body.String())
				require.NotContains(t, rec.Body.String(), "tool_call_duplicate_result")
				require.NotContains(t, rec.Body.String(), "ambiguous tool history")
			} else {
				require.NotContains(t, rec.Body.String(), "response.completed")
				if tc.name == "submitted_output" {
					require.Contains(t, rec.Body.String(), "already sent")
				} else {
					require.GreaterOrEqual(t, rec.Code, 400)
				}
			}
		})
	}
}

func TestPreoutputRotationGeminiModelUnavailable(t *testing.T) {
	for _, status := range []int{404, 200, 413, 400} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			cache := &stickyWritebackCache{accountID: 9201, finished: true}
			env := newCachedBillingEnvWithSessionCache(t, cache, 100, 9201, 9202)
			env.accounts[9201].Priority = 0
			f := &geminiClientCancelFixture{handler: env.h, group: env.group, apiKey: env.apiKey, ctx: service.WithAccountRotation(context.Background())}
			f.handler.maxAccountSwitchesGemini = 4
			const success = `data: {"candidates":[{"content":{"parts":[{"text":"recovered answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}` + "\n\n"
			rejection := `{"error":{"code":404,"status":"NOT_FOUND","message":"Model not found"}}`
			switch status {
			case 200:
				rejection = "data: " + rejection + "\n\n"
			case 413:
				rejection = `{"error":{"code":413,"message":"payload too large"}}`
			case 400:
				rejection = `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"tool result mismatch"}}`
			}
			upstream := &unavailableRetryUpstream{statuses: []int{status}, bodies: []string{rejection, success, success}}
			f.handler.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, nil, nil, nil, nil, upstream, nil, &config.Config{})
			for turn := 1; turn <= 2; turn++ {
				rec, _ := f.serve(t, "/v1beta/models/*modelAction", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, f.handler.GeminiV1BetaModels)
				require.Equal(t, 200, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), "recovered answer")
				require.NotContains(t, rec.Body.String(), "NOT_FOUND")
				require.Equal(t, int64(9202), cache.accountID)
				env.waitForUsage(t, turn)
				require.Len(t, env.usage.totals(), turn)
				require.Equal(t, 2, env.usage.first().OutputTokens)
			}
			require.Equal(t, []int64{9201, 9202, 9202}, upstream.calls)
		})
	}
}

func TestPreoutputRotationCountTokens(t *testing.T) {
	for _, endpoint := range []string{"/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		t.Run(endpoint, func(t *testing.T) {
			upstream := &unavailableRetryUpstream{statuses: []int{502, 200, 200}, bodies: []string{`{"error":{"message":"busy"}}`, `{}`, `{"input_tokens":19}`}}
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream)
			c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
			c.Request = c.Request.WithContext(service.WithAccountRotation(c.Request.Context()))
			c.Request.URL.Path = endpoint
			if strings.Contains(endpoint, "messages") {
				key, _ := c.Get(string(middleware.ContextKeyAPIKey))
				key.(*service.APIKey).Group.AllowMessagesDispatch = true
				c.Request.Body = io.NopCloser(strings.NewReader(`{"model":"gpt-5.1","messages":[{"role":"user","content":"hi"}]}`))
				h.CountTokens(c)
			} else {
				h.ResponsesInputTokens(c)
			}
			require.Equal(t, []int64{1, 2, 3}, upstream.calls, rec.Body.String())
			require.Equal(t, 200, rec.Code)
			require.JSONEq(t, `{"input_tokens":19}`, rec.Body.String())
		})
	}
}
