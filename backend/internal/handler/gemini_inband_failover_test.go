//go:build unit

package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiInBandSequenceUpstream struct {
	service.HTTPUpstream
	mu       sync.Mutex
	accounts []int64
}

func (u *geminiInBandSequenceUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.accounts = append(u.accounts, accountID)
	body := "data: {\"error\":{\"code\":503,\"status\":\"UNAVAILABLE\",\"message\":\"busy before output\"}}\n\n"
	if len(u.accounts) > 1 {
		body = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"recovered answer\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":2}}\n\n"
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(bytes.NewBufferString(body))}, nil
}

func TestGeminiInBandFailover_RealHandlerChangesAccountBeforeOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := newCachedBillingEnv(t, 100, 9201, 9202)
	f := &geminiClientCancelFixture{handler: env.h, group: env.group, apiKey: env.apiKey, ctx: context.Background()}
	f.handler.maxAccountSwitchesGemini = 1
	upstream := &geminiInBandSequenceUpstream{}
	f.handler.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, nil, nil, nil, nil, upstream, nil, &config.Config{})
	rec, _ := f.serve(t, "/v1beta/models/*modelAction", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		"{\"contents\":[{\"role\":\"user\",\"parts\":[{\"text\":\"hi\"}]}]}", f.handler.GeminiV1BetaModels)
	require.Len(t, upstream.accounts, 2, "the actual handler must make the second attempt")
	require.NotEqual(t, upstream.accounts[0], upstream.accounts[1], "the failed account must be excluded")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "recovered answer")
	require.NotContains(t, rec.Body.String(), "busy before output")
	require.Eventually(t, func() bool { return len(env.usage.totals()) == 1 }, time.Second, time.Millisecond)
	require.Equal(t, 2, env.usage.first().OutputTokens, "only the successful account is billed")
}

func TestStickySuccessGeminiNativeNextRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cache := &stickyWritebackCache{accountID: 9201, finished: true}
	env := newCachedBillingEnvWithSessionCache(t, cache, 100, 9201, 9202)
	env.accounts[9201].Priority = 0
	f := &geminiClientCancelFixture{handler: env.h, group: env.group, apiKey: env.apiKey, ctx: context.Background()}
	f.handler.maxAccountSwitchesGemini = 1
	upstream := &geminiInBandSequenceUpstream{}
	f.handler.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, nil, nil, nil, nil, upstream, nil, &config.Config{})
	for turn := 1; turn <= 2; turn++ {
		start := len(upstream.accounts)
		f.ctx = service.WithAccountRotation(context.Background())
		rec, _ := f.serve(t, "/v1beta/models/*modelAction", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
			"{\"contents\":[{\"role\":\"user\",\"parts\":[{\"text\":\"hi\"}]}]}", f.handler.GeminiV1BetaModels)
		t.Logf("turn=%d attempts=%v binding=%d", turn, upstream.accounts[start:], cache.accountID)
		require.Equal(t, 200, rec.Code)
		require.Contains(t, rec.Body.String(), "recovered answer")
		require.Equal(t, int64(9202), cache.accountID)
		require.Len(t, cache.calls, turn, "exactly one commit per successful response")
		env.waitForUsage(t, turn)
	}
	require.Equal(t, []int64{9201, 9202, 9202}, upstream.accounts)
	require.Equal(t, cache.calls[0].session, cache.calls[1].session)
}
