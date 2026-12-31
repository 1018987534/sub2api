package outputquality

import (
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/tidwall/gjson"
)

// Limits bound retained identities, not answer bytes or encrypted tool output.
const MaxItems = 1024
const MaxBlankItems = 64

type verdictState struct {
	events                        int
	items                         map[string]bool
	pendingText                   map[string]bool
	pendingTextIndex              map[string]string
	known, complete, pendingError bool
	reason, protocol, responseID  string
	chat                          map[int64]*chatChoice
}
type chatChoice struct{ text, nonblank, nontext, done bool }
type verdictSummary struct {
	items                      map[string]bool
	observed, partial, nontext bool
	reason, protocol           string
}

// Cancellation contention becomes a gap; it never waits on a business reader.
func (a *Attempt) locked() *verdictState {
	if a.c == nil || atomic.LoadUint32(&a.closed) != 0 {
		return nil
	}
	if len(a.c.free) == 0 {
		atomic.StoreUint32(&a.busy, 1)
		return nil
	}
	if !atomic.CompareAndSwapUint32(&a.access, 0, 1) {
		atomic.StoreUint32(&a.busy, 1)
		return nil
	}
	if atomic.LoadUint32(&a.closed) != 0 {
		a.unlock()
		return nil
	}
	if a.state == nil {
		a.state = &verdictState{}
	}
	return a.state
}
func (a *Attempt) unlock() { atomic.StoreUint32(&a.access, 0) }
func (v *verdictState) gap(reason string) {
	if v.reason == "" {
		v.reason = reason
	}
}

func (v *verdictState) item(item gjson.Result, fallback string) {
	switch item.Get("type").String() {
	case "function_call", "custom_tool_call", "reasoning", "web_search_call", "image_generation_call", "file_search_call", "computer_call", "local_shell_call", "shell_call", "apply_patch_call", "mcp_call", "mcp_list_tools", "mcp_approval_request", "compaction":
		v.known = true
		return
	case "message":
	default:
		v.gap("unknown_item")
		return
	}
	if status := item.Get("status").String(); item.Get("role").String() != "assistant" || (status != "" && status != "completed") {
		v.gap("incomplete_message")
		return
	}
	key := item.Get("id").String()
	if key == "" {
		key = fallback
	}
	if key == "" || len(key) > 192 {
		v.gap("message_identity")
		return
	}
	content := item.Get("content")
	if !content.IsArray() {
		v.gap("unknown_content")
		return
	}
	count, nonblank, valid := 0, false, true
	content.ForEach(func(_, part gjson.Result) bool {
		count++
		switch part.Get("type").String() {
		case "output_text":
			text := part.Get("text")
			if text.Type != gjson.String {
				valid = false
				return false
			}
			if strings.TrimSpace(text.Str) != "" {
				nonblank = true
			}
		case "refusal":
			if part.Get("refusal").Type != gjson.String {
				valid = false
				return false
			}
			nonblank = true
		default:
			valid = false
			return false
		}
		return true
	})
	if !valid {
		v.gap("unknown_content")
		return
	}
	if count == 0 {
		v.gap("empty_text")
		return
	}
	v.addText(key, !nonblank)
	if alias := v.pendingTextIndex[fallback]; alias != "" {
		if alias != key && key != fallback && alias != fallback {
			v.gap("conflicting_message")
		}
		delete(v.pendingText, alias)
		delete(v.pendingTextIndex, fallback)
	}
	delete(v.pendingText, key)
	delete(v.pendingText, fallback)
}

// Retain only bounded message identities, never text or tool arguments.
// A completed text part is not an authoritative assistant-message terminal.
func (v *verdictState) textStarted(root gjson.Result, eventType string) {
	key := root.Get("item_id").String()
	if eventType == "response.output_item.added" {
		item := root.Get("item")
		if item.Get("type").String() != "message" || item.Get("role").String() != "assistant" {
			return
		}
		key = item.Get("id").String()
	} else if eventType == "response.content_part.added" || eventType == "response.content_part.done" {
		kind := root.Get("part.type").String()
		if kind != "output_text" && kind != "refusal" {
			return
		}
	}
	fallback := ""
	if index := root.Get("output_index"); index.Type == gjson.Number && index.Int() >= 0 {
		fallback = "#" + index.Raw
	}
	if len(fallback) > 192 {
		v.gap("message_identity")
		return
	}
	if key == "" {
		key = fallback
	}
	if key == "" || len(key) > 192 {
		v.gap("message_identity")
		return
	}
	if _, done := v.items[key]; done {
		return
	}
	if _, exists := v.pendingText[key]; exists {
		return
	}
	if len(v.pendingText)+len(v.items) >= MaxItems {
		v.gap("item_limit")
		return
	}
	if v.pendingText == nil {
		v.pendingText = make(map[string]bool)
	}
	if fallback != "" {
		if alias := v.pendingTextIndex[fallback]; alias != "" && alias != key && v.pendingText[alias] {
			if alias != fallback {
				v.gap("conflicting_message")
				return
			}
			delete(v.pendingText, alias)
		}
		if len(v.pendingTextIndex) >= MaxItems {
			v.gap("item_limit")
			return
		}
		if v.pendingTextIndex == nil {
			v.pendingTextIndex = make(map[string]string)
		}
		v.pendingTextIndex[strings.Clone(fallback)] = strings.Clone(key)
	}
	v.pendingText[strings.Clone(key)] = true
}

func (v *verdictState) addText(key string, blank bool) {
	if old, ok := v.items[key]; ok {
		if old != blank {
			v.gap("conflicting_message")
			v.items[strings.Clone(key)] = false
		}
		return
	}
	if len(v.items) >= MaxItems {
		v.gap("item_limit")
		return
	}
	if blank {
		n := 0
		for _, b := range v.items {
			if b {
				n++
			}
		}
		if n >= MaxBlankItems {
			v.gap("blank_item_limit")
			return
		}
	}
	if v.items == nil {
		v.items = make(map[string]bool)
	}
	v.items[strings.Clone(key)], v.known = blank, true
}
func (v *verdictState) response(root gjson.Result) {
	status := root.Get("status").String()
	if status != "" && status != "completed" {
		v.gap("response_incomplete")
	}
	output := root.Get("output")
	if !output.IsArray() {
		return
	}
	output.ForEach(func(index, item gjson.Result) bool {
		if index.Int() >= MaxItems {
			v.gap("item_limit")
			return false
		}
		v.item(item, "#"+index.Raw)
		return true
	})
}

// Text deltas set one scalar before returning, without parsing or retaining data.
func (a *Attempt) ObserveString(data, eventType string) {
	if a.c == nil {
		return
	}
	if eventType == "response.output_text.delta" {
		// Hot tokens only set a scalar: no parsing, locking or buffer retention.
		if atomic.LoadUint32(&a.closed) == 0 && atomic.LoadUint32(&a.textDeltaSeen) == 0 {
			atomic.StoreUint32(&a.textDeltaSeen, 1)
		}
		return
	}
	switch eventType {
	case "response.output_item.added", "response.content_part.added", "response.content_part.done", "response.output_text.done", "response.refusal.done", "response.output_item.done", "response.completed", "response.done", "response.failed", "response.incomplete", "error":
	default:
		return
	}
	v := a.locked()
	if v == nil {
		return
	}
	defer a.unlock()
	if v.protocol == "" {
		v.protocol = "responses"
	}
	switch eventType {
	case "error":
		v.pendingError = true
		return
	case "response.failed", "response.incomplete":
		v.gap("stream_failed")
		if gjson.Valid(data) {
			v.response(gjson.Get(data, "response"))
		}
		return
	case "response.completed", "response.done":
		v.complete = true
		if data == "" {
			return
		}
	}
	if !gjson.Valid(data) {
		v.gap("invalid_json")
		return
	}
	switch eventType {
	case "response.output_item.added", "response.content_part.added", "response.content_part.done", "response.output_text.done", "response.refusal.done":
		v.textStarted(gjson.Parse(data), eventType)
		return
	}
	if eventType == "response.output_item.done" {
		if v.events >= MaxItems {
			v.gap("item_limit")
			return
		}
		v.events++
		fallback := ""
		if index := gjson.Get(data, "output_index"); index.Type == gjson.Number && index.Int() >= 0 {
			fallback = "#" + index.Raw
		}
		v.item(gjson.Get(data, "item"), fallback)
	} else {
		// Some compatible servers only emit the final output array. Exact message
		// IDs deduplicate it with item events without hiding earlier blank messages.
		v.response(gjson.Get(data, "response"))
	}
}
func (a *Attempt) ObserveJSON(data []byte) {
	if a.c == nil {
		return
	}
	v := a.locked()
	if v == nil {
		return
	}
	defer a.unlock()
	if !gjson.ValidBytes(data) {
		v.gap("invalid_json")
		return
	}
	root := gjson.ParseBytes(data)
	if root.Get("choices").IsArray() {
		v.protocol = "chat"
		v.chatEvent(root, false)
		return
	}
	v.protocol = "responses_json"
	if root.Get("response").IsObject() {
		root = root.Get("response")
	}
	v.response(root)
	v.complete = root.Get("status").String() == "completed" || (root.Get("status").String() == "" && root.Get("output").IsArray())
}
func (a *Attempt) ObserveChat(data string) {
	if a.c == nil || data == "[DONE]" {
		return
	}
	v := a.locked()
	if v == nil {
		return
	}
	defer a.unlock()
	v.protocol = "chat"
	if !gjson.Valid(data) {
		v.gap("invalid_json")
		return
	}
	v.chatEvent(gjson.Parse(data), true)
}
func (v *verdictState) chatEvent(root gjson.Result, streaming bool) {
	if root.Get("error").Exists() {
		v.gap("stream_failed")
		return
	}
	choices := root.Get("choices")
	if !choices.IsArray() {
		v.gap("unknown_content")
		return
	}
	choices.ForEach(func(_, choice gjson.Result) bool {
		index := choice.Get("index")
		if index.Type != gjson.Number || index.Int() < 0 || index.Int() >= MaxItems {
			v.gap("choice_limit")
			return true
		}
		if v.chat == nil {
			v.chat = make(map[int64]*chatChoice)
		}
		c := v.chat[index.Int()]
		if c == nil {
			c = &chatChoice{}
			v.chat[index.Int()] = c
		}
		message := choice.Get("message")
		if streaming {
			message = choice.Get("delta")
		}
		if !message.IsObject() {
			v.gap("unknown_content")
			return true
		}
		if role := message.Get("role").String(); role != "" && role != "assistant" {
			v.gap("unknown_role")
		}
		text := message.Get("content")
		if text.Type == gjson.String {
			c.text = true
			c.nonblank = c.nonblank || strings.TrimSpace(text.Str) != ""
		} else if text.Exists() && text.Type != gjson.Null {
			v.gap("unknown_content")
		}
		if message.Get("tool_calls.#").Int() > 0 || message.Get("function_call.name").String() != "" || message.Get("reasoning_content").String() != "" || message.Get("reasoning").String() != "" {
			c.nontext = true
		}
		if strings.TrimSpace(message.Get("refusal").String()) != "" {
			c.text = true
			c.nonblank = true
		}
		finish := choice.Get("finish_reason")
		if finish.Type == gjson.String && finish.Str != "" {
			c.done = true
			if finish.Str == "length" {
				v.gap("response_incomplete")
			}
			if c.nontext && !c.nonblank {
				v.known = true
			} else if c.text {
				v.addText("chat:"+strconv.FormatInt(index.Int(), 10), !c.nonblank)
			} else if c.nontext {
				v.known = true
			} else {
				v.gap("empty_text")
			}
		}
		return true
	})
	if len(v.chat) > 0 {
		v.complete = true
		for _, c := range v.chat {
			if !c.done {
				v.complete = false
				break
			}
		}
	}
}

// Multi-turn WS usage uses response IDs, not one repeated HTTP connection ID.
func (a *Attempt) UseResponseID(id string) {
	if id == "" || len(id) > 192 {
		return
	}
	v := a.locked()
	if v == nil {
		return
	}
	defer a.unlock()
	if v.responseID != id {
		v.responseID = strings.Clone(id)
	}
	v.protocol = "responses_ws"
}
