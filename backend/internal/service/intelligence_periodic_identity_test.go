//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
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
			path, fixedBody, err := intelligence.ProbeRequest(cfg)
			require.NoError(t, err)
			var keys, sessions []string
			var inherited []int
			var claimed []bool
			account := &Account{ID: 12491, Platform: PlatformOpenAI}
			probe := &intelligence.HTTPProbe{
				Endpoint:   "https://probe.invalid",
				LoadDubias: func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{"sol"}, nil },
				Resolve:    func(context.Context, intelligence.Config) (string, error) { return "fixture-key", nil },
			}
			probe.Client = &http.Client{Transport: intelligenceIdentityTransport(func(req *http.Request) (*http.Response, error) {
				body, readErr := io.ReadAll(req.Body)
				require.NoError(t, readErr)
				// Validate the actual random challenge. Use a constant payload for the
				// journal comparison below so random prompts cannot mask session reuse.
				var sent struct {
					Input    string `json:"input"`
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				require.NoError(t, json.Unmarshal(body, &sent))
				sample := cfg
				sample.Prompt = sent.Input
				if protocol != "responses" {
					require.Len(t, sent.Messages, 1)
					sample.Prompt = sent.Messages[0].Content
				}
				require.NotEmpty(t, sample.Prompt)
				_, expectedBody, err := intelligence.ProbeRequest(sample)
				require.NoError(t, err)
				require.JSONEq(t, string(expectedBody), string(body))
				require.Equal(t, path, req.URL.Path)
				gc, _ := gin.CreateTestContext(httptest.NewRecorder())
				gc.Request = req
				key := OpenAIRequestFailoverKey(cfg.APIKeyID, &group, cfg.Model, svc.GenerateSessionHash(gc, fixedBody), path, fixedBody)
				require.Equal(t, key, OpenAIRequestFailoverKey(cfg.APIKeyID, &group, cfg.Model, svc.GenerateSessionHash(gc, fixedBody), path, fixedBody))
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
				if len(keys) > 1 && ok {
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
			require.Equal(t, "error", first.Status)
			require.Equal(t, "sample_failed", first.Error)
			require.Len(t, first.Fingerprint.Samples, 1)
			require.Equal(t, 502, first.Fingerprint.Samples[0].HTTPStatus)
			require.Equal(t, "normal", second.Status)
			require.Len(t, second.Fingerprint.Samples, 3)
			require.Equal(t, []int{0, 0, 0, 0}, inherited)
			require.Equal(t, []bool{true, true, true, true}, claimed)
			require.NotEqual(t, keys[0], keys[1])
			for _, session := range sessions {
				_, err := uuid.Parse(session)
				require.NoError(t, err)
			}
		})
	}
}
