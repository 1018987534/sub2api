package antigravity

import (
	"strings"
	"testing"
)

func TestStreamingProcessorInBandErrorIsTerminal(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		processor := NewStreamingProcessor("model")
		processor.ProcessLine(`data: {"candidates":[{"content":{"parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}`)
		payload := `{"error":{"code":429,"message":"private provider account","status":"RESOURCE_EXHAUSTED"}}`
		if wrapped {
			payload = `{"response":` + payload + `}`
		}
		events := string(processor.ProcessLine("data: " + payload))
		if !processor.Failed() || !strings.Contains(events, "event: error") || strings.Contains(events, "private provider account") {
			t.Fatalf("error lost or private details leaked (wrapped=%t): %s", wrapped, events)
		}
		if trailing := processor.ProcessLine(`data: {"candidates":[{"finishReason":"STOP"}]}`); len(trailing) != 0 {
			t.Fatalf("events emitted after failure: %s", trailing)
		}
		final, usage := processor.Finish()
		if len(final) != 0 || usage.InputTokens != 8 || usage.OutputTokens != 3 {
			t.Fatalf("failure finalized as success or lost usage: %s %+v", final, usage)
		}
	}
}
