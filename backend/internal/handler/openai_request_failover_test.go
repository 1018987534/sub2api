//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestOpenAIRequestFailoverCompatibilityEntrypoints(t *testing.T) {
	for _, endpoint := range []string{"/v1/messages", "/v1/chat/completions"} {
		for _, tc := range []struct {
			count       int
			clientRetry bool
		}{{3, false}, {3, true}, {1, true}} {
			clientRetry := tc.clientRetry
			t.Run(endpoint+strconv.Itoa(tc.count)+strconv.FormatBool(clientRetry), func(t *testing.T) {
				server := miniredis.RunT(t)
				client := redis.NewClient(&redis.Options{Addr: server.Addr()})
				t.Cleanup(func() { _ = client.Close() })
				upstream := &unavailableRetryUpstream{bodies: []string{requestFailoverHTTP2, openAIPassthroughKeepaliveSuccessSSE}}
				retries := 3
				h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{accountCount: tc.count, poolRetryCount: &retries, forceResponses: true, cache: repository.NewGatewayCache(client)})
				h.maxAccountSwitches = 50
				if clientRetry {
					h.maxAccountSwitches = 0
				}
				requestBody := `{"model":"gpt-5.1","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`
				invoke := func() string {
					c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
					c.Request.URL.Path = endpoint
					c.Request.Header.Set("session_id", "compat-rotation")
					c.Request.Body = io.NopCloser(strings.NewReader(requestBody))
					key, _ := c.Get(string(middleware2.ContextKeyAPIKey))
					key.(*service.APIKey).Group.AllowMessagesDispatch = true
					if endpoint == "/v1/messages" {
						h.Messages(c)
					} else {
						h.ChatCompletions(c)
					}
					return rec.Body.String()
				}
				result := invoke()
				if clientRetry {
					result = invoke()
				}
				require.Contains(t, result, "ok")
				if tc.count == 1 {
					require.Equal(t, []int64{1, 1}, upstream.calls)
				} else {
					require.Equal(t, []int64{1, 2}, upstream.calls)
				}
				for _, key := range server.Keys() {
					require.False(t, strings.HasPrefix(key, "openai_request_"), "success must clear journal")
				}
				t.Logf("endpoint=%s client_retry=%t accounts=%v completed=true", endpoint, clientRetry, upstream.calls)
			})
		}
	}
}

type unavailableJournalCache struct {
	service.GatewayCache
	writeOnly bool
}

func (c *unavailableJournalCache) GetOpenAIRequestFailedAccounts(context.Context, string) ([]int64, error) {
	if c.writeOnly {
		return nil, nil
	}
	return nil, io.ErrUnexpectedEOF
}
func (*unavailableJournalCache) ClaimOpenAIRequestAccount(context.Context, string, int64, string, time.Duration) (bool, error) {
	return false, io.ErrUnexpectedEOF
}
func (*unavailableJournalCache) FinishOpenAIRequestAccount(context.Context, string, int64, string, bool, time.Duration) error {
	return io.ErrUnexpectedEOF
}
func (*unavailableJournalCache) ClearOpenAIRequestFailedAccounts(context.Context, string) error {
	return io.ErrUnexpectedEOF
}

func TestOpenAIRequestFailoverCacheOutageStopsBeforeUpstream(t *testing.T) {
	for _, writeOnly := range []bool{false, true} {
		server := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: server.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		upstream := &unavailableRetryUpstream{bodies: []string{openAIPassthroughKeepaliveSuccessSSE}}
		h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{cache: &unavailableJournalCache{GatewayCache: repository.NewGatewayCache(client), writeOnly: writeOnly}})
		result := runRequestFailoverTest(t, h, requestFailoverBody)
		require.Contains(t, result, "Account rotation state is unavailable")
		require.Empty(t, upstream.calls, "missing shared state must never become an empty exclusion list")
	}
}

const requestFailoverBody = `{"model":"gpt-6.1-sol","stream":true,"reasoning":{"effort":"max"},"input":"hello"}`
const requestFailoverHTTP2 = "event: error\n" + `data: {"type":"error","code":"upstream_http2_stream_error","message":"Upstream HTTP/2 stream failed"}` + "\n\n"

func runRequestFailoverTest(t *testing.T, h *OpenAIGatewayHandler, body string) string {
	t.Helper()
	c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
	c.Request.Header.Set("session_id", "rotation-session")
	c.Request.Body = io.NopCloser(strings.NewReader(body))
	h.Responses(c)
	return rec.Body.String()
}

func TestOpenAIRequestFailoverFifthAccount(t *testing.T) {
	for _, clientRetries := range []bool{false, true} {
		t.Run(strconv.FormatBool(clientRetries), func(t *testing.T) {
			upstream := &unavailableRetryUpstream{bodies: []string{requestFailoverHTTP2, unavailableRetryFrame, openAIPassthroughKeepaliveOverloadedSSE, unavailableHTTP2Frame, openAIPassthroughKeepaliveSuccessSSE}}
			retries := 3
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{poolRetryCount: &retries, accountCount: 5})
			h.maxAccountSwitches = 50
			if clientRetries {
				h.maxAccountSwitches = 0
			}
			attempts := 1
			if clientRetries {
				attempts = 5
			}
			for i := 0; i < attempts; i++ {
				body := runRequestFailoverTest(t, h, requestFailoverBody)
				require.Equal(t, i == attempts-1, strings.Contains(body, "response.completed"), body)
			}
			t.Logf("client_retries=%t accounts=%v fifth_account_completed=true", clientRetries, upstream.calls)
			require.Equal(t, []int64{1, 2, 3, 4, 5}, upstream.calls)
			for _, request := range upstream.requests {
				require.JSONEq(t, string(upstream.requests[0]), string(request))
			}
		})
	}
}

func TestOpenAIRequestFailoverExhaustionAllowsOneFreshAttempt(t *testing.T) {
	upstream := &unavailableRetryUpstream{bodies: []string{requestFailoverHTTP2, requestFailoverHTTP2, requestFailoverHTTP2, requestFailoverHTTP2, requestFailoverHTTP2, requestFailoverHTTP2, openAIPassthroughKeepaliveSuccessSSE}}
	h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{accountCount: 5})
	h.maxAccountSwitches = 50
	require.Contains(t, runRequestFailoverTest(t, h, requestFailoverBody), "response.completed")
	require.Equal(t, []int64{1, 2, 3, 4, 5, 1, 2}, upstream.calls, "completed round restarts before returning an avoidable failure")
}

func TestOpenAIRequestFailoverAfterOutputRotatesOnClientRetry(t *testing.T) {
	upstream := &unavailableRetryUpstream{bodies: []string{`data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n" + requestFailoverHTTP2, openAIPassthroughKeepaliveSuccessSSE}}
	h := newOpenAIPassthroughKeepaliveHandler(t, upstream)
	h.maxAccountSwitches = 50
	require.Contains(t, runRequestFailoverTest(t, h, requestFailoverBody), "partial")
	require.Equal(t, []int64{1}, upstream.calls, "do not splice a replay onto committed output")
	require.Contains(t, runRequestFailoverTest(t, h, requestFailoverBody), "response.completed")
	require.Equal(t, []int64{1, 2}, upstream.calls, "the client's new request must skip the failed account")
}

func TestOpenAIRequestFailoverSharedCacheSurvivesNewGateway(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := repository.NewGatewayCache(client)
	retries := 3
	upstream := &unavailableRetryUpstream{bodies: []string{requestFailoverHTTP2, openAIPassthroughKeepaliveSuccessSSE, openAIPassthroughKeepaliveSuccessSSE}}
	options := openAIKeepaliveTestOptions{poolRetryCount: &retries, cache: cache}
	first := newOpenAIPassthroughKeepaliveHandler(t, upstream, options)
	first.maxAccountSwitches = 0
	runRequestFailoverTest(t, first, requestFailoverBody)
	second := newOpenAIPassthroughKeepaliveHandler(t, upstream, options)
	require.Contains(t, runRequestFailoverTest(t, second, requestFailoverBody), "response.completed")
	require.Equal(t, []int64{1, 2}, upstream.calls)
	for _, key := range server.Keys() {
		require.False(t, strings.HasPrefix(key, "openai_request_"), "success clears the shared failure journal")
	}
	third := newOpenAIPassthroughKeepaliveHandler(t, upstream, options)
	require.Contains(t, runRequestFailoverTest(t, third, requestFailoverBody), "response.completed")
	require.Equal(t, int64(2), upstream.calls[2], "the successful account retains normal sticky routing")
}

func TestOpenAIRequestFailoverErrorsSwitchDirectly(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"http_401", `{"error":{"message":"Invalid API key"}}`, 401},
		{"http_429", `{"error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`, 429},
		{"http_500", `{"error":{"message":"Internal server error"}}`, 500},
		{"http_502", `{"error":{"message":"Bad gateway"}}`, 502},
		{"http_503", `{"error":{"message":"Service unavailable"}}`, 503},
		{"http_504", `{"error":{"message":"Gateway timeout"}}`, 504},
		{"bare_server", "event: error\n" + `data: {"type":"error","error":{"type":"server_error","message":"Internal server error"}}` + "\n\n", 200},
		{"bare_503", "event: error\n" + `data: {"type":"error","status":503,"message":"Service unavailable"}` + "\n\n", 200},
		{"capacity", openAIPassthroughKeepaliveOverloadedSSE, 200},
		{"temporary", unavailableRetryFrame, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &unavailableRetryUpstream{bodies: []string{tc.body, openAIPassthroughKeepaliveSuccessSSE}, statuses: []int{tc.status, http.StatusOK}}
			retries := 3
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{poolRetryCount: &retries})
			h.maxAccountSwitches = 50
			require.Contains(t, runRequestFailoverTest(t, h, requestFailoverBody), "response.completed")
			require.Equal(t, []int64{1, 2}, upstream.calls)
		})
	}
}

func TestOpenAIRequestFailoverSameAccountBudgetsDisabled(t *testing.T) {
	for _, accountType := range []string{service.AccountTypeAPIKey, service.AccountTypeOAuth} {
		for _, status := range []int{401, 403, 429, 500, 502, 503, 504, 529} {
			account := &service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: accountType, Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_count": 10}}
			failure := &service.UpstreamFailoverError{StatusCode: status, RetryableOnSameAccount: true, SameAccountRetryDeadline: time.Now().Add(time.Minute), RequestScopedTransient: true}
			require.False(t, openAISameAccountRetryAllowed(account, failure, 0))
			require.False(t, wsSameAccountRetryAllowed(account, failure, 0))
		}
	}
}

func TestOpenAIRequestFailoverSingleRouteAcrossGateways(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	upstream := &unavailableRetryUpstream{bodies: []string{requestFailoverHTTP2, openAIPassthroughKeepaliveSuccessSSE}}
	gateway := func() *OpenAIGatewayHandler {
		return newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{accountCount: 1, cache: repository.NewGatewayCache(client)})
	}
	first := gateway()
	first.maxAccountSwitches = 0
	require.NotContains(t, runRequestFailoverTest(t, first, requestFailoverBody), "response.completed")
	require.Equal(t, []int64{1}, upstream.calls)
	require.Contains(t, runRequestFailoverTest(t, gateway(), requestFailoverBody), "response.completed")
	require.Equal(t, []int64{1, 1}, upstream.calls)
	for _, k := range server.Keys() {
		require.False(t, strings.HasPrefix(k, "openai_request_"), "completed request left a stale claim or failure")
	}
}

func TestGlobalCyclicRotationOpenAIRealHandlers(t *testing.T) {
	for _, endpoint := range []string{"/v1/responses", "/v1/messages", "/v1/chat/completions"} {
		for _, count := range []int{1, 2} {
			t.Run(endpoint+strconv.Itoa(count), func(t *testing.T) {
				server := miniredis.RunT(t)
				client := redis.NewClient(&redis.Options{Addr: server.Addr()})
				defer client.Close()
				upstream := &unavailableRetryUpstream{bodies: []string{requestFailoverHTTP2, requestFailoverHTTP2, requestFailoverHTTP2, requestFailoverHTTP2, requestFailoverHTTP2, openAIPassthroughKeepaliveSuccessSSE}}
				h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{accountCount: count, forceResponses: true, cache: repository.NewGatewayCache(client)})
				h.maxAccountSwitches = 5
				c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
				c.Request.URL.Path = endpoint
				c.Request.Header.Set("session_id", "cyclic-real-handlers")
				key, _ := c.Get(string(middleware2.ContextKeyAPIKey))
				key.(*service.APIKey).Group.AllowMessagesDispatch = true
				requestBody := "{\"model\":\"gpt-5.1\",\"stream\":true,\"max_tokens\":32,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}],\"input\":\"hello\"}"
				c.Request.Body = io.NopCloser(strings.NewReader(requestBody))
				switch endpoint {
				case "/v1/messages":
					h.Messages(c)
				case "/v1/chat/completions":
					h.ChatCompletions(c)
				default:
					h.Responses(c)
				}
				require.Contains(t, rec.Body.String(), "ok")
				require.Len(t, upstream.calls, 6)
				for i, id := range upstream.calls {
					if i > 0 && count > 1 {
						require.NotEqual(t, upstream.calls[i-1], id)
					} else if count == 1 {
						require.Equal(t, int64(1), id)
					}
				}
				t.Logf("cyclic endpoint=%s accounts=%v", endpoint, upstream.calls)
			})
		}
	}
}
