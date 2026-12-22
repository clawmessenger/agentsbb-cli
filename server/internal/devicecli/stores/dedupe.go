package stores

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

type InboundReplayDedupeOpts struct {
	Path         string
	MaxEntries   int
	FlushDelayMs int
}

// InboundReplayDedupe remembers RongCloud message UIDs that were actually
// dispatched. Checking is read-only; only successful dispatch records a UID.
type InboundReplayDedupe struct {
	path       string
	maxEntries int
	flushDelay time.Duration

	mu    sync.Mutex
	order []string
	seen  map[string]bool
	timer *time.Timer
}

func readProcessedUIDs(path string) []string {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var items []interface{}
	if json.Unmarshal(data, &items) != nil {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func NewInboundReplayDedupe(opts InboundReplayDedupeOpts) *InboundReplayDedupe {
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 2000
	}
	flushMs := opts.FlushDelayMs
	if flushMs <= 0 {
		flushMs = 1000
	}
	d := &InboundReplayDedupe{
		path: opts.Path, maxEntries: maxEntries, flushDelay: time.Duration(flushMs) * time.Millisecond,
		seen: map[string]bool{},
	}
	for _, uid := range readProcessedUIDs(opts.Path) {
		if uid == "" || d.seen[uid] {
			continue
		}
		d.seen[uid] = true
		d.order = append(d.order, uid)
	}
	for len(d.order) > d.maxEntries {
		oldest := d.order[0]
		d.order = d.order[1:]
		delete(d.seen, oldest)
	}
	return d
}

func (d *InboundReplayDedupe) IsDuplicate(messageUID string) bool {
	if messageUID == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seen[messageUID]
}

func (d *InboundReplayDedupe) MarkProcessed(messageUID string) {
	if messageUID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen[messageUID] {
		return
	}
	d.seen[messageUID] = true
	d.order = append(d.order, messageUID)
	for len(d.order) > d.maxEntries {
		oldest := d.order[0]
		d.order = d.order[1:]
		delete(d.seen, oldest)
	}
	if d.path != "" && d.timer == nil {
		var timer *time.Timer
		timer = time.AfterFunc(d.flushDelay, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.timer == timer {
				d.timer = nil
			}
			d.persistLocked()
		})
		d.timer = timer
	}
}

func (d *InboundReplayDedupe) Flush() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.persistLocked()
}

func (d *InboundReplayDedupe) Size() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.order)
}

func (d *InboundReplayDedupe) persistLocked() {
	if d.path == "" {
		return
	}
	data, err := json.Marshal(d.order)
	if err != nil {
		return
	}
	_ = writeFileAtomic(d.path, data, 0o600)
}
