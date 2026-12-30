package outputquality

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func frame(id, text string) []byte {
	b, _ := json.Marshal(map[string]any{"type": "response.output_item.done", "item": map[string]any{"id": id, "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": text}}}})
	return b
}
func collector(t testing.TB) *Collector {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "control.json"), []byte(`{"enabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	c := Start(root, "test-instance")
	if c == nil {
		t.Fatal("collector not enabled")
	}
	t.Cleanup(c.Close)
	return c
}
func metadata() Meta {
	return Meta{AccountID: 12, APIKeyID: 3, GroupID: 5, ClientRequestID: "request-unique", Model: "gpt-test"}
}
func records(t *testing.T, c *Collector) []Record {
	t.Helper()
	c.Close()
	paths, _ := filepath.Glob(filepath.Join(c.root, "instances", "*.jsonl"))
	var out []Record
	for _, p := range paths {
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		for _, line := range bytes.Split(b, []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			var r Record
			if e := json.Unmarshal(line, &r); e != nil {
				t.Fatal(e)
			}
			out = append(out, r)
		}
	}
	return out
}
func TestClassifyCompletedMessage(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		blank      bool
	}{{"space", " ", true}, {"unicode", "\u3000\u00a0\t\n", true}, {"normal", " hello world ", false}, {"indent", "\n  code()\n", false}, {"zero_width_is_not_space", "\u200b", false}} {
		t.Run(tt.name, func(t *testing.T) {
			_, text, blank, known := classify(frame("msg", tt.text))
			if !known || !text || blank != tt.blank {
				t.Fatalf("text=%v blank=%v known=%v", text, blank, known)
			}
		})
	}
}
func TestClassifyUnknownIsNotNormal(t *testing.T) {
	for _, b := range [][]byte{[]byte("{broken"), []byte(`{"item":{"type":"message","role":"assistant","content":[]}}`), frame("m", ""), []byte(`{"item":{"type":"message","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"no"}]}}`), []byte(`{"item":{"type":"message","role":"user","status":"completed","content":[{"type":"output_text","text":" "}]}}`)} {
		_, _, blank, known := classify(b)
		if blank || known {
			t.Fatalf("unknown schema claimed known: %s", b)
		}
	}
}
func TestToolsAreNotBlankMessages(t *testing.T) {
	_, text, blank, known := classify([]byte(`{"item":{"type":"function_call","arguments":" "}}`))
	if text || blank || !known {
		t.Fatal("tool misclassified")
	}
}
func TestCollectorBlankDedupAndPrivateOutput(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	payload := frame("m1", " ")
	a.Observe(payload, "response.output_item.done")
	a.Observe(payload, "response.output_item.done")
	a.Observe(frame("m2", "\n"), "response.output_item.done")
	a.Observe(frame("m3", "private answer never persisted"), "response.output_item.done")
	a.Observe(nil, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || !r[0].Observed || r[0].BlankMessages != 2 || r[0].Partial {
		t.Fatalf("%+v", r)
	}
	b, _ := json.Marshal(r)
	if bytes.Contains(b, []byte("private answer")) || bytes.Contains(b, []byte("output_text")) {
		t.Fatal("raw content persisted")
	}
}
func TestSameMessageLeadingSpaceIsNotBlank(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	a.Observe([]byte(`{"delta":" "}`), "response.output_text.delta")
	a.Observe(frame("m", " hello"), "response.output_item.done")
	a.Observe(nil, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || !r[0].Observed || r[0].BlankMessages != 0 {
		t.Fatalf("%+v", r)
	}
}
func TestRawBufferIsCopied(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	p := frame("m", " ")
	a.Observe(p, "response.output_item.done")
	clear(p)
	a.Observe(nil, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || r[0].BlankMessages != 1 {
		t.Fatalf("reused scanner buffer: %+v", r)
	}
}
func TestOnlyGPTGroupPlatformIsAccepted(t *testing.T) {
	c := collector(t)
	for _, p := range []string{"anthropic", "gemini", "composite", "gpt", "", "OpenAI"} {
		a := c.Begin(p, metadata())
		if a.c != nil {
			t.Fatalf("out-of-scope platform %q", p)
		}
	}
	a := c.Begin("openai", metadata())
	if a.c == nil {
		t.Fatal("GPT group excluded")
	}
	a.Finish()
}
func TestFrameBudgetAndMissingTerminalAreUnknown(t *testing.T) {
	for _, kind := range []string{"oversize", "too_many", "interrupted"} {
		t.Run(kind, func(t *testing.T) {
			c := collector(t)
			a := c.Begin("openai", metadata())
			if kind == "oversize" {
				a.Observe(make([]byte, MaxFrameBytes+1), "response.output_item.done")
			} else if kind == "too_many" {
				for i := 0; i < MaxFrames+1; i++ {
					a.Observe(frame("m", "answer"), "response.output_item.done")
				}
			} else {
				a.Observe(frame("m", "answer"), "response.output_item.done")
			}
			if kind != "interrupted" {
				a.Observe(nil, "response.completed")
			}
			a.Finish()
			r := records(t, c)
			if len(r) != 1 || r[0].Observed || !r[0].Partial {
				t.Fatalf("%+v", r)
			}
		})
	}
}
func TestPositiveEvidenceSurvivesIncompleteCall(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	a.Observe(frame("m", " "), "response.output_item.done")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || !r[0].Observed || r[0].BlankMessages != 1 || !r[0].Partial {
		t.Fatalf("%+v", r)
	}
}
func TestDefaultOffAndUnsafePaths(t *testing.T) {
	if Start(t.TempDir(), "test") != nil {
		t.Fatal("default must be off")
	}
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "control.json"), []byte(`{"enabled":true}`), 0600)
	if Start(root, "../../unsafe") != nil {
		t.Fatal("unsafe instance accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if os.Symlink(root, link) == nil && Start(link, "test") != nil {
		t.Fatal("symlink accepted")
	}
}
func TestQueueSaturationNeverWaits(t *testing.T) {
	c := &Collector{jobs: make(chan *job, 1), free: make(chan *job, 1)}
	c.enabled.Store(true)
	a := c.Begin("openai", metadata())
	start := time.Now()
	for i := 0; i < 10000; i++ {
		a.Observe(frameForBench, "response.output_item.done")
	}
	a.Finish()
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("saturated observer blocked traffic")
	}
	if c.dropped.Load() == 0 {
		t.Fatal("missing gap counter")
	}
}

var frameForBench = frame("m", " ")

func TestHotPathAllocations(t *testing.T) {
	c := collector(t)
	m := metadata()
	allocs := testing.AllocsPerRun(1000, func() { a := c.Begin("openai", m); a.Observe(nil, "response.output_text.delta") })
	if allocs != 0 {
		t.Fatalf("ordinary hot path allocated %v", allocs)
	}
	c.Close()
}
func BenchmarkOutputQualityDisabled(b *testing.B) {
	var c *Collector
	m := metadata()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		a := c.Begin("openai", m)
		a.Observe(nil, "response.output_text.delta")
		a.Finish()
	}
}
func BenchmarkOutputQualityDelta(b *testing.B) {
	c := &Collector{}
	c.enabled.Store(true)
	a := c.Begin("openai", metadata())
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.Observe(nil, "response.output_text.delta")
	}
}
func BenchmarkOutputQualityTerminal(b *testing.B) {
	c := &Collector{jobs: make(chan *job, QueueSize), free: make(chan *job, QueueSize), slots: make([]job, QueueSize)}
	c.enabled.Store(true)
	for i := range c.slots {
		c.free <- &c.slots[i]
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case j := <-c.jobs:
				c.release(j)
			case <-done:
				return
			}
		}
	}()
	defer close(done)
	m := metadata()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a := c.Begin("openai", m)
		a.Observe(frameForBench, "response.output_item.done")
		a.Observe(nil, "response.completed")
		a.Finish()
	}
}
func TestMetadataBudget(t *testing.T) {
	c := collector(t)
	m := metadata()
	m.ClientRequestID = strings.Repeat("x", 193)
	a := c.Begin("openai", m)
	if a.c != nil {
		t.Fatal("oversize metadata retained")
	}
}

func TestWriteFailureDoesNotBlockObservation(t *testing.T) {
	c := collector(t)
	// Make the exact destination unopenable as a file. The request path must not
	// discover or wait for this; only the dedicated consumer handles the error.
	path := filepath.Join(c.root, "instances", c.instance+"-"+c.runID+".jsonl")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	a := c.Begin("openai", metadata())
	a.Observe(frameForBench, "response.output_item.done")
	a.Observe(nil, "response.completed")
	a.Finish()
	if time.Since(start) > 50*time.Millisecond {
		t.Fatal("writer failure reached request path")
	}
	c.Close()
	if c.writeErrors.Load() == 0 {
		t.Fatal("missing write failure metric")
	}
}
func TestConflictingDuplicateIsNotPositive(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	a.Observe(frame("m", " "), "response.output_item.done")
	a.Observe(frame("m", "actual text"), "response.output_item.done")
	a.Observe(nil, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || r[0].Observed || r[0].BlankMessages != 0 {
		t.Fatalf("contradictory duplicate accepted: %+v", r)
	}
}
func TestFailedTerminalIsNotNormal(t *testing.T) {
	c := collector(t)
	a := c.Begin("openai", metadata())
	a.Observe(frame("m", "answer"), "response.output_item.done")
	a.Observe(nil, "response.failed")
	a.Observe(nil, "response.completed")
	a.Finish()
	r := records(t, c)
	if len(r) != 1 || r[0].Observed {
		t.Fatalf("failed attempt called normal: %+v", r)
	}
}
