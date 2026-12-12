//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type intelligenceIdentityTransport func(*http.Request) (*http.Response, error)

func (f intelligenceIdentityTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// Exercise the real probe and gateway retry journal together: a failed check
// must not make the next scheduled/manual check inherit exhausted accounts.
func TestIntelligencePeriodicRequestsIsolateFailover(t *testing.T) {
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		t.Run(protocol, func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			group := int64(123)
			cfg := intelligence.DefaultConfig(group)
			cfg.ProbeID, cfg.APIKeyID = 1, 1778
			cfg.Model, cfg.Protocol, cfg.ReasoningEffort = "gpt-6.1-sol", protocol, "low"
			path, expectedBody, err := intelligence.ProbeRequest(cfg)
			require.NoError(t, err)
			var keys, sessions []string
			var inherited []int
			var claimed []bool
			account := &Account{ID: 12491, Platform: PlatformOpenAI}
			probe := &intelligence.HTTPProbe{
				Endpoint: "https://probe.invalid",
				Resolve:  func(context.Context, intelligence.Config) (string, error) { return "fixture-key", nil },
			}
			probe.Client = &http.Client{Transport: intelligenceIdentityTransport(func(req *http.Request) (*http.Response, error) {
				body, readErr := io.ReadAll(req.Body)
				require.NoError(t, readErr)
				require.Equal(t, expectedBody, body, "model, prompt, effort and protocol must stay unchanged")
				require.Equal(t, path, req.URL.Path)
				gc, _ := gin.CreateTestContext(httptest.NewRecorder())
				gc.Request = req
				key := OpenAIRequestFailoverKey(cfg.APIKeyID, &group, cfg.Model, svc.GenerateSessionHash(gc, body), path, body)
				require.Equal(t, key, OpenAIRequestFailoverKey(cfg.APIKeyID, &group, cfg.Model, svc.GenerateSessionHash(gc, body), path, body))
				failed, readErr := svc.OpenAIRequestFailedAccounts(req.Context(), key)
				require.NoError(t, readErr)
				ok, claimErr := svc.BeginOpenAIRequestAttempt(req.Context(), NewOpenAIRequestPreference(key, failed), account)
				require.NoError(t, claimErr)
				keys, sessions = append(keys, key), append(sessions, req.Header.Get("session-id"))
				inherited, claimed = append(inherited, len(failed)), append(claimed, ok)
				// A retry of this SAME request must still exclude its attempted account.
				retryOK, claimErr := svc.BeginOpenAIRequestAttempt(req.Context(), NewOpenAIRequestPreference(key, failed), account)
				require.NoError(t, claimErr)
				require.False(t, retryOK)
				code, payload := http.StatusBadGateway, "{\"error\":\"fixture upstream failure\"}"
				if len(keys) == 2 && ok {
					code = http.StatusOK
					switch protocol {
					case "responses":
						payload = "{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"21\"}]}]}"
					case "chat_completions":
						payload = "{\"choices\":[{\"finish_reason\":\"stop\",\"message\":{\"content\":\"21\"}}]}"
					case "messages":
						payload = "{\"stop_reason\":\"end_turn\",\"content\":[{\"type\":\"text\",\"text\":\"21\"}]}"
					}
				}
				return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(bytes.NewBufferString(payload))}, nil
			})}
			first := probe.Run(context.Background(), cfg)
			second := probe.Run(context.Background(), cfg)
			fmt.Printf("PROTOCOL=%s FIRST=%s SECOND=%s INHERITED=%v CLAIMED=%v SAME_FAILOVER_KEY=%t SAME_BODY=true SAME_REQUEST_RETRY_BLOCKED=true\n", protocol, first.Status, second.Status, inherited, claimed, keys[0] == keys[1])
			require.Equal(t, "error", first.Status)
			require.Equal(t, "检测 HTTP 502", first.Error)
			require.Equal(t, "normal", second.Status)
			require.Equal(t, []int{0, 0}, inherited)
			require.Equal(t, []bool{true, true}, claimed)
			require.NotEqual(t, keys[0], keys[1])
			for _, session := range sessions {
				_, err := uuid.Parse(session)
				require.NoError(t, err)
			}
		})
	}
}
