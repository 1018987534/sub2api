package intelligence

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProbeStreamSingleEventLimitAndCompletion(t *testing.T) {
	const answer = "  aB, 13, 中文 \n"
	completed := func(text string) string {
		raw, _ := json.Marshal(text)
		return "event: response.completed\r\n" + `data: {"type":"response.completed",` + "\r\n" +
			`data: "response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":` + string(raw) + `}]}]}}`
	}
	frame := completed(answer)
	const noMessage = `data: {"type":"response.completed","response":{"status":"completed","output":[]}}` + "\n\n"
	const parts = `data: {"type":"response.output_text.delta","delta":"字母 a"}` + "\n\n" +
		`data: {"type":"response.output_text.delta","delta":"bc 42"}` + "\n\n"
	long := strings.Repeat("z", maxStoredAnswerBytes+1)
	delta := `data: {"type":"response.output_text.delta","delta":"` + strings.Repeat("a", 1024) + "\"}\n\n"
	stream := strings.Repeat(delta, 2048) + frame + "\r\n\r\ndata: [DONE]\n\n"
	require.Greater(t, len(stream), MaxProbePayloadBytes)
	for _, tc := range []struct {
		name, body, want, code string
		step                   int
	}{
		{"large stream", stream, answer, "", 1237},
		{"byte chunks with no final newline", frame, answer, "", 1},
		{"completed only", frame + "\n\n", answer, "", 512},
		{"completed with streamed text", parts + noMessage, "字母 abc 42", "", 1},
		{"terminal message wins", parts + frame, answer, "", 7},
		{"completed refusal", "data: {\"type\":\"response.refusal.delta\",\"delta\":\"no\"}\n\n" + noMessage, "no", "", 12},
		{"ignore hidden text", "data: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"reason\"}\n\n" + noMessage, "", "response_invalid", 12},
		{"cancelled after partial text", parts + "data: {\"type\":\"response.cancelled\"}\n\n" + frame, "", "response_invalid", 9},
		{"partial text not completed", parts + strings.Replace(noMessage, `"status":"completed"`, `"status":"incomplete"`, 1), "", "response_invalid", 11},
		{"never score truncated deltas", strings.Repeat(delta, 2049) + noMessage, "", "response_too_large", 1301},
		{"missing completion", delta + "data: [DONE]\n\n", "", "response_invalid", 3},
		{"failure before completion", "data: {\"type\":\"response.failed\"}\n\n" + frame, "", "response_invalid", 19},
		{"incomplete event", "data: {\"type\":\"response.incomplete\"}\n\n" + frame, "", "response_invalid", 57},
		{"malformed", "data: bad\n\n" + frame, "", "response_invalid", 3},
		{"empty text", completed(" \t"), "", "response_invalid", 7},
		{"incomplete status", strings.Replace(frame, `"status":"completed"`, `"status":"incomplete"`, 1), "", "response_invalid", 2},
		{"single overlong line", "data: " + strings.Repeat("z", MaxProbePayloadBytes), "", "response_too_large", 1099},
		{"overlong multi-line event", strings.Repeat("data: "+strings.Repeat("a", 1024)+"\n", 2049), "", "response_too_large", 1024},
		{"above retention limit", completed(long), long, "", 111},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(actual string, err error) {
				require.Equal(t, tc.want, actual)
				if tc.code == "" {
					require.NoError(t, err)
					return
				}
				var failure *SampleError
				require.ErrorAs(t, err, &failure)
				require.Equal(t, tc.code, failure.Code)
			}
			check(ProbeAnswer(strings.NewReader(tc.body), "text/event-stream; charset=utf-8", "responses"))
			var s ProbeSSE
			b := []byte(tc.body)
			for len(b) > 0 {
				n := min(tc.step, len(b))
				if err := s.Feed(b[:n]); err != nil {
					require.Equal(t, "response_too_large", tc.code)
					break
				}
				b = b[n:]
			}
			check(s.Answer())
		})
	}
}

func TestProbeCompletedRefusalTextIsAnAnswer(t *testing.T) {
	for protocol, raw := range map[string]string{
		"responses":        `{"status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"No thanks"}]}]}`,
		"chat_completions": `{"choices":[{"finish_reason":"stop","message":{"refusal":"No thanks"}}]}`,
		"messages":         `{"stop_reason":"refusal","content":[{"type":"text","text":"No thanks"}]}`,
	} {
		answer, err := ProbeAnswer(strings.NewReader(raw), "application/json", protocol)
		require.NoError(t, err, protocol)
		require.Equal(t, "No thanks", answer)
		_, err = ProbeAnswer(strings.NewReader(strings.Replace(raw, "No thanks", "", 1)), "application/json", protocol)
		require.Error(t, err, protocol)
	}
}
