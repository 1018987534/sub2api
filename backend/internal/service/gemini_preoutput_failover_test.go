//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The same first-event failure must reach account selection through every
// public Gemini protocol, without committing a client response or usage.
func TestGeminiPreoutputFailover_PublicProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"native", "messages", "chat", "responses"} {
		for _, stream := range []bool{false, true} {
			for _, status := range []int{429, 503} {
				t.Run(fmt.Sprintf("%s/stream=%t/status=%d", protocol, stream, status), func(t *testing.T) {
					payload := fmt.Sprintf(`{"error":{"code":%d,"message":"The service is busy. Please retry later.","status":"RESOURCE_EXHAUSTED"}}`, status)
					contentType := "application/json"
					if stream {
						payload = ": keepalive\n\ndata: " + payload + "\n\n"
						contentType = "text/event-stream"
					}
					svc := newGeminiSignalService(contentType, payload)
					c, rec := newGeminiNativeTestContext(t)
					account := geminiPoolModeAPIKeyAccount()
					var result *ForwardResult
					var err error
					switch protocol {
					case "native":
						action := "generateContent"
						if stream {
							action = "streamGenerateContent"
						}
						result, err = svc.ForwardNative(context.Background(), c, account, "gemini-2.5-flash", action, stream, geminiSignalTestRequest())
					case "messages":
						body := fmt.Sprintf(`{"model":"gemini-2.5-flash","stream":%t,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`, stream)
						result, err = svc.Forward(context.Background(), c, account, []byte(body))
					case "chat":
						body := fmt.Sprintf(`{"model":"gemini-2.5-flash","stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream)
						result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body))
					case "responses":
						body := fmt.Sprintf(`{"model":"gemini-2.5-flash","stream":%t,"store":false,"input":"hi"}`, stream)
						result, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(body))
					}
					require.Nil(t, result, "failed output must not be recorded as successful usage")
					var failover *UpstreamFailoverError
					require.True(t, errors.As(err, &failover), "expected account failover, got %T: %v", err, err)
					require.Equal(t, status, failover.StatusCode)
					require.True(t, failover.ShouldRetryNextAccount())
					require.False(t, c.Writer.Written(), "error and keepalive must not reach the client before failover")
					require.Empty(t, rec.Body.String())
				})
			}
		}
	}
}

func TestGeminiPreoutputFailover_AfterSemanticOutputDoesNotReplay(t *testing.T) {
	for _, protocol := range []string{"native", "messages", "chat", "responses"} {
		for name, part := range map[string]string{
			"text":     `{"text":"partial"}`,
			"thinking": `{"thought":true,"text":"reasoning","thoughtSignature":"opaque-signature"}`,
			"tool":     `{"functionCall":{"name":"lookup","args":{"id":1}}}`,
			"image":    `{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}`,
		} {
			t.Run(protocol+"/"+name, func(t *testing.T) {
				body := fmt.Sprintf("data: {\"candidates\":[{\"content\":{\"parts\":[%s]}}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":2}}\n\n", part) +
					"data: {\"error\":{\"code\":429,\"message\":\"busy after output\",\"status\":\"RESOURCE_EXHAUSTED\"}}\n\n"
				svc := newGeminiSignalService("text/event-stream", body)
				stateCache := &geminiResponsesStateMemoryCache{}
				svc.cache = stateCache
				c, rec := newGeminiNativeTestContext(t)
				account := geminiPoolModeAPIKeyAccount()
				var result *ForwardResult
				var err error
				switch protocol {
				case "native":
					result, err = svc.ForwardNative(context.Background(), c, account, "gemini-2.5-flash", "streamGenerateContent", true, geminiSignalTestRequest())
				case "messages":
					result, err = svc.Forward(context.Background(), c, account, []byte(`{"model":"gemini-2.5-flash","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
				case "chat":
					result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(`{"model":"gemini-2.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
				case "responses":
					result, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(`{"model":"gemini-2.5-flash","stream":true,"store":false,"input":"hi"}`))
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, 10, result.Usage.InputTokens)
				require.Equal(t, 2, result.Usage.OutputTokens)
				require.Contains(t, rec.Body.String(), "busy after output")
				require.NotContains(t, rec.Body.String(), "response.completed")
				require.NotContains(t, rec.Body.String(), "message_stop")
				streamErrors := GetOpsStreamErrors(c)
				require.Len(t, streamErrors, 1)
				require.Equal(t, http.StatusTooManyRequests, streamErrors[0].IntendedStatus)
				require.Zero(t, stateCache.setCalls, "failed streams must not store a successful Responses history")
			})
		}
	}
}

func TestGeminiPreoutputFailover_AntigravityProtocols(t *testing.T) {
	for _, protocol := range []string{"native", "messages", "chat", "responses"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", protocol, stream), func(t *testing.T) {
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader("data: {\"response\":{\"error\":{\"code\":429,\"message\":\"busy\",\"status\":\"RESOURCE_EXHAUSTED\"}}}\n\n")),
				}}}
				svc := &AntigravityGatewayService{
					settingService: NewSettingService(&antigravitySettingRepoStub{}, &config.Config{}),
					tokenProvider:  &AntigravityTokenProvider{}, httpUpstream: upstream,
				}
				account := &Account{ID: 101, Name: "in-band-test", Platform: PlatformAntigravity, Type: AccountTypeOAuth,
					Credentials: map[string]any{"access_token": "test-token", antigravityProjectIDFallbackCredentialKey: "test-project", "model_mapping": map[string]any{"gemini-2.5-flash": "gemini-2.5-flash"}}}
				c, rec := newGeminiNativeTestContext(t)
				var result *ForwardResult
				var err error
				if protocol == "native" {
					result, err = svc.ForwardGemini(context.Background(), c, account, "gemini-2.5-flash", "streamGenerateContent", stream, geminiSignalTestRequest(), false)
				} else if protocol == "messages" {
					body := fmt.Sprintf(`{"model":"gemini-2.5-flash","stream":%t,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`, stream)
					result, err = svc.Forward(context.Background(), c, account, []byte(body), false)
				} else if protocol == "chat" {
					body := fmt.Sprintf(`{"model":"gemini-2.5-flash","stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream)
					result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body), nil)
				} else {
					body := fmt.Sprintf(`{"model":"gemini-2.5-flash","stream":%t,"input":"hi"}`, stream)
					result, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)
				}
				require.Nil(t, result)
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
				require.Len(t, upstream.requestBodies, 1)
				require.False(t, c.Writer.Written())
				require.Empty(t, rec.Body.String())
			})
		}
	}
}

func TestGeminiPreoutputFailover_CollectedLateErrors(t *testing.T) {
	for _, source := range []string{"gemini", "antigravity"} {
		for _, protocol := range []string{"native", "messages", "chat", "responses"} {
			t.Run(source+"/"+protocol, func(t *testing.T) {
				body := "data: " + `{"response":{"candidates":[{"content":{"parts":[{"text":"uncommitted partial"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}}` + "\n\n" +
					"data: " + `{"response":{"error":{"code":503,"message":"busy after collection","status":"UNAVAILABLE"}}}` + "\n\n"
				c, recorder := newGeminiNativeTestContext(t)
				account := &Account{ID: 101, Name: "late-error", Platform: PlatformGemini, Type: AccountTypeOAuth,
					Credentials: map[string]any{"access_token": "test-token", "project_id": "test-project"}}
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{StatusCode: 200,
					Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}}}
				svc := &GeminiMessagesCompatService{tokenProvider: &GeminiTokenProvider{}, httpUpstream: upstream, cfg: &config.Config{}}
				stateCache := &geminiResponsesStateMemoryCache{}
				svc.cache = stateCache
				ag := newAntigravityCompatService(config.GatewayConfig{}, upstream)
				if source == "antigravity" {
					account.Platform = PlatformAntigravity
				}
				var result *ForwardResult
				var err error
				switch protocol {
				case "native":
					if source == "gemini" {
						result, err = svc.ForwardNative(context.Background(), c, account, "gemini-2.5-flash", "generateContent", false, geminiSignalTestRequest())
					} else {
						result, err = ag.ForwardGemini(context.Background(), c, account, "gemini-2.5-flash", "generateContent", false, geminiSignalTestRequest(), false)
					}
				case "messages":
					request := []byte(`{"model":"gemini-2.5-flash","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`)
					if source == "gemini" {
						result, err = svc.Forward(context.Background(), c, account, request)
					} else {
						result, err = ag.Forward(context.Background(), c, account, request, false)
					}
				case "chat":
					request := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`)
					if source == "gemini" {
						result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, request)
					} else {
						result, err = ag.ForwardAsChatCompletions(context.Background(), c, account, request, nil)
					}
				case "responses":
					request := []byte(`{"model":"gemini-2.5-flash","input":"hi","store":true}`)
					if source == "gemini" {
						result, err = svc.ForwardAsResponses(context.Background(), c, account, request)
					} else {
						result, err = ag.ForwardAsResponses(context.Background(), c, account, request, nil)
					}
				}
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, 503, failover.StatusCode)
				require.Nil(t, result)
				require.False(t, c.Writer.Written())
				require.Empty(t, recorder.Body.String())
				require.Len(t, upstream.requestBodies, 1)
				require.Zero(t, stateCache.setCalls)
			})
		}
	}
}

func TestGeminiPreoutputFailover_AntigravityAfterOutput(t *testing.T) {
	for _, protocol := range []string{"native", "messages", "chat", "responses", "vertex-messages"} {
		for name, part := range map[string]string{
			"text":     `{"text":"partial"}`,
			"thinking": `{"thought":true,"text":"reasoning","thoughtSignature":"opaque-signature"}`,
			"tool":     `{"functionCall":{"name":"lookup","args":{"id":1}}}`,
		} {
			t.Run(protocol+"/"+name, func(t *testing.T) {
				body := fmt.Sprintf("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[%s]}}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":2}}}\n\n", part) +
					"data: " + `{"response":{"error":{"code":429,"message":"provider-private-account busy","status":"RESOURCE_EXHAUSTED"}}}` + "\n\n"
				resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
				svc := newAntigravityCompatService(config.GatewayConfig{}, nil)
				c, recorder := newGeminiNativeTestContext(t)
				account := newAntigravityCompatAccount(AccountTypeOAuth)
				var result *antigravityStreamResult
				var err error
				switch protocol {
				case "native":
					result, err = svc.handleGeminiStreamingResponse(c, resp, time.Now(), account)
				case "messages":
					result, err = svc.handleClaudeStreamingResponse(c, resp, time.Now(), "gemini-2.5-flash", account)
				case "chat":
					result, err = svc.handleChatCompletionsStreamingFromAntigravity(c, resp, time.Now(), "gemini-2.5-flash", true, account)
				case "responses":
					result, err = svc.handleResponsesStreamingFromAntigravity(c, resp, time.Now(), "gemini-2.5-flash", account)
				case "vertex-messages":
					gemini := &GeminiMessagesCompatService{cfg: &config.Config{}}
					streamResult, streamErr := gemini.handleStreamingResponseWithAntigravity(c, resp, time.Now(), "gemini-2.5-flash", account)
					err = streamErr
					if streamResult != nil {
						require.False(t, streamResult.finished)
						result = &antigravityStreamResult{usage: streamResult.usage}
					}
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, 10, result.usage.InputTokens)
				require.Equal(t, 2, result.usage.OutputTokens)
				require.Contains(t, recorder.Body.String(), "error")
				require.NotContains(t, recorder.Body.String(), "message_stop")
				require.NotContains(t, recorder.Body.String(), "response.completed")
				require.NotContains(t, recorder.Body.String(), "data: [DONE]")
				if protocol != "native" {
					require.NotContains(t, recorder.Body.String(), "provider-private-account")
				}
				errors := GetOpsStreamErrors(c)
				require.Len(t, errors, 1)
				require.Equal(t, 429, errors[0].IntendedStatus)
			})
		}
	}
}

func TestGeminiPreoutputFailover_ResponseReplayAndBoundaries(t *testing.T) {
	for name, body := range map[string]string{
		"wrapped signature":  "data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"thoughtSignature\":\"opaque\"}]}}]}}\n\n",
		"non-primary tool":   "data: {\"candidates\":[{\"index\":1,\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"tool\"}}]}}]}\n\n",
		"content policy":     "data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"}}\n\n",
		"invalid request":    "data: {\"error\":{\"code\":400,\"message\":\"invalid parameter\",\"status\":\"INVALID_ARGUMENT\"}}\n\n",
		"healthy read-ahead": ": ping\n\ndata: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]}}]}\n\ndata: [DONE]\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			prepared, err := prepareGeminiUpstreamResponse(context.Background(), resp, true, &config.Config{})
			require.NoError(t, err)
			require.Equal(t, 200, prepared.StatusCode)
			got, err := io.ReadAll(prepared.Body)
			require.NoError(t, err)
			require.Equal(t, body, string(got), "preflight must preserve all buffered and unread bytes")
		})
	}
	t.Run("large non-stream image remains intact", func(t *testing.T) {
		body := `{"candidates":[{"content":{"parts":[{"inlineData":{"data":"` + strings.Repeat("a", geminiPreoutputPreludeLimit+1024) + `"}}]}}]}`
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
		prepared, err := prepareGeminiUpstreamResponse(context.Background(), resp, false, &config.Config{})
		require.NoError(t, err)
		got, err := io.ReadAll(prepared.Body)
		require.NoError(t, err)
		require.Equal(t, body, string(got))
	})
	t.Run("upstream idle timeout closes the blocked body", func(t *testing.T) {
		reader, writer := io.Pipe()
		defer writer.Close()
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: reader}
		start := time.Now()
		_, err := prepareGeminiUpstreamResponse(context.Background(), resp, true, &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}})
		require.ErrorContains(t, err, "timeout before output")
		require.Less(t, time.Since(start), 3*time.Second)
	})
	t.Run("client cancellation closes a blocked prelude", func(t *testing.T) {
		reader, writer := io.Pipe()
		defer writer.Close()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(10*time.Millisecond, cancel)
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: reader}
		_, err := prepareGeminiUpstreamResponse(ctx, resp, true, &config.Config{})
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("countTokens stays a healthy non-generation response", func(t *testing.T) {
		svc := newGeminiSignalService("application/json", `{"totalTokens":2}`)
		c, rec := newGeminiNativeTestContext(t)
		result, err := svc.ForwardNative(context.Background(), c, geminiPoolModeAPIKeyAccount(), "gemini-2.5-flash", "countTokens", false, geminiSignalTestRequest())
		require.NoError(t, err)
		require.NotNil(t, result)
		require.JSONEq(t, `{"totalTokens":2}`, rec.Body.String())
	})
}

func TestGeminiPreoutputFailover_BoundCacheAndRequestErrors(t *testing.T) {
	t.Run("missing cache remains request scoped", func(t *testing.T) {
		svc := newGeminiSignalService("application/json", geminiCachedContentNotFoundBody)
		c, rec := newGeminiNativeTestContext(t)
		_, err := svc.ForwardNative(context.Background(), c, geminiDefaultPolicyAPIKeyAccount(), "gemini-2.5-flash", "generateContent", false, []byte(geminiCachedContentRequestBody))
		var failover *UpstreamFailoverError
		require.Error(t, err)
		require.False(t, errors.As(err, &failover))
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.True(t, IsOpsRequestScopedError(c))
	})
	t.Run("bound cache stays on its owner", func(t *testing.T) {
		svc := newGeminiSignalService("application/json", `{"error":{"code":503,"status":"UNAVAILABLE","message":"busy"}}`)
		c, rec := newGeminiNativeTestContext(t)
		ctx := WithGeminiCachedContentBound(context.Background())
		account := &Account{ID: 711, Platform: PlatformGemini, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "test-key", "base_url": "https://gateway.example.com", "explicit_cache_upstream": true}}
		_, err := svc.ForwardNative(ctx, c, account, "gemini-2.5-flash", "generateContent", false, geminiSignalTestRequest())
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.True(t, failover.BoundUpstreamPassthrough)
		require.False(t, failover.RetryableOnSameAccount)
		require.Empty(t, rec.Body.String())
	})
}

func TestGeminiPreoutputFailover_EmptyAndPreamble(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, body := range []string{
		"", ": ping\n\n", "data: {}\n\n", "data: [DONE]\n\n",
		"data: {\"modelVersion\":\"gemini-2.5-flash\"}\n\n",
		"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"  \"}]}}]}\n\n" +
			"data: {\"error\":{\"code\":429,\"message\":\"busy\",\"status\":\"RESOURCE_EXHAUSTED\"}}\n\n",
	} {
		t.Run(fmt.Sprintf("body=%q", body), func(t *testing.T) {
			svc := newGeminiSignalService("text/event-stream", body)
			c, rec := newGeminiNativeTestContext(t)
			result, err := svc.ForwardNative(context.Background(), c, geminiPoolModeAPIKeyAccount(), "gemini-2.5-flash", "streamGenerateContent", true, geminiSignalTestRequest())
			require.Nil(t, result)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Contains(t, []int{http.StatusTooManyRequests, http.StatusBadGateway}, failover.StatusCode)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
		})
	}
}
