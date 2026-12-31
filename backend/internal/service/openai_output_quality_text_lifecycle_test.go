//go:build unit

package service

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/outputquality"
	"github.com/stretchr/testify/require"
)

func TestOutputQualityTextLifecyclePreservesForwarding(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, kind := range []string{"tool_only", "orphan_text", "completed_empty", "normal_after_placeholder"} {
			name := "native/" + kind
			if passthrough {
				name = "passthrough/" + kind
			}
			t.Run(name, func(t *testing.T) {
				svc, c, rec, collector, root := qualityForwardingFixture(t)
				tool := map[string]any{"id": "call", "type": "function_call", "call_id": "call", "name": "read_file", "arguments": "{}", "status": "completed"}
				output := []any{tool}
				stream := whitespacePreambleFrame("response.created", map[string]any{"response": map[string]any{"id": "resp-lifecycle", "created_at": 1730000000}})
				if kind != "tool_only" {
					stream += whitespacePreambleFrame("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"id": "message", "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}})
				}
				if kind == "completed_empty" || kind == "normal_after_placeholder" {
					text := ""
					if kind == "normal_after_placeholder" {
						text = "answer"
					}
					msg := map[string]any{"id": "message", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": text}}}
					stream += whitespacePreambleFrame("response.output_item.done", map[string]any{"output_index": 0, "item": msg})
					output = []any{msg, tool}
				}
				stream += whitespacePreambleFrame("response.output_item.done", map[string]any{"output_index": 1, "item": tool})
				stream += whitespacePreambleFrame("response.completed", map[string]any{"response": map[string]any{"id": "resp-lifecycle", "status": "completed", "created_at": 1730000000, "output": output, "usage": map[string]any{"input_tokens": 10, "output_tokens": 10}}})
				resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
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
				paths, err := filepath.Glob(filepath.Join(root, "instances", "*.jsonl"))
				require.NoError(t, err)
				require.Len(t, paths, 1)
				body, err := os.ReadFile(paths[0])
				require.NoError(t, err)
				var record outputquality.Record
				require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(string(body))), &record))
				require.Equal(t, kind != "orphan_text", record.Observed)
				require.Equal(t, kind == "orphan_text", record.Partial)
				require.Equal(t, kind == "tool_only", record.NonText)
				if kind == "orphan_text" {
					require.Equal(t, "missing_text_terminal", record.GapReason)
				}
				blank := 0
				if kind == "completed_empty" {
					blank = 1
				}
				require.Equal(t, blank, record.BlankMessages)
			})
		}
	}
}
