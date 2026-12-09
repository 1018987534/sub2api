//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const upstreamToolsUnsupportedBody = "{\"error\":{\"type\":\"invalid_request_error\",\"message\":\"gpt-6.1-sol requires Responses for tool calls; this account only supports Chat Completions\"}}"

func TestOpenAIUpstreamToolsCapabilityClassificationBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"exact", upstreamToolsUnsupportedBody, true},
		{"required_parameter", "{\"error\":{\"type\":\"invalid_request_error\",\"message\":\"Missing required parameter: tools\"}}", false},
		{"echo_only", "{\"error\":{\"type\":\"invalid_request_error\",\"message\":\"Missing required parameter: tools\"},\"echo\":" + strings.TrimPrefix(upstreamToolsUnsupportedBody, "{\"error\":"), false},
		{"unknown_model", strings.ReplaceAll(upstreamToolsUnsupportedBody, "gpt-6.1-sol", "custom-model"), false},
		{"other_error", strings.ReplaceAll(upstreamToolsUnsupportedBody, "requires Responses for tool calls", "does not support reasoning effort none"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, json.Valid([]byte(tc.body)), "classification fixtures must be actual upstream error JSON")
			require.Equal(t, tc.want, shouldFailoverOpenAIPassthroughResponse(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, http.StatusBadRequest, []byte(tc.body)))
		})
	}
}

func TestOpenAIUpstreamToolsCapabilityHTTPRetry(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		path := "native"
		if passthrough {
			path = "passthrough"
		}
		t.Run(path, func(t *testing.T) {
			body := []byte(upstreamToolsUnsupportedBody)
			account := &Account{ID: 12452, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			c, rec := newSolToolsFallbackContext("{\"model\":\"gpt-6.1-sol\",\"input\":\"hello\"}")
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
			resp := &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body)))}
			var err error
			if passthrough {
				require.True(t, shouldFailoverOpenAIPassthroughResponse(account, resp.StatusCode, body))
				err = svc.handleFailoverErrorResponsePassthrough(context.Background(), resp, c, account, nil, body)
			} else {
				_, err = svc.handleErrorResponse(context.Background(), resp, c, account, nil)
			}
			var failure *UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.True(t, failure.ShouldRetryNextAccount())
			require.False(t, failure.ShouldReportAccountScheduleFailure())
			require.False(t, failure.RetryableOnSameAccount)
			require.Empty(t, rec.Body.String())
		})
	}
}

func TestOpenAIUpstreamToolsCapabilityStreamRetry(t *testing.T) {
	for _, event := range []string{"error", "response.failed"} {
		for _, passthrough := range []bool{false, true} {
			path := "native"
			if passthrough {
				path = "passthrough"
			}
			t.Run(path+"/"+event, func(t *testing.T) {
				errorObject := map[string]any{"type": "invalid_request_error", "message": "gpt-6.1-sol requires Responses for tool calls; this account only supports Chat Completions"}
				fields := map[string]any{"error": errorObject}
				if event == "response.failed" {
					fields = map[string]any{"response": map[string]any{"status": "failed", "error": errorObject}}
				}
				stream := whitespacePreambleFrame(event, fields)
				c, rec := newSolToolsFallbackContext("{\"model\":\"gpt-6.1-sol\",\"input\":\"hello\"}")
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
				account := &Account{ID: 12452, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				} else {
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				}
				var failure *UpstreamFailoverError
				require.ErrorAs(t, err, &failure)
				require.True(t, failure.ShouldRetryNextAccount())
				require.False(t, failure.ShouldReportAccountScheduleFailure())
				require.Empty(t, rec.Body.String())
			})
		}
	}
}
