//go:build unit

package handler

import (
	"bytes"
	"context"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"sync"
	"testing"
)

type cyclicHandlerUpstream struct {
	service.HTTPUpstream
	mu        sync.Mutex
	accounts  []int64
	succeedAt int
}

func (u *cyclicHandlerUpstream) Do(_ *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.accounts = append(u.accounts, id)
	status := 502
	body := `{"error":{"code":502,"status":"INTERNAL","message":"fixture unavailable"}}`
	if u.succeedAt > 0 && len(u.accounts) >= u.succeedAt {
		status = 200
		body = `{"candidates":[{"content":{"parts":[{"text":"recovered"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewBufferString(body))}, nil
}
func TestGlobalCyclicRotationGeminiRealHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, entry := range []string{"native", "messages", "chat", "responses"} {
		for _, single := range []bool{false, true} {
			name := entry + "/two"
			if single {
				name = entry + "/single"
			}
			t.Run(name, func(t *testing.T) {
				ids := []int64{9201, 9202}
				if single {
					ids = ids[:1]
				}
				env := newCachedBillingEnv(t, 100, ids...)
				f := &geminiClientCancelFixture{handler: env.h, group: env.group, apiKey: env.apiKey, ctx: service.WithAccountRotation(context.Background())}
				f.handler.maxAccountSwitchesGemini = 5
				upstream := &cyclicHandlerUpstream{succeedAt: 6}
				f.handler.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, nil, nil, nil, nil, upstream, nil, &config.Config{Gateway: config.GatewayConfig{MaxSameAccountRetriesGemini: 4}})
				route, path, body := "/v1beta/models/*modelAction", "/v1beta/models/gemini-2.5-pro:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
				call := f.handler.GeminiV1BetaModels
				switch entry {
				case "messages":
					route = "/v1/messages"
					path = route
					body = `{"model":"gemini-2.5-pro","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
					call = f.handler.Messages
				case "chat":
					route = "/v1/chat/completions"
					path = route
					body = `{"model":"gemini-2.5-pro","messages":[{"role":"user","content":"hi"}]}`
					call = f.handler.ChatCompletions
				case "responses":
					route = "/v1/responses"
					path = route
					body = `{"model":"gemini-2.5-pro","input":"hi"}`
					call = f.handler.Responses
				}
				rec, _ := f.serve(t, route, path, body, call)
				require.Equal(t, 200, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), "recovered")
				require.Len(t, upstream.accounts, 6)
				for i, id := range upstream.accounts {
					if i > 0 && !single {
						require.NotEqual(t, upstream.accounts[i-1], id)
					} else if single {
						require.Equal(t, int64(9201), id)
					}
				}
			})
		}
	}
}
