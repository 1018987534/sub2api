//go:build unit

package handler

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"strings"
	"testing"
)

type stabilityBufferedUpstream struct {
	service.HTTPUpstream
	calls []int64
}

func (u *stabilityBufferedUpstream) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.calls = append(u.calls, id)
	status := http.StatusOK
	body := `{"output":"search result"}`
	if strings.Contains(req.URL.Path, "images") {
		body = `{"created":1710000000,"data":[{"b64_json":"aW1hZ2U="}]}`
	}
	if id == 1 {
		status = 502
		body = `{"error":{"type":"server_error","message":"upstream unavailable"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestAccountStabilityBufferedEntrypointsKeepFailedAttempts(t *testing.T) {
	for _, endpoint := range []string{"/v1/alpha/search", "/v1/images/generations"} {
		t.Run(endpoint, func(t *testing.T) {
			mr := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			latency := repository.NewFirstTokenLatencyStatsCache(client)
			rate := service.NewRateLimitService(nil, nil, nil, nil, nil)
			rate.SetFirstTokenLatencyStatsCache(latency)
			upstream := &stabilityBufferedUpstream{}
			retries := 0
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{poolRetryCount: &retries, rateLimitService: rate})
			c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
			c.Request.URL.Path = endpoint
			key, _ := c.Get(string(middleware2.ContextKeyAPIKey))
			key.(*service.APIKey).Group.AllowImageGeneration = true
			if strings.Contains(endpoint, "images") {
				c.Request.Body = io.NopCloser(strings.NewReader(`{"model":"gpt-image-1","prompt":"fixture"}`))
				h.Images(c)
			} else {
				c.Request.Body = io.NopCloser(strings.NewReader(`{"model":"gpt-5.1","commands":{"search_query":[{"q":"fixture"}]}}`))
				h.AlphaSearch(c)
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{1, 2}, upstream.calls)
			got, err := latency.(service.AccountStabilityCache).GetAccountStabilityBatch(context.Background(), []int64{1, 2})
			require.NoError(t, err)
			require.EqualValues(t, 1, got[1].FailureCount)
			require.EqualValues(t, 1, got[2].SuccessCount)
		})
	}
}

func TestAccountStabilityRealEntrypointsKeepFailedAttempts(t *testing.T) {
	for _, endpoint := range []string{"/v1/responses", "/v1/messages", "/v1/chat/completions"} {
		t.Run(endpoint, func(t *testing.T) {
			mr := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			latency := repository.NewFirstTokenLatencyStatsCache(client)
			stats := latency.(service.AccountStabilityCache)
			rate := service.NewRateLimitService(nil, nil, nil, nil, nil)
			rate.SetFirstTokenLatencyStatsCache(latency)
			upstream := &unavailableRetryUpstream{bodies: []string{requestFailoverHTTP2, openAIPassthroughKeepaliveSuccessSSE}}
			retries := 0
			h := newOpenAIPassthroughKeepaliveHandler(t, upstream, openAIKeepaliveTestOptions{poolRetryCount: &retries, forceResponses: true, cache: repository.NewGatewayCache(client), rateLimitService: rate})
			c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
			c.Request.URL.Path = endpoint
			key, _ := c.Get(string(middleware2.ContextKeyAPIKey))
			key.(*service.APIKey).Group.AllowMessagesDispatch = true
			body := requestFailoverBody
			if endpoint != "/v1/responses" {
				body = `{"model":"gpt-5.1","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`
			}
			c.Request.Body = io.NopCloser(strings.NewReader(body))
			switch endpoint {
			case "/v1/responses":
				h.Responses(c)
			case "/v1/messages":
				h.Messages(c)
			default:
				h.ChatCompletions(c)
			}
			require.Contains(t, rec.Body.String(), "ok")
			require.Equal(t, []int64{1, 2}, upstream.calls)
			got, err := stats.GetAccountStabilityBatch(context.Background(), []int64{1, 2})
			require.NoError(t, err)
			require.EqualValues(t, 1, got[1].FailureCount)
			require.Zero(t, got[1].SuccessCount)
			require.EqualValues(t, 1, got[2].SuccessCount)
			require.Zero(t, got[2].FailureCount)
		})
	}
}
