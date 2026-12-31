//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/outputquality"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOutputQualityRealStreamingPathsPreserveBytes(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(root, "control.json"), []byte("{\"enabled\":true}"), 0600))
			collector := outputquality.Start(root, "stream-test")
			require.NotNil(t, collector)
			defer collector.Close()
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(context.WithValue(context.Background(), ctxkey.ClientRequestID, "stream-test"))
			c.Set("api_key", &APIKey{ID: 3, Group: &Group{ID: 5, Platform: PlatformOpenAI}})
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}, outputQuality: collector}
			blank := whitespacePreambleMessage(" ")
			blank["status"] = "completed"
			normal := whitespacePreambleMessage("answer")
			normal["status"] = "completed"
			normal["id"] = "normal"
			stream := whitespacePreambleFrame("response.created", map[string]any{"response": map[string]any{"id": "response_test", "created_at": 1730000000}}) +
				whitespacePreambleFrame("response.output_item.done", map[string]any{"item": blank}) +
				whitespacePreambleFrame("response.output_text.delta", map[string]any{"delta": "answer"}) +
				whitespacePreambleFrame("response.output_item.done", map[string]any{"item": normal}) +
				whitespacePreambleFrame("response.completed", map[string]any{"response": map[string]any{"id": "response_test", "status": "completed", "created_at": 1730000000, "output": []any{blank, normal}, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}})
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
			account := &Account{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			var err error
			if passthrough {
				_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-test", "gpt-test")
			} else {
				_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-test", "gpt-test")
			}
			require.NoError(t, err)
			require.Equal(t, stream, rec.Body.String())
			collector.Close()
			files, _ := filepath.Glob(filepath.Join(root, "instances", "*.jsonl"))
			require.Len(t, files, 1)
			b, err := os.ReadFile(files[0])
			require.NoError(t, err)
			var record outputquality.Record
			require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(string(b))), &record))
			require.Equal(t, 1, record.BlankMessages)
			require.True(t, record.Observed)
			require.Equal(t, int64(5), record.GroupID)
		})
	}
}

func qualityForwardingFixture(t *testing.T) (*OpenAIGatewayService, *gin.Context, *httptest.ResponseRecorder, *outputquality.Collector, string) {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "control.json"), []byte("{\"enabled\":true}"), 0600))
	collector := outputquality.Start(root, "protocol-test")
	require.NotNil(t, collector)
	t.Cleanup(collector.Close)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(context.WithValue(context.Background(), ctxkey.ClientRequestID, "protocol-test"))
	c.Set("api_key", &APIKey{ID: 3, Group: &Group{ID: 5, Platform: PlatformOpenAI}})
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}, outputQuality: collector}
	return svc, c, rec, collector, root
}

func requireQualityVerdict(t *testing.T, collector *outputquality.Collector, root string, blank int) {
	t.Helper()
	collector.Close()
	paths, err := filepath.Glob(filepath.Join(root, "instances", "*.jsonl"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	body, err := os.ReadFile(paths[0])
	require.NoError(t, err)
	var record outputquality.Record
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(string(body))), &record))
	require.True(t, record.Observed)
	require.False(t, record.Partial)
	require.Equal(t, blank, record.BlankMessages)
}

func TestOutputQualityNonStreamingPathsPreserveBytes(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			svc, c, rec, collector, root := qualityForwardingFixture(t)
			body := "{\"id\":\"resp_json\",\"object\":\"response\",\"model\":\"gpt-test\",\"status\":\"completed\",\"created_at\":1730000000,\"output\":[{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\" \"}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}"
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
			account := &Account{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			var err error
			if passthrough {
				_, err = svc.handleNonStreamingResponsePassthrough(c.Request.Context(), resp, c, account, "gpt-test", "gpt-test")
			} else {
				_, err = svc.handleNonStreamingResponse(c.Request.Context(), resp, c, account, "gpt-test", "gpt-test")
			}
			require.NoError(t, err)
			require.Equal(t, body, rec.Body.String())
			requireQualityVerdict(t, collector, root, 1)
		})
	}
}

func TestOutputQualityRawChatPathsPreserveBytes(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "json"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			svc, c, rec, collector, root := qualityForwardingFixture(t)
			body := "{\"id\":\"chat-test\",\"object\":\"chat.completion\",\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\" \"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}"
			if stream {
				body = "data: {\"id\":\"chat-test\",\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\" \"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"chat-test\",\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\ndata: [DONE]\n\n"
			}
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			account := &Account{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			var err error
			if stream {
				_, err = svc.streamRawChatCompletions(c, resp, account, "gpt-test", "gpt-test", "gpt-test", nil, nil, time.Now(), 0)
			} else {
				_, err = svc.bufferRawChatCompletions(c, resp, account, "gpt-test", "gpt-test", "gpt-test", nil, nil, time.Now())
			}
			require.NoError(t, err)
			require.Equal(t, body, rec.Body.String())
			requireQualityVerdict(t, collector, root, 1)
		})
	}
}

func TestOutputQualityWebSocketPassthroughTwoTurns(t *testing.T) {
	_, _, _, collector, root := qualityForwardingFixture(t)
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
	svc.outputQuality = collector
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	server, done := startPassthroughLifecycleServerWithHooks(t, ctx, svc, passthroughLifecycleAccount(), func(c *gin.Context) *OpenAIWSIngressHooks {
		c.Set("api_key", &APIKey{ID: 3, Group: &Group{ID: 5, Platform: PlatformOpenAI}})
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.ClientRequestID, "ws-connection"))
		return nil
	})
	defer server.Close()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer client.CloseNow()
	for i := 1; i <= 2; i++ {
		require.NoError(t, client.Write(ctx, coderws.MessageText, []byte("{\"type\":\"response.create\",\"model\":\"gpt-5.4\",\"input\":\"hello\"}")))
		select {
		case <-upstream.writes:
		case <-ctx.Done():
			t.Fatal("upstream did not receive turn")
		}
		text := " "
		if i == 2 {
			text = "answer"
		}
		payload := fmt.Sprintf("{\"type\":\"response.completed\",\"response\":{\"id\":\"response-%d\",\"status\":\"completed\",\"model\":\"gpt-5.4\",\"output\":[{\"id\":\"message-%d\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}", i, i, text)
		upstream.Send(payload)
		_, body, readErr := client.Read(ctx)
		require.NoError(t, readErr)
		require.JSONEq(t, payload, string(body))
	}
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("relay did not finish")
	}
	collector.Close()
	paths, _ := filepath.Glob(filepath.Join(root, "instances", "*.jsonl"))
	require.Len(t, paths, 1)
	body, err := os.ReadFile(paths[0])
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	require.Len(t, lines, 2)
	for i, line := range lines {
		var record outputquality.Record
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		require.True(t, record.Observed)
		require.False(t, record.Partial)
		require.Equal(t, fmt.Sprintf("response-%d", i+1), record.UpstreamRequestID)
		require.Empty(t, record.ClientRequestID)
		if i == 0 {
			require.Equal(t, 1, record.BlankMessages)
		} else {
			require.Zero(t, record.BlankMessages)
		}
	}
}
