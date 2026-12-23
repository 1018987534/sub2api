//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Keep the session, not the turn, stable. Check every outbound attempt, not just
// the billed account or a cache read immediately after failover.
func TestStickySuccessAcrossRequests(t *testing.T) {
	testStickySuccessAcrossRequests(t, 1, false)
}

// C is the cached owner but is not in this request's eligible pool. The first
// actual attempt is A; exercise the real Redis compare-and-bind implementation.
func TestStickySuccessSkippedOwnerAcrossRequests(t *testing.T) {
	testStickySuccessAcrossRequests(t, 3, false)
}

func TestPreoutputRotationStickyToolConflict(t *testing.T) {
	testStickySuccessAcrossRequests(t, 1, true)
}

func testStickySuccessAcrossRequests(t *testing.T, owner int64, conflict bool) {
	for _, endpoint := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
		t.Run(endpoint, func(t *testing.T) {
			server := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: server.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			cache := repository.NewGatewayCache(client)
			ctx := context.Background()
			const session = "stable-success-session"
			key := "openai:" + service.DeriveSessionHashFromSeed(session)
			require.NoError(t, cache.SetSessionAccountID(ctx, 3135, key, owner, time.Hour))
			upstream := &stickySuccessSequenceUpstream{conflict: conflict}
			rate := 0.1
			accounts := make([]service.Account, 2)
			for i := range accounts {
				accounts[i] = service.Account{ID: int64(i + 1), Name: "affinity", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: i, GroupIDs: []int64{3135}, RateMultiplier: &rate, Credentials: map[string]any{"api_key": "test-key", "base_url": "https://upstream.example"}, Extra: map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses"}}
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			for turn, want := range []int64{2, 2, 1, 1} {
				gw := service.NewOpenAIGatewayService(openAIImagesFailoverAccountRepo{accounts: accounts}, nil, nil, nil, nil, nil, cache, cfg, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
				h := NewOpenAIGatewayHandler(gw, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
				h.maxAccountSwitches = 2
				c, rec, _ := newOpenAIPassthroughKeepaliveContext(t)
				c.Request.URL.Path = endpoint
				if conflict {
					c.Request = c.Request.WithContext(service.WithAccountRotation(c.Request.Context()))
				}
				if owner == 1 {
					c.Request.Header.Set("session_id", session)
				} else {
					c.Request.Header.Set("session-id", session)
				}
				v, _ := c.Get(string(middleware2.ContextKeyAPIKey))
				g := v.(*service.APIKey).Group
				g.Hydrated, g.Status, g.SubscriptionType = true, service.StatusActive, service.SubscriptionTypeStandard
				g.AllowMessagesDispatch, g.ProfitControlEnabled, g.ProfitMinMargin, g.RateMultiplier = true, true, 0.5, 10
				c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, g))
				body := `{"model":"gpt-5.1","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`
				if endpoint == "/v1/responses" {
					body = requestFailoverBody
				}
				body = strings.Replace(body, "hello", []string{"one", "two", "three", "four"}[turn], 1)
				c.Request.Body = io.NopCloser(strings.NewReader(body))
				start := len(upstream.calls)
				switch endpoint {
				case "/v1/responses":
					h.Responses(c)
				case "/v1/messages":
					h.Messages(c)
				default:
					h.ChatCompletions(c)
				}
				require.Contains(t, rec.Body.String(), "ok", "attempts=%v", upstream.calls)
				got, err := cache.GetSessionAccountID(ctx, 3135, key)
				require.NoError(t, err)
				t.Logf("turn=%d attempts=%v binding=%d", turn+1, upstream.calls[start:], got)
				if got != want {
					t.Errorf("turn %d: bound %d, want %d", turn+1, got, want)
				}
			}
			require.Equal(t, []int64{1, 2, 2, 2, 1, 1}, upstream.calls)
		})
	}
}

type stickySuccessSequenceUpstream struct {
	service.HTTPUpstream
	calls    []int64
	conflict bool
}

func (u *stickySuccessSequenceUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.calls = append(u.calls, accountID)
	fail := strings.Contains(string(body), "one") && accountID == 1 || strings.Contains(string(body), "three") && accountID == 2
	if fail && u.conflict {
		return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(toolHistoryConflict))}, nil
	}
	if fail {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"upstream unavailable"}}`))}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(openAIPassthroughKeepaliveSuccessSSE))}, nil
}

func TestStickySuccessDoesNotPublishIncompleteTurn(t *testing.T) {
	cache := &stickyWritebackCache{finished: true}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	gw := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, cache, cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := &OpenAIGatewayHandler{gatewayService: gw}
	ctx := service.WithStickySuccessOnly(context.Background())
	for _, result := range []*service.OpenAIForwardResult{nil, {ClientDisconnect: true}, {OpenAIWSMode: true}, {OpenAIWSMode: true, UpstreamTerminalEvent: "response.failed"}, {OpenAIWSMode: true, UpstreamTerminalEvent: "response.incomplete"}} {
		h.commitStickySuccess(ctx, nil, "session", 2, result, nil)
	}
	require.Empty(t, cache.calls)
	h.commitStickySuccess(ctx, nil, "session", 2, &service.OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"}, nil)
	require.Len(t, cache.calls, 1)
	require.Equal(t, int64(2), cache.accountID)
}
