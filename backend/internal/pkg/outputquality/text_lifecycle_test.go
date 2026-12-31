package outputquality

import (
	"fmt"
	"strings"
	"testing"
)

// A text attempt must not disappear into tool-only coverage.
func TestTextLifecycleDoesNotHideBehindTools(t *testing.T) {
	type event struct{ kind, data string }
	tool := event{"response.output_item.done", `{"output_index":1,"item":{"id":"call","type":"function_call","arguments":"{}"}}`}
	added := event{"response.output_item.added", `{"output_index":0,"item":{"id":"message","type":"message","role":"assistant","status":"in_progress","content":[]}}`}
	delta := event{"response.output_text.delta", `{"item_id":"message","output_index":0,"delta":" "}`}
	normal := event{"response.output_item.done", string(frame("message", "answer"))}
	for _, tt := range []struct {
		name    string
		events  []event
		blank   int
		gap     string
		nontext bool
	}{
		{"completed_empty_with_tool", []event{{"response.output_item.done", string(frame("message", ""))}, tool}, 1, "", false},
		{"added_message_without_terminal", []event{added, tool}, 0, "missing_text_terminal", false},
		{"whitespace_delta_without_message_terminal", []event{delta, tool}, 0, "missing_text_terminal", false},
		{"text_part_done_without_message_terminal", []event{{"response.output_text.done", `{"item_id":"message","text":""}`}, tool}, 0, "missing_text_terminal", false},
		{"orphan_not_hidden_by_other_answer", []event{added, {"response.output_item.done", string(frame("other", "answer"))}, tool}, 0, "missing_text_terminal", false},
		{"normal_text_after_placeholder", []event{added, delta, normal, tool}, 0, "", false},
		{"empty_terminal_after_placeholder", []event{added, delta, {"response.output_item.done", string(frame("message", ""))}, tool}, 1, "", false},
		{"terminal_identified_by_index", []event{added, {"response.output_item.done", `{"output_index":0,"item":{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer"}]}}`}, tool}, 0, "", false},
		{"real_tool_only", []event{tool}, 0, "", true},
		{"tool_argument_whitespace", []event{{"response.function_call_arguments.delta", `{"delta":" "}`}, tool}, 0, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := collector(t)
			a := c.Begin("openai", metadata())
			for _, e := range tt.events {
				a.ObserveString(e.data, e.kind)
			}
			a.ObserveString(`{"response":{"status":"completed","output":[]}}`, "response.completed")
			a.Finish()
			r := records(t, c)
			if len(r) != 1 {
				t.Fatalf("records: %+v", r)
			}
			got := r[0]
			if got.BlankMessages != tt.blank || got.GapReason != tt.gap || got.NonText != tt.nontext || got.Observed != (tt.gap == "") || got.Partial != (tt.gap != "") {
				t.Fatalf("blank=%d gap=%q nontext=%v: %+v", tt.blank, tt.gap, tt.nontext, got)
			}
		})
	}
}

func TestCompletedEmptyJSONAndChatMessages(t *testing.T) {
	for _, payload := range []string{
		`{"status":"completed","output":[{"id":"m","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":""}]},{"type":"function_call"}]}`,
		`{"choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`,
	} {
		c := collector(t)
		a := c.Begin("openai", metadata())
		a.ObserveJSON([]byte(payload))
		a.Finish()
		r := records(t, c)
		if len(r) != 1 || !r[0].Observed || r[0].Partial || r[0].NonText || r[0].BlankMessages != 1 {
			t.Fatalf("%+v", r)
		}
	}
}

func TestEmptyChatToolPlaceholderRemainsNonText(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		c := collector(t)
		a := c.Begin("openai", metadata())
		if streaming {
			a.ObserveChat(`{"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`)
			a.ObserveChat(`{"choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
		} else {
			a.ObserveJSON([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
		}
		a.Finish()
		r := records(t, c)
		if len(r) != 1 || !r[0].Observed || r[0].Partial || !r[0].NonText || r[0].BlankMessages != 0 {
			t.Fatalf("%+v", r)
		}
	}
}

func TestPendingTextIdentitiesRemainBounded(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	for i := 0; i <= MaxItems; i++ {
		a.ObserveString(fmt.Sprintf(`{"output_index":%d,"item":{"id":"m%d","type":"message","role":"assistant","content":[]}}`, i, i), "response.output_item.added")
	}
	a.ObserveString(`{"response":{"status":"completed","output":[{"type":"function_call"}]}}`, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || r[0].Observed || r[0].NonText || !r[0].Partial || r[0].GapReason != "item_limit" {
		t.Fatalf("%+v", r)
	}
}

func TestCancelledTextWithoutAnyTerminalStaysReviewable(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	a.Observe([]byte(`{"delta":" "}`), "response.output_text.delta")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || r[0].Observed || r[0].NonText || r[0].BlankMessages != 0 || r[0].GapReason != "missing_text_terminal" {
		t.Fatalf("%+v", r)
	}
}

func TestPendingTextIndexIdentityIsBounded(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	a.ObserveString(fmt.Sprintf(`{"output_index":0.%s,"item":{"id":"m","type":"message","role":"assistant","content":[]}}`, strings.Repeat("0", 500)), "response.output_item.added")
	a.ObserveString(`{"response":{"status":"completed","output":[{"type":"function_call"}]}}`, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || r[0].Observed || r[0].NonText || r[0].GapReason != "message_identity" {
		t.Fatalf("%+v", r)
	}
}
