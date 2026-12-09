//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWSRequestFailoverTransportEvent(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
		t.Run(mode, func(t *testing.T) {
			upstream := newStagedPassthroughConn()
			upstream.Send(flatHTTP2ErrorPayload)
			cfg := passthroughLifecycleConfig()
			svc := newPassthroughLifecycleService(cfg, upstream)
			account := passthroughLifecycleAccount()
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
			if mode == OpenAIWSIngressModeCtxPool {
				pool := newOpenAIWSConnPool(cfg)
				pool.setClientDialerForTest(&stagedPassthroughDialer{conn: upstream})
				svc.openaiWSPool = pool
			}
			server, done := startPassthroughLifecycleServer(t, context.Background(), svc, account)
			defer server.Close()
			client := dialPassthroughLifecycleClient(t, server)
			defer func() { _ = client.CloseNow() }()
			_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
			require.Error(t, err, "failed frame stays inside the gateway before output")
			select {
			case err := <-done:
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.True(t, failover.ShouldRetryNextAccount())
				require.False(t, failover.RetryableOnSameAccount)
				require.NotEqual(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err))
			case <-time.After(5 * time.Second):
				t.Fatal("transport failure did not return to account selection")
			}
			t.Logf("mode=%s flat_http2_error=next_account same_account_retry=false", mode)
		})
	}
}

const flatHTTP2ErrorPayload = `{"type":"error","code":"upstream_http2_stream_error","message":"Upstream HTTP/2 stream failed"}`

func TestOpenAIStreamTransportEventClassification(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          bool
	}{
		{"flat_http2", flatHTTP2ErrorPayload, true},
		{"nested_http2", `{"type":"error","error":{"code":"upstream_http2_stream_error","message":"Upstream HTTP/2 stream failed"}}`, true},
		{"nested_read", `{"type":"error","error":{"code":"upstream_stream_read_error"}}`, true},
		{"nested_truncated", `{"type":"error","response":{"error":{"code":"upstream_stream_truncated"}}}`, true},
		{"generic_error", `{"type":"error","error":{"message":"upstream rejected request"}}`, false},
		{"message_only", `{"type":"error","message":"Upstream HTTP/2 stream failed"}`, false},
		{"unknown_code", `{"type":"error","code":"upstream_http2_stream_error_other"}`, false},
		{"echo_code", `{"type":"error","error":{"message":"Missing required parameter: instructions"},"echo":{"code":"upstream_http2_stream_error"}}`, false},
		{"invalid_parameter", `{"type":"error","error":{"type":"invalid_request_error","message":"Missing required parameter: instructions"}}`, false},
		{"content_policy", `{"type":"error","error":{"code":"content_policy_violation","message":"Request rejected due to content policy"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(tc.payload)
			message := extractOpenAISSEErrorMessage(payload)
			require.Equal(t, tc.want, openAIStreamErrorEventShouldFailover(payload, message))
			if tc.want {
				account := &Account{Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_count": 3}}
				require.False(t, openAIStreamFailedEventRetryableOnSameAccount(account, payload, message), "transport failures should switch accounts immediately")
			}
		})
	}
}

func TestOpenAIStreamTransportEventReplayBoundary(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		path := "native"
		if passthrough {
			path = "passthrough"
		}
		for _, tc := range []struct {
			name, prefix string
			replay       bool
		}{
			{"before_output", "", true},
			{"whitespace", whitespacePreambleStream(), true},
			{"text", whitespacePreambleFrame("response.output_text.delta", map[string]any{"delta": "answer"}), false},
			{"tool", whitespacePreambleFrame("response.function_call_arguments.delta", map[string]any{"delta": " "}), false},
			{"completed_tool", whitespacePreambleFrame("response.output_item.done", map[string]any{"item": map[string]any{"type": "function_call", "name": "run", "arguments": "", "call_id": "call_1"}}), false},
			{"encrypted_reasoning", whitespacePreambleFrame("response.output_item.added", map[string]any{"item": map[string]any{"type": "reasoning", "encrypted_content": "opaque"}}), false},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				c, rec := newNonStreamingFailoverContext(t)
				svc := newNonStreamingFailoverService()
				account := newNonStreamingFailoverAccount()
				account.Credentials["pool_mode_retry_count"] = 3
				stream := tc.prefix + "event: error\ndata: " + flatHTTP2ErrorPayload + "\n\n"
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				} else {
					_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				}
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.Equal(t, tc.replay, errors.As(err, &failover))
				if tc.replay {
					require.False(t, failover.RetryableOnSameAccount)
					require.Empty(t, rec.Body.String())
				} else {
					require.NotEmpty(t, rec.Body.String())
				}
			})
		}
	}
}

func TestOpenAIStreamTransportEventNonStreaming(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			c, rec := newNonStreamingFailoverContext(t)
			svc := newNonStreamingFailoverService()
			body := sseTerminalBody("error", flatHTTP2ErrorPayload)
			var err error
			if passthrough {
				_, err = svc.handlePassthroughSSEToJSON(newNonStreamingSSEResponse(), c, newNonStreamingFailoverAccount(), body, "gpt-6.1-sol", "gpt-6.1-sol")
			} else {
				_, err = svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, newNonStreamingFailoverAccount(), body, "gpt-6.1-sol", "gpt-6.1-sol")
			}
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.False(t, failover.RetryableOnSameAccount)
			require.Empty(t, rec.Body.String())
		})
	}
}
