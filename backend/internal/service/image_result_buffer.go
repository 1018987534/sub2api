package service

import (
	"bytes"
	"sync"
	"time"
)

// Image bytes never go through the shared request journal or task store.
// A failed admission must not evict an existing, possibly paid, result.
type imageResultBuffer struct {
	mu      sync.Mutex
	entries map[string]*imageResultEntry
	used    int
}

type imageResultEntry struct {
	body    []byte
	expires time.Time
	timer   *time.Timer
}

func (b *imageResultBuffer) put(id string, body []byte, ttl time.Duration, budget int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(body) == 0 || len(body) > budget-b.used || len(b.entries) >= 4096 || b.entries[id] != nil {
		return false
	}
	if b.entries == nil {
		b.entries = make(map[string]*imageResultEntry)
	}
	entry := &imageResultEntry{body: bytes.Clone(body), expires: time.Now().Add(ttl)}
	b.entries[id] = entry
	b.used += len(body)
	entry.timer = time.AfterFunc(ttl, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.entries[id] == entry && !time.Now().Before(entry.expires) {
			b.removeLocked(id)
		}
	})
	return true
}

func (b *imageResultBuffer) get(id string, grace time.Duration) []byte {
	b.mu.Lock()
	entry := b.entries[id]
	if entry == nil || !time.Now().Before(entry.expires) {
		b.mu.Unlock()
		return nil
	}
	// Only shorten the initial retention window. Polling never extends it.
	if grace > 0 && time.Until(entry.expires) > grace {
		entry.expires = time.Now().Add(grace)
		entry.timer.Reset(grace)
	}
	body := entry.body
	b.mu.Unlock()
	return bytes.Clone(body)
}

func (b *imageResultBuffer) remove(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(id)
}

func (b *imageResultBuffer) removeLocked(id string) {
	if entry := b.entries[id]; entry != nil {
		entry.timer.Stop()
		b.used -= len(entry.body)
		delete(b.entries, id)
	}
}
