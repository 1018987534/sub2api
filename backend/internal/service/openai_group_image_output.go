package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func groupDisablesImageGeneration(c *gin.Context) bool {
	return c != nil && !GroupAllowsImageGeneration(apiKeyGroup(getAPIKeyFromContext(c)))
}

// Only anonymous counters reach the internal cost calculation. The client
// response and the user debit come exclusively from the filtered stream.
type withheldImageUsage struct {
	count int
	sizes []string
	usage OpenAIUsage
}
type groupImageTrackerKey struct{}
type groupImageTracker struct {
	mu      sync.Mutex // the SSE scanner may finish asynchronously
	counter *openAIImageOutputCounter
	raw     OpenAIUsage
	visible bool
}

func imageTrackerFromContext(ctx context.Context) *groupImageTracker {
	t, _ := ctx.Value(groupImageTrackerKey{}).(*groupImageTracker)
	return t
}
func (t *groupImageTracker) filter(data []byte, event string) ([]byte, bool, bool) {
	out, changed, drop := filterOpenAIImageGenerationOutput(data, event)
	if t == nil {
		return out, changed, drop
	}
	if event == "" {
		event = gjson.GetBytes(data, "type").String()
	}
	terminal := event == "response.completed" || event == "response.done"
	visible := !drop && (event == "response.output_text.delta" || event == "response.refusal.delta" || (event == "response.output_item.done" && gjson.GetBytes(out, "item.type").String() != "reasoning"))
	if !changed && !terminal && !visible {
		return out, changed, drop
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.visible = t.visible || visible
	if changed {
		if t.counter == nil {
			t.counter = newOpenAIImageOutputCounter()
		}
		if event == "response.output_item.done" {
			t.counter.addImageOutputItem(gjson.GetBytes(data, "item"))
		} else if generatedImageEvent(event) {
			t.counter.AddSSEData(data)
		} else {
			t.counter.AddJSONResponse(data)
			if inner := gjson.GetBytes(data, "data"); inner.IsObject() {
				t.counter.AddJSONResponse([]byte(inner.Raw))
			}
		}
		if u, ok := extractOpenAIUsageFromJSONBytes(data); ok && u.ImageOutputTokens > 0 {
			t.raw = u
		}
	}
	// Some streams only carry the image in output_item.done. Keep an empty
	// completion from being retried when we already withheld the entire turn.
	if terminal && !drop && !t.visible && t.counter.Count() > 0 {
		output, _ := openAIResponsesCompletedOutput(out)
		if !openAIResponsesOutputHasVisibleProduct(output) {
			path := "output.-1"
			if gjson.GetBytes(out, "response").IsObject() {
				path = "response." + path
			}
			if next, err := sjson.SetBytes(out, path, groupImageRefusal()); err == nil {
				return next, true, false
			}
		}
	}
	return out, changed, drop
}

// Drain once per completed turn, even on a reused WebSocket.
func (t *groupImageTracker) take() *withheldImageUsage {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.visible = false
	count := t.counter.Count()
	if count == 0 && t.raw.ImageOutputTokens == 0 {
		t.counter = nil
		return nil
	}
	withheld := &withheldImageUsage{count: count, sizes: t.counter.Sizes(), usage: t.raw}
	t.counter = nil
	t.raw = OpenAIUsage{}
	return withheld
}

func groupImageRefusal() map[string]any {
	return map[string]any{"type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "refusal", "refusal": ImageGenerationPermissionMessage()}}}
}

// A message may carry both text and an output_image, including in item.done.
func stripGeneratedImageParts(item map[string]any) (changed, empty bool) {
	content, ok := item["content"].([]any)
	if !ok {
		return false, false
	}
	keep := content[:0]
	for _, part := range content {
		if generatedImageItem(part) {
			continue
		}
		keep = append(keep, part)
	}
	if len(keep) == len(content) {
		return false, false
	}
	item["content"] = keep
	return true, len(keep) == 0
}

func generatedImageEvent(t string) bool {
	return strings.HasPrefix(t, "response.image_generation_call.") || strings.HasPrefix(t, "image_generation.") || strings.HasPrefix(t, "image_edit.")
}

// Only examine structured outputs. Image inputs, user text and tool arguments
// must survive even when they mention image generation.
func filterOpenAIImageGenerationOutput(data []byte, eventType string) (filtered []byte, changed, suppress bool) {
	if generatedImageEvent(eventType) {
		return nil, true, true
	}
	if !bytes.Contains(data, []byte("image")) && !bytes.Contains(data, []byte("output_format")) && !bytes.Contains(data, []byte("b64_json")) && !bytes.Contains(data, []byte("\"url\"")) && !bytes.Contains(data, jsonUnicodeEscapeBytes) {
		return data, false, false
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&root) != nil || root == nil {
		return data, false, false
	}
	kind, _ := root["type"].(string)
	if generatedImageEvent(kind) || generatedImageItem(root["item"]) || generatedImageItem(root["part"]) || generatedImageItem(root) {
		return nil, true, true
	}
	for _, wrapper := range []map[string]any{root, jsonObject(root["data"])} {
		for _, obj := range []map[string]any{wrapper, jsonObject(wrapper["response"])} {
			if obj == nil {
				continue
			}
			if generatedImageItem(obj["item"]) || generatedImageItem(obj["part"]) || generatedImageItem(obj["output"]) {
				return nil, true, true
			}
			if removed, empty := stripGeneratedImageParts(jsonObject(obj["item"])); removed {
				if empty {
					return nil, true, true
				}
				changed = true
			}
			for _, key := range []string{"output", "data"} {
				arr, ok := obj[key].([]any)
				if !ok {
					continue
				}
				keep := arr[:0]
				for _, raw := range arr {
					item := jsonObject(raw)
					if generatedImageItem(raw) || (key == "data" && item["type"] == nil && (item["b64_json"] != nil || item["url"] != nil)) {
						changed = true
						continue
					}
					if removed, empty := stripGeneratedImageParts(item); removed {
						changed = true
						if empty {
							continue
						}
					}
					keep = append(keep, raw)
				}
				if key == "output" && len(arr) > 0 && len(keep) == 0 {
					// A completed image-only turn must not trigger empty-output failover.
					keep = append(keep, groupImageRefusal())
				}
				obj[key] = keep
			}
			if removeGeneratedImageUsage(obj) {
				changed = true
			}
		}
	}
	if !changed {
		return data, false, false
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, true, true
	}
	return out, true, false
}

func jsonObject(value any) map[string]any { obj, _ := value.(map[string]any); return obj }
func generatedImageItem(value any) bool {
	item := jsonObject(value)
	kind, _ := item["type"].(string)
	switch strings.TrimSpace(kind) {
	case "image_generation_call", "image_generation.completed", "image_edit.completed", "output_image":
		return true
	case "":
		return item["b64_json"] != nil || (item["result"] != nil && (item["output_format"] != nil || item["size"] != nil))
	}
	return false
}

// Hosted tool counters can exceed the entire text response. Only an explicit
// breakdown of the standard output count proves that it includes image tokens.
// A terminal may only contain usage after earlier output_item.done frames.
func removeGeneratedImageUsage(obj map[string]any) bool {
	usage := jsonObject(obj["usage"])
	tokens := func(v any) int { n, _ := v.(json.Number); count, _ := n.Int64(); return max(int(count), 0) }
	imageTokens := 0
	changed := false
	for _, key := range []string{"output_tokens_details", "completion_tokens_details"} {
		detail := jsonObject(usage[key])
		if v := tokens(detail["image_tokens"]); v > 0 {
			if imageTokens == 0 {
				imageTokens = v
			}
			delete(detail, "image_tokens")
			changed = true
		}
	}
	for _, owner := range []map[string]any{obj, usage} {
		tools := jsonObject(owner["tool_usage"])
		if _, exists := tools["image_gen"]; !exists {
			continue
		}
		delete(tools, "image_gen")
		changed = true
	}
	if imageTokens > 0 {
		removed := 0
		for _, key := range []string{"output_tokens", "completion_tokens"} {
			if n := tokens(usage[key]); n > 0 {
				removed = max(removed, min(n, imageTokens))
				usage[key] = max(n-imageTokens, 0)
			}
		}
		if n := tokens(usage["total_tokens"]); n > 0 {
			usage["total_tokens"] = max(n-removed, 0)
		}
	}
	return changed
}

// Filter upstream of both accounting and delivery. Delay item headers until
// their data is classified so dropped items leave no dangling SSE event.
type responsesLineScanner interface {
	Scan() bool
	Text() string
	Err() error
}
type imageOutputScanner struct {
	responsesLineScanner
	tracker             *groupImageTracker
	event, header, line string
	pending             []string
	changed             bool
}

func groupImageOutputScanner(c *gin.Context, tracker *groupImageTracker, source responsesLineScanner) responsesLineScanner {
	if groupDisablesImageGeneration(c) {
		return &imageOutputScanner{responsesLineScanner: source, tracker: tracker}
	}
	return source
}
func (s *imageOutputScanner) Text() string { return s.line }
func (s *imageOutputScanner) Scan() bool {
	for {
		if len(s.pending) > 0 {
			s.line = s.pending[0]
			s.pending = s.pending[1:]
			return true
		}
		if !s.responsesLineScanner.Scan() {
			return false
		}
		line := s.responsesLineScanner.Text()
		if event, ok := extractOpenAISSEEventLine(line); ok {
			s.event = strings.TrimSpace(event)
			if generatedImageEvent(s.event) || strings.HasPrefix(s.event, "response.output_item.") || strings.HasPrefix(s.event, "response.content_part.") {
				s.header = line
				continue
			}
		}
		if line == "" {
			s.event, s.header = "", ""
		}
		data, ok := extractOpenAISSEDataLine(line)
		if !ok {
			s.line = line
			return true
		}
		event, header := s.event, s.header
		s.header = ""
		// The transport scanner already bounds aggregate event size and line count.
		// Reassemble multi-line JSON before examining its structured fields.
		if strings.HasPrefix(strings.TrimSpace(data), "{") && !json.Valid([]byte(data)) {
			var merged bytes.Buffer
			merged.WriteString(data)
			for s.responsesLineScanner.Scan() {
				part := s.responsesLineScanner.Text()
				if part == "" {
					s.pending = append(s.pending, "")
					s.event = ""
					break
				}
				if v, ok := extractOpenAISSEDataLine(part); ok {
					merged.WriteByte('\n')
					merged.WriteString(v)
				}
			}
			var compact bytes.Buffer
			if json.Compact(&compact, merged.Bytes()) != nil {
				s.changed = true
				continue
			}
			data = compact.String()
			line = "data: " + data
		}
		out, changed, drop := s.tracker.filter([]byte(data), event)
		s.changed = s.changed || changed
		if drop {
			continue
		}
		if changed {
			line = "data: " + string(out)
		}
		if header != "" {
			s.line = header
			s.pending = append([]string{line}, s.pending...)
			return true
		}
		s.line = line
		return true
	}
}

func filterOpenAIResponsesBody(c *gin.Context, tracker *groupImageTracker, body []byte, isSSE bool) []byte {
	if !groupDisablesImageGeneration(c) {
		return body
	}
	if !isSSE {
		out, _, _ := tracker.filter(body, "")
		return out
	}
	// This body has already passed ReadUpstreamResponseBody's size limit.
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(nil, len(body)+1)
	frames := imageOutputScanner{tracker: tracker, responsesLineScanner: newOpenAISSEJSONDocumentScanner(scanner)}
	var out bytes.Buffer
	for frames.Scan() {
		out.WriteString(frames.Text())
		out.WriteByte('\n')
	}
	if !frames.changed {
		return body
	}
	return out.Bytes()
}
