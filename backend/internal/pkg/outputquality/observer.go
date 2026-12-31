// Package outputquality classifies completed output and asynchronously writes
// bounded metadata summaries. Responses text deltas only set an atomic flag.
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
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
)

const QueueSize = 256
const MaxRecordBytes = 16 * 1024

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
	BlankItems      []string `json:"blank_items"`
	DetectorVersion int      `json:"detector_version,omitempty"`
	Version         int      `json:"version"`
	EventID         string   `json:"event_id"`
	Platform        string   `json:"group_platform"`
	Meta
	At            time.Time `json:"at"`
	Observed      bool      `json:"observed"`
	BlankMessages int       `json:"blank_messages"`
	Partial       bool      `json:"partial"`
	NonText       bool      `json:"non_text,omitempty"`
	GapReason     string    `json:"gap_reason,omitempty"`
	Protocol      string    `json:"protocol,omitempty"`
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
	summary                      verdictSummary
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
	c             *Collector
	meta          Meta
	seq           uint64
	closed, busy  uint32
	textDeltaSeen uint32
	state         *verdictState
	access        uint32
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
	// Do not convert ordinary token buffers into strings.
	if eventType == "response.output_text.delta" {
		a.ObserveString("", eventType)
		return
	}
	switch eventType {
	case "response.output_item.added", "response.content_part.added", "response.content_part.done", "response.output_text.done", "response.refusal.done", "response.output_item.done", "response.completed", "response.done", "response.failed", "response.incomplete", "error":
		if a.c != nil {
			a.ObserveString(string(data), eventType)
		}
	}
}

func (a *Attempt) Finish() {
	if a.c == nil || atomic.SwapUint32(&a.closed, 1) != 0 {
		return
	}
	summary := verdictSummary{partial: true, reason: "missing_terminal"}
	if atomic.LoadUint32(&a.textDeltaSeen) != 0 {
		summary.reason = "missing_text_terminal"
	}
	if atomic.LoadUint32(&a.busy) != 0 {
		summary.reason = "observer_busy"
	}
	meta := a.meta
	if atomic.CompareAndSwapUint32(&a.access, 0, 1) {
		if v := a.state; v != nil {
			reason := v.reason
			if atomic.LoadUint32(&a.busy) != 0 {
				reason = "observer_busy"
			}
			if reason == "" && !v.complete && v.pendingError {
				reason = "stream_failed"
			}
			if reason == "" && (len(v.pendingText) > 0 || (atomic.LoadUint32(&a.textDeltaSeen) != 0 && len(v.items) == 0)) {
				reason = "missing_text_terminal"
			}
			if reason == "" && !v.complete {
				reason = "missing_terminal"
			}
			if reason == "" && !v.known {
				reason = "no_output"
			}
			covered := reason == ""
			summary = verdictSummary{items: v.items, observed: covered, partial: !covered, nontext: covered && len(v.items) == 0, reason: reason, protocol: v.protocol}
			if v.responseID != "" {
				meta.ClientRequestID, meta.LocalRequestID, meta.UpstreamRequestID = "", "", v.responseID
			}
		}
		a.unlock()
	} else {
		summary.reason = "observer_busy"
	}
	select {
	case j := <-a.c.free:
		j.packMeta(meta)
		j.seq, j.summary = a.seq, summary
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
	for i, n := range j.lengths {
		clear(j.ids[i][:n])
		j.lengths[i] = 0
	}
	j.summary = verdictSummary{}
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

// classify is the completed-item classifier shared by the package tests.
func classify(data []byte) (key string, text, blank, known bool) {
	if !gjson.ValidBytes(data) {
		return
	}
	var v verdictState
	v.item(gjson.GetBytes(data, "item"), "")
	for k, b := range v.items {
		return k, true, b, v.reason == ""
	}
	return "", false, false, v.known && v.reason == ""
}

func (c *Collector) run() {
	defer close(c.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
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
	process := func(j *job) {
		defer c.release(j)
		items := make([]string, 0)
		for id, blank := range j.summary.items {
			if blank {
				items = append(items, id)
			}
		}
		sort.Strings(items)
		r := Record{BlankItems: items, Version: 1, DetectorVersion: 3, EventID: c.runID + ":" + strconv.FormatUint(j.seq, 10), Platform: "openai", Meta: j.unpackMeta(), At: time.Now().UTC(), Observed: j.summary.observed || len(items) > 0, BlankMessages: len(items), Partial: j.summary.partial, NonText: j.summary.nontext, GapReason: j.summary.reason, Protocol: j.summary.protocol}
		if !open() {
			return
		}
		b, err := json.Marshal(r)
		if err != nil {
			c.writeErrors.Add(1)
			return
		}
		if len(b) >= MaxRecordBytes {
			c.dropped.Add(1)
			return
		}
		b = append(b, 10)
		if size+int64(len(b)) > 8<<20 {
			flush()
			if file != nil {
				_ = file.Close()
			}
			file, writer = nil, nil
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

			}
		case <-c.stop:
			for {
				select {
				case j := <-c.jobs:
					process(j)
				default:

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
