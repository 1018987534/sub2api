// Package outputquality observes completed Responses messages off the request path.
// It has no account mutation, database, billing-pool or scheduler dependency.
package outputquality

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
)

const MaxFrameBytes = 4096
const MaxFrames = 8
const QueueSize = 256
const maxPending = 1024

type Meta struct {
	AccountID         int64  `json:"account_id"`
	GroupID           int64  `json:"group_id"`
	APIKeyID          int64  `json:"api_key_id"`
	ClientRequestID   string `json:"client_request_id,omitempty"`
	LocalRequestID    string `json:"local_request_id,omitempty"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty"`
	Model             string `json:"model"`
}

type Record struct {
	BlankItems []string `json:"blank_items"`
	Version    int      `json:"version"`
	EventID    string   `json:"event_id"`
	Platform   string   `json:"group_platform"`
	Meta
	At            time.Time `json:"at"`
	Observed      bool      `json:"observed"`
	BlankMessages int       `json:"blank_messages"`
	Partial       bool      `json:"partial"`
}

type control struct {
	Enabled      bool   `json:"enabled"`
	EnabledSince string `json:"enabled_since"`
}

type job struct {
	accountID, groupID, apiKeyID int64
	ids                          [4][192]byte
	lengths                      [4]uint16
	seq                          uint64
	n                            int
	end                          bool
	seen, sent                   uint32
	complete, partial            bool
	data                         [MaxFrameBytes]byte
}

func (j *job) packMeta(m Meta) {
	j.accountID, j.groupID, j.apiKeyID = m.AccountID, m.GroupID, m.APIKeyID
	for i, s := range []string{m.ClientRequestID, m.LocalRequestID, m.UpstreamRequestID, m.Model} {
		j.lengths[i] = uint16(copy(j.ids[i][:], s))
	}
}
func (j *job) unpackMeta() Meta {
	return Meta{AccountID: j.accountID, GroupID: j.groupID, APIKeyID: j.apiKeyID, ClientRequestID: string(j.ids[0][:j.lengths[0]]), LocalRequestID: string(j.ids[1][:j.lengths[1]]), UpstreamRequestID: string(j.ids[2][:j.lengths[2]]), Model: string(j.ids[3][:j.lengths[3]])}
}

type Collector struct {
	root, runID, instance string
	jobs, free            chan *job
	slots                 []job
	stop, done            chan struct{}
	once                  sync.Once
	enabled               atomic.Bool
	sequence              atomic.Uint64
	dropped               atomic.Uint64
	writeErrors           atomic.Uint64
	emitted               atomic.Uint64
}

// Attempt is a small request-local value. It never owns response buffers or a context.
// Atomic scalar operations also tolerate a cancelled reader finishing concurrently.
type Attempt struct {
	c                                     *Collector
	meta                                  Meta
	seq                                   uint64
	seen, sent, partial, complete, closed uint32
}

func Root() string {
	if p := os.Getenv("GATEWAY_OUTPUT_QUALITY_DIRECTORY"); p != "" {
		return p
	}
	return "./data/private/output-quality"
}

func readControl(root string) (control, error) {
	var c control
	p := filepath.Join(root, "control.json")
	st, err := os.Lstat(p)
	if err != nil {
		return c, err
	}
	if !st.Mode().IsRegular() || st.Size() > 4096 {
		return c, fmt.Errorf("invalid output-quality control")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

// Start is deliberately fail-open for traffic and default-off. All filesystem work
// happens at startup or in run(), never in Begin/Observe/Finish.
func Start(root, instance string) *Collector {
	ctrl, err := readControl(root)
	if err != nil || !ctrl.Enabled {
		return nil
	}
	if st, err := os.Lstat(root); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if instance == "" {
		instance = "local"
	}
	if len(instance) > 96 {
		return nil
	}
	for _, ch := range instance {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch == '.') {
			return nil
		}
	}
	for _, dir := range []string{"instances", "health"} {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0700); err != nil {
			return nil
		}
		if st, err := os.Lstat(p); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return nil
		}
	}
	var seed [12]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil
	}
	c := &Collector{root: root, instance: instance, runID: hex.EncodeToString(seed[:]), jobs: make(chan *job, QueueSize), free: make(chan *job, QueueSize), slots: make([]job, QueueSize), stop: make(chan struct{}), done: make(chan struct{})}
	for i := range c.slots {
		c.free <- &c.slots[i]
	}
	c.enabled.Store(true)
	go c.run()
	return c
}

func (c *Collector) Begin(groupPlatform string, m Meta) Attempt {
	if c == nil || !c.enabled.Load() || groupPlatform != "openai" || m.AccountID <= 0 || m.GroupID <= 0 || m.APIKeyID <= 0 {
		return Attempt{}
	}
	for _, s := range []string{m.ClientRequestID, m.LocalRequestID, m.UpstreamRequestID, m.Model} {
		if len(s) > 192 {
			return Attempt{}
		}
	}
	if m.ClientRequestID == "" && m.LocalRequestID == "" && m.UpstreamRequestID == "" {
		return Attempt{}
	}
	return Attempt{c: c, meta: m, seq: c.sequence.Add(1)}
}

func (a *Attempt) Observe(data []byte, eventType string) {
	if a.c == nil {
		return
	}
	switch eventType {
	case "response.failed", "response.incomplete", "error":
		atomic.StoreUint32(&a.partial, 1)
		return
	case "response.completed", "response.done":
		atomic.StoreUint32(&a.complete, 1)
		return
	case "response.output_item.done":
	default:
		return
	}
	if atomic.LoadUint32(&a.closed) != 0 {
		return
	}
	n := atomic.AddUint32(&a.seen, 1)
	if !a.c.enabled.Load() || n > MaxFrames || len(data) > MaxFrameBytes {
		atomic.StoreUint32(&a.partial, 1)
		a.c.dropped.Add(1)
		return
	}
	select {
	case j := <-a.c.free:
		j.packMeta(a.meta)
		j.seq, j.n, j.end = a.seq, len(data), false
		copy(j.data[:], data)
		select {
		case a.c.jobs <- j:
			atomic.AddUint32(&a.sent, 1)
		default:
			a.c.release(j)
			atomic.StoreUint32(&a.partial, 1)
			a.c.dropped.Add(1)
		}
	default:
		atomic.StoreUint32(&a.partial, 1)
		a.c.dropped.Add(1)
	}
}

func (a *Attempt) Finish() {
	if a.c == nil || atomic.SwapUint32(&a.closed, 1) != 0 {
		return
	}
	select {
	case j := <-a.c.free:
		j.packMeta(a.meta)
		j.seq, j.n, j.end = a.seq, 0, true
		j.seen, j.sent = atomic.LoadUint32(&a.seen), atomic.LoadUint32(&a.sent)
		j.complete, j.partial = atomic.LoadUint32(&a.complete) != 0, atomic.LoadUint32(&a.partial) != 0
		select {
		case a.c.jobs <- j:
		default:
			a.c.release(j)
			a.c.dropped.Add(1)
		}
	default:
		a.c.dropped.Add(1)
	}
}

func (c *Collector) release(j *job) {
	clear(j.data[:j.n])
	for i, n := range j.lengths {
		clear(j.ids[i][:n])
		j.lengths[i] = 0
	}
	j.n = 0
	c.free <- j
}

func (c *Collector) Close() {
	if c == nil {
		return
	}
	c.enabled.Store(false)
	c.once.Do(func() { close(c.stop) })
	select {
	case <-c.done:
	case <-time.After(time.Second):
	}
}

// classify returns a stable message identity and its verdict. Unknown schemas are
// never normal. Completed tool/reasoning items are irrelevant, not blank text.
func classify(data []byte) (key string, text, blank, known bool) {
	if !gjson.ValidBytes(data) {
		return "", false, false, false
	}
	item := gjson.GetBytes(data, "item")
	if !item.IsObject() {
		return "", false, false, false
	}
	kind := item.Get("type").String()
	switch kind {
	case "function_call", "custom_tool_call", "reasoning", "web_search_call", "image_generation_call", "file_search_call", "computer_call":
		return "", false, false, true
	case "message":
	default:
		return "", false, false, false
	}
	if item.Get("role").String() != "assistant" || item.Get("status").String() != "completed" {
		return "", false, false, false
	}
	key = item.Get("id").String()
	if len(key) > 192 {
		return "", false, false, false
	}
	if key == "" {
		index := gjson.GetBytes(data, "output_index")
		if index.Type != gjson.Number || index.Int() < 0 {
			return "", false, false, false
		}
		key = "#" + index.Raw
	}
	content := item.Get("content")
	if !content.IsArray() {
		return key, false, false, false
	}
	count, total, nonblank := 0, 0, false
	valid := true
	content.ForEach(func(_, part gjson.Result) bool {
		count++
		if count > 32 || part.Get("type").String() != "output_text" {
			valid = false
			return false
		}
		s := part.Get("text")
		if s.Type != gjson.String {
			valid = false
			return false
		}
		value := s.String()
		total += len(value)
		if strings.TrimSpace(value) != "" {
			nonblank = true
		}
		return true
	})
	if !valid || count == 0 || total == 0 {
		return key, false, false, false
	}
	return key, true, !nonblank, true
}

type pending struct {
	meta    Meta
	at      time.Time
	frames  uint32
	texts   int
	blank   int
	invalid bool
	ids     map[string]bool
}

func (c *Collector) run() {
	defer close(c.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	states := map[uint64]*pending{}
	path := filepath.Join(c.root, "instances", c.instance+"-"+c.runID+".jsonl")
	var file *os.File
	var writer *bufio.Writer
	var size int64
	open := func() bool {
		if file != nil {
			return true
		}
		var err error
		file, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			c.writeErrors.Add(1)
			file = nil
			return false
		}
		writer = bufio.NewWriterSize(file, 32768)
		if st, e := file.Stat(); e == nil {
			size = st.Size()
		}
		return true
	}
	flush := func() {
		if writer != nil {
			if err := writer.Flush(); err != nil {
				c.writeErrors.Add(1)
				_ = file.Close()
				file = nil
				writer = nil
			}
		}
	}
	emit := func(seq uint64, p *pending, observed, partial bool) {
		items := make([]string, 0, p.blank)
		for id, blank := range p.ids {
			if blank {
				items = append(items, id)
			}
		}
		sort.Strings(items)
		r := Record{BlankItems: items, Version: 1, EventID: c.runID + ":" + strconv.FormatUint(seq, 10), Platform: "openai", Meta: p.meta, At: time.Now().UTC(), Observed: observed || p.blank > 0, BlankMessages: p.blank, Partial: partial}
		if !open() {
			return
		}
		b, err := json.Marshal(r)
		if err != nil {
			c.writeErrors.Add(1)
			return
		}
		b = append(b, '\n')
		if size+int64(len(b)) > 8<<20 {
			flush()
			if file != nil {
				_ = file.Close()
			}
			file = nil
			writer = nil
			_ = os.Remove(path + ".3")
			for i := 2; i >= 1; i-- {
				_ = os.Rename(path+"."+strconv.Itoa(i), path+"."+strconv.Itoa(i+1))
			}
			_ = os.Rename(path, path+".1")
			size = 0
			if !open() {
				return
			}
		}
		if _, err = writer.Write(b); err != nil {
			c.writeErrors.Add(1)
			return
		}
		size += int64(len(b))
		c.emitted.Add(1)
	}
	process := func(j *job) {
		defer c.release(j)
		p := states[j.seq]
		if p == nil {
			if len(states) >= maxPending {
				for seq, old := range states {
					emit(seq, old, false, true)
					delete(states, seq)
					c.dropped.Add(1)
					break
				}
			}
			p = &pending{meta: j.unpackMeta(), at: time.Now(), ids: map[string]bool{}}
			states[j.seq] = p
		}
		if j.end {
			covered := j.complete && !j.partial && j.seen == j.sent && p.frames == j.sent && !p.invalid && p.texts > 0
			emit(j.seq, p, covered, !covered)
			delete(states, j.seq)
			return
		}
		p.frames++
		key, text, blank, known := classify(j.data[:j.n])
		if !known {
			p.invalid = true
			return
		}
		if !text {
			return
		}
		if previous, exists := p.ids[key]; exists {
			if previous != blank {
				p.invalid = true
				if previous {
					p.blank--
					p.ids[key] = false
				}
			}
			return
		}
		p.ids[key] = blank
		p.texts++
		if blank {
			p.blank++
		}
	}
	health := func() {
		data, _ := json.Marshal(map[string]any{"version": 1, "instance": c.instance, "run_id": c.runID, "at": time.Now().UTC(), "enabled": c.enabled.Load(), "dropped": c.dropped.Load(), "write_errors": c.writeErrors.Load(), "records": c.emitted.Load()})
		p := filepath.Join(c.root, "health", c.runID+".json")
		if os.WriteFile(p+".tmp", data, 0600) == nil {
			_ = os.Rename(p+".tmp", p)
		}
	}
	ticks := 0
	for {
		select {
		case j := <-c.jobs:
			process(j)
		case <-ticker.C:
			flush()
			ticks++
			if ticks%5 == 0 {
				ctrl, err := readControl(c.root)
				c.enabled.Store(err == nil && ctrl.Enabled)
			}
			if ticks%10 == 0 {
				health()
				for seq, p := range states {
					if time.Since(p.at) > 15*time.Minute {
						emit(seq, p, false, true)
						delete(states, seq)
						c.dropped.Add(1)
					}
				}
			}
		case <-c.stop:
			for {
				select {
				case j := <-c.jobs:
					process(j)
				default:
					for seq, p := range states {
						emit(seq, p, false, true)
					}
					flush()
					health()
					if file != nil {
						_ = file.Close()
					}
					return
				}
			}
		}
	}
}
