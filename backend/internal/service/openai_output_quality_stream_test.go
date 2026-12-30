//go:build unit

package service

import (
	"context"
	"encoding/json"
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
