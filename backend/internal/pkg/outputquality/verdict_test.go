package outputquality

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestLongResponsesAndToolOnlyCallsAreCovered(t *testing.T) {
	for _, kind := range []string{"large_answer", "large_reasoning", "many_tools", "terminal_only", "refusal", "json"} {
		t.Run(kind, func(t *testing.T) {
			c := collector(t)
			a := c.Begin("openai", metadata())
			switch kind {
			case "large_answer":
				a.Observe(frame("answer", strings.Repeat("长输出\n", 40000)), "response.output_item.done")
			case "large_reasoning":
				a.Observe([]byte(fmt.Sprintf("{\"item\":{\"type\":\"reasoning\",\"encrypted_content\":%q}}", strings.Repeat("opaque", 50000))), "response.output_item.done")
			case "many_tools":
				for i := 0; i < 80; i++ {
					a.Observe([]byte(fmt.Sprintf("{\"item\":{\"id\":\"call%d\",\"type\":\"function_call\",\"arguments\":\" \"}}", i)), "response.output_item.done")
				}
			case "terminal_only":
				a.Observe([]byte("{\"response\":{\"status\":\"completed\",\"output\":[{\"id\":\"last\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"answer\"}]}]}}"), "response.completed")
			case "refusal":
				a.Observe([]byte("{\"item\":{\"id\":\"refusal\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"refusal\",\"refusal\":\"no\"}]}}"), "response.output_item.done")
			case "json":
				a.ObserveJSON([]byte("{\"status\":\"completed\",\"output\":[{\"type\":\"compaction\",\"encrypted_content\":\"opaque\"}]}"))
			}
			a.Observe(nil, "response.completed")
			a.Finish()
			r := records(t, c)
			if len(r) != 1 || !r[0].Observed || r[0].Partial || r[0].BlankMessages != 0 || r[0].DetectorVersion != 2 {
				t.Fatalf("%+v", r)
			}
			wantNonText := kind == "large_reasoning" || kind == "many_tools" || kind == "json"
			if r[0].NonText != wantNonText {
				t.Fatalf("non-text category: %+v", r[0])
			}
		})
	}
}

func TestBlankBeforeLongOutputAndTerminalDedup(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	blank := frame("blank", " \n")
	a.Observe(blank, "response.output_item.done")
	a.Observe(frame("long", strings.Repeat("answer", 50000)), "response.output_item.done")
	var event map[string]json.RawMessage
	if err := json.Unmarshal(blank, &event); err != nil {
		t.Fatal(err)
	}
	final := append([]byte("{\"response\":{\"status\":\"completed\",\"output\":["), event["item"]...)
	final = append(final, []byte("]}}")...)
	a.Observe(final, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || !r[0].Observed || r[0].BlankMessages != 1 || r[0].Partial {
		t.Fatalf("%+v", r)
	}
}

func TestChatStreamingChoicesAndWhitespace(t *testing.T) {
	for _, kind := range []string{"blank", "normal", "tool", "interrupted", "json"} {
		t.Run(kind, func(t *testing.T) {
			c := collector(t)
			a := c.Begin("openai", metadata())
			if kind == "json" {
				a.ObserveJSON([]byte("{\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\" \\n\"},\"finish_reason\":\"stop\"}]}"))
			} else {
				a.ObserveChat("{\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\" \"},\"finish_reason\":null}]}")
				if kind == "normal" {
					a.ObserveChat("{\"choices\":[{\"index\":0,\"delta\":{\"content\":\"answer\"},\"finish_reason\":null}]}")
				}
				if kind == "tool" {
					a.ObserveChat("{\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}")
				}
				if kind != "interrupted" {
					a.ObserveChat("{\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}")
				}
			}
			a.Finish()
			r := records(t, c)
			if len(r) != 1 {
				t.Fatalf("%+v", r)
			}
			wantBlank := kind == "blank" || kind == "json"
			// Tool-call placeholders are not independent assistant text messages.
			if r[0].Observed != (kind != "interrupted") || (r[0].BlankMessages > 0) != wantBlank {
				t.Fatalf("%s: %+v", kind, r[0])
			}
		})
	}
}

func TestUnknownAndIncompleteNeverBecomeNormal(t *testing.T) {
	for _, event := range []string{"{\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"unrecognized\"}]}}", "{\"response\":{\"status\":\"incomplete\",\"output\":[{\"type\":\"reasoning\"}]}}", "{\"response\":{\"status\":\"completed\",\"output\":[]}}"} {
		c := collector(t)
		a := c.Begin("openai", metadata())
		a.ObserveString(event, "response.completed")
		a.Finish()
		r := records(t, c)
		if len(r) != 1 || r[0].Observed || !r[0].Partial || r[0].GapReason == "" {
			t.Fatalf("%+v", r)
		}
	}
}

func TestWebSocketTurnsUseDistinctUsageIDs(t *testing.T) {
	c := collector(t)
	for _, id := range []string{"response-one", "response-two"} {
		a := c.Begin("openai", metadata())
		a.UseResponseID(id)
		a.Observe(frame("message", "answer"), "response.output_item.done")
		a.Observe(nil, "response.completed")
		a.Finish()
	}
	r := records(t, c)
	if len(r) != 2 || r[0].ClientRequestID != "" || r[1].LocalRequestID != "" || r[0].UpstreamRequestID == r[1].UpstreamRequestID {
		t.Fatalf("%+v", r)
	}
}

func TestConcurrentCancellationRemainsBounded(t *testing.T) {
	c := collector(t)
	for i := 0; i < 100; i++ {
		a := c.Begin("openai", metadata())
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			a.Observe(frame("m", "answer"), "response.output_item.done")
			a.Observe(nil, "response.completed")
		}()
		go func() { defer wg.Done(); a.Finish() }()
		wg.Wait()
	}
	for _, r := range records(t, c) {
		if !r.Observed && (!r.Partial || r.GapReason == "") {
			t.Fatalf("lost gap: %+v", r)
		}
	}
}

func TestOrdinaryChatDeltaAllocations(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	payload := "{\"choices\":[{\"index\":0,\"delta\":{\"content\":\"answer\"},\"finish_reason\":null}]}"
	a.ObserveChat(payload)
	allocs := testing.AllocsPerRun(1000, func() { a.ObserveChat(payload) })
	if allocs != 0 {
		t.Fatalf("ordinary Chat delta allocated %v", allocs)
	}
	a.Finish()
}

func TestProvisionalErrorAndFinalJSONPositive(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	a.ObserveString("{\"error\":{\"message\":\"temporary\"}}", "error")
	a.Observe(frame("message", "answer"), "response.output_item.done")
	a.Observe(nil, "response.completed")
	a.Finish()
	b := c.Begin("openai", metadata())
	b.ObserveJSON([]byte("{\"status\":\"incomplete\",\"output\":[{\"id\":\"blank\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\" \"}]}]}"))
	b.Finish()
	r := records(t, c)
	if len(r) != 2 || !r[0].Observed || r[0].Partial || !r[1].Observed || !r[1].Partial || r[1].BlankMessages != 1 {
		t.Fatalf("%+v", r)
	}
}
