//go:build unit

package service

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func whitespacePreambleFrame(event string, fields map[string]any) string {
	fields["type"] = event
	b, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return "event: " + event + "\ndata: " + string(b) + "\n\n"
}

func whitespacePreambleMessage(text string) map[string]any {
	return map[string]any{"id": "msg_placeholder", "type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}
}

func whitespacePreambleStream() string {
	return whitespacePreambleFrame("response.created", map[string]any{"response": map[string]any{"id": "resp_placeholder", "created_at": 1730000000}}) +
		whitespacePreambleFrame("response.output_item.added", map[string]any{"item": whitespacePreambleMessage("")}) +
		whitespacePreambleFrame("response.content_part.added", map[string]any{"part": map[string]any{"type": "output_text", "text": " "}}) +
		whitespacePreambleFrame("response.output_text.delta", map[string]any{"delta": " \t\n"}) +
		whitespacePreambleFrame("response.output_text.done", map[string]any{"text": " "}) +
		whitespacePreambleFrame("response.content_part.done", map[string]any{"part": map[string]any{"type": "output_text", "text": " "}}) +
		whitespacePreambleFrame("response.output_item.done", map[string]any{"item": whitespacePreambleMessage(" ")})
}

func TestOpenAIWhitespacePreambleRetryBoundary(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		path := "native"
		if passthrough {
			path = "passthrough"
		}
		for _, failure := range []struct{ name, body string }{
			{"temporary", temporaryUnavailableFailedSSE},
			{"http2", whitespacePreambleFrame("response.failed", map[string]any{"response": map[string]any{"status": "failed", "error": map[string]any{"code": "upstream_http2_stream_error", "message": "Upstream HTTP/2 stream failed"}}})},
			{"rate_limit", whitespacePreambleFrame("response.failed", map[string]any{"response": map[string]any{"status": "failed", "error": map[string]any{"type": "rate_limit_error", "code": "rate_limit_exceeded", "message": "Rate limit exceeded"}}})},
			{"eof", ""},
		} {
			t.Run(path+"/"+failure.name, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(whitespacePreambleStream() + failure.body))}
				account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				} else {
					_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				}
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Empty(t, rec.Body.String(), "a failed attempt must not leak its placeholder item")
			})
		}
	}
}

func TestOpenAIWhitespacePreamblePreservesCommittedOutput(t *testing.T) {
	for _, tc := range []struct{ name, output string }{
		{"text", whitespacePreambleFrame("response.output_text.delta", map[string]any{"delta": "answer"})},
		{"tool", whitespacePreambleFrame("response.function_call_arguments.delta", map[string]any{"delta": " "})},
		{"empty_completed_tool", whitespacePreambleFrame("response.output_item.done", map[string]any{"item": map[string]any{"type": "function_call", "name": "run", "arguments": "", "call_id": "call_1"}})},
		{"encrypted_reasoning", whitespacePreambleFrame("response.output_item.added", map[string]any{"item": map[string]any{"type": "reasoning", "encrypted_content": "opaque"}})},
		{"completed_reasoning", whitespacePreambleFrame("response.output_item.done", map[string]any{"item": map[string]any{"type": "reasoning", "encrypted_content": "opaque"}})},
	} {
		for _, passthrough := range []bool{false, true} {
			path := "native"
			if passthrough {
				path = "passthrough"
			}
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
				prefix := whitespacePreambleStream() + tc.output
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(prefix + temporaryUnavailableFailedSSE))}
				account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				} else {
					_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				}
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.False(t, errors.As(err, &failover), "committed text, tools and encrypted reasoning cannot be replayed")
				require.Contains(t, rec.Body.String(), "msg_placeholder", "successful prefix keeps original whitespace and message structure")
				require.Contains(t, rec.Body.String(), "response.failed")
			})
		}
	}
}

func TestOpenAIWhitespacePreambleSuccessfulTextCompletionPreservesFrames(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		path := "native"
		if passthrough {
			path = "passthrough"
		}
		t.Run(path, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
			stream := whitespacePreambleStream() + whitespacePreambleFrame("response.output_text.delta", map[string]any{"delta": "answer"}) + whitespacePreambleFrame("response.completed", map[string]any{"response": map[string]any{"id": "resp_placeholder", "created_at": 1730000000, "status": "completed", "output": []any{whitespacePreambleMessage(" answer")}, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}})
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			var err error
			if passthrough {
				_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
			} else {
				_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
			}
			require.NoError(t, err)
			require.Equal(t, stream, rec.Body.String(), "delaying a whitespace preamble must preserve every successful frame byte")
		})
	}
}
