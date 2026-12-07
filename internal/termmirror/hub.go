// Package termmirror is a bench's terminal mirror: the output of the lease
// holder's writer sessions and supervised runs, kept in a per-bench ring by
// absolute offset and fanned out to watchers. Watchers never have an input
// path. Writers never block, and nothing is copied while a bench has no
// watcher.
package termmirror

import (
	"context"
	"errors"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// RingBytes is how much of each bench's newest output the mirror keeps.
	RingBytes = 256 << 10
	// MaxQueued is how many unsent bytes a subscriber may fall behind
	// before it is ended with reason "dropped".
	MaxQueued = 1 << 20
	// WebWatchTTL is how long one Touch keeps a web viewer a watcher.
	WebWatchTTL = 15 * time.Second
)

// Chunk is one Read's reply. Data holds the bytes from Start-or-cursor up to
// Cursor; Gap says the asked cursor was older than the ring and bytes were
// lost; Start is the oldest offset the ring still holds.
type Chunk struct {
	Data   []byte
	Start  int64
	Cursor int64
	Gap    bool
}

// Hub holds the mirror of every bench. The zero value is not usable; call New.
type Hub struct {
	now     func() time.Time
	mu      sync.Mutex
	benches map[string]*bench
}

type bench struct {
	h *Hub

	// Read without b.mu by the writer's fast path.
	subCount atomic.Int32
	webUntil atomic.Int64 // unix nanoseconds until which a web viewer watches
	lost     atomic.Bool  // output went unmirrored since the last mirrored byte

	mu        sync.Mutex
	ring      ring
	gen       uint64        // bumped by a Lease change; writers of an older one are dropped
	holder    string        // the holder named by the last Lease
	notify    chan struct{} // closed on the next mirrored byte; nil with no waiting reader
	subs      map[*Sub]struct{}
	web       map[string]time.Time // principal -> last Touch
	lastWrite time.Time
	hasWrite  bool
	open      int
}

// New returns an empty hub reading time from now.
func New(now func() time.Time) *Hub {
	return &Hub{now: now, benches: map[string]*bench{}}
}

func (h *Hub) bench(id string) *bench {
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.benches[id]
	if b == nil {
		b = &bench{h: h, subs: map[*Sub]struct{}{}, web: map[string]time.Time{}}
		h.benches[id] = b
	}
	return b
}

func (h *Hub) lookup(id string) *bench {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.benches[id]
}

func (b *bench) watched() bool {
	return b.subCount.Load() > 0 || b.h.now().UnixNano() < b.webUntil.Load()
}

// settleLocked turns output that went unmirrored into a break in the ring
// before anyone reads it. b.mu held.
func (b *bench) settleLocked() {
	if b.lost.Swap(false) {
		b.ring.skip()
	}
}

// appendLocked mirrors p into the ring and to every subscriber. b.mu held.
func (b *bench) appendLocked(p []byte) {
	if len(p) == 0 {
		return
	}
	b.settleLocked()
	b.ring.write(p)
	if len(b.subs) > 0 {
		data := append([]byte(nil), p...) // shared, never modified
		for s := range b.subs {
			s.push(data)
		}
	}
	if b.notify != nil {
		close(b.notify)
		b.notify = nil
	}
}

type writer struct {
	b   *bench
	gen uint64
}

// Writer returns the tap for one writer session or run of the bench. Write
// never blocks on watchers and always reports the whole of p written; while
// the bench is unwatched it copies nothing. Bytes written after a Lease
// that changed the holder after this call are dropped, so a holder's taps
// must be made after the Lease that names it.
func (h *Hub) Writer(benchID string) io.Writer {
	b := h.bench(benchID)
	b.mu.Lock()
	defer b.mu.Unlock()
	return &writer{b: b, gen: b.gen}
}

func (w *writer) Write(p []byte) (int, error) {
	if !w.b.watched() {
		if len(p) > 0 && !w.b.lost.Load() {
			w.b.lost.Store(true)
		}
		return len(p), nil
	}
	w.b.mu.Lock()
	if w.gen == w.b.gen {
		w.b.appendLocked(p)
	}
	w.b.mu.Unlock()
	return len(p), nil
}

// Header writes the line "── <name> ──" that precedes an exec command's
// output. Like output, it is not kept while the bench is unwatched.
func (h *Hub) Header(benchID, name string) {
	b := h.bench(benchID)
	if !b.watched() {
		b.lost.Store(true)
		return
	}
	b.mu.Lock()
	b.appendLocked(marker(name))
	b.mu.Unlock()
}

// Lease records the bench's lease holder. When the holder changes, it marks
// the ring with "── lease: <holder> ──" and drops any later bytes from
// writers made before this call, so the old holder's late output never shows
// after the mark. The same holder again (a renewal) changes nothing. Like a
// header, the mark is not kept while the bench is unwatched.
func (h *Hub) Lease(benchID, holder string) {
	b := h.bench(benchID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if holder == b.holder {
		return
	}
	b.holder = holder
	b.gen++
	if !b.watched() {
		b.lost.Store(true)
		return
	}
	b.appendLocked(marker("lease: " + holder))
}

// marker frames a name as one terminal line; control bytes in the name
// become '?' so a name cannot move the cursor or end the line early.
func marker(name string) []byte {
	out := make([]byte, 0, len(name)+16)
	out = append(out, "── "...)
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f {
			c = '?'
		}
		out = append(out, c)
	}
	return append(out, " ──\r\n"...)
}

// Input records an input byte on a writer session of the bench: the bench's
// last write.
func (h *Hub) Input(benchID string) {
	b := h.bench(benchID)
	t := h.now()
	b.mu.Lock()
	b.lastWrite, b.hasWrite = t, true
	b.mu.Unlock()
}

// LastWrite is the time of the bench's latest input, false until one arrives.
func (h *Hub) LastWrite(benchID string) (time.Time, bool) {
	b := h.lookup(benchID)
	if b == nil {
		return time.Time{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastWrite, b.hasWrite
}

// Open marks a writer session or mirrored run of the bench open until done
// is called. done may be called more than once.
func (h *Hub) Open(benchID string) (done func()) {
	b := h.bench(benchID)
	b.mu.Lock()
	b.open++
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			b.open--
			b.mu.Unlock()
		})
	}
}

// Live reports whether the bench has an open writer session or run.
func (h *Hub) Live(benchID string) bool {
	b := h.lookup(benchID)
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open > 0
}

// Read returns up to max bytes after cursor. A cursor past the end is
// clamped to the end; one older than the ring starts at the ring with Gap.
// With nothing to return, it waits up to wait for a mirrored byte; an ended
// ctx returns the empty chunk with ctx's error. Read does not make the caller
// a watcher: a web caller Touches first, or nothing is mirrored to read.
// Output that went unmirrored is a break: a cursor from before it gets Gap.
func (h *Hub) Read(ctx context.Context, benchID string, cursor int64, wait time.Duration, max int) (Chunk, error) {
	if max <= 0 {
		max = RingBytes
	}
	b := h.bench(benchID)
	var timer *time.Timer
	gap := false // carried across waits: a gap found before waiting still counts
	for {
		b.mu.Lock()
		b.settleLocked()
		c := Chunk{Start: b.ring.start(), Cursor: cursor}
		if c.Cursor > b.ring.end {
			c.Cursor = b.ring.end
		}
		if c.Cursor < c.Start {
			c.Cursor, gap = c.Start, true
		}
		c.Gap = gap
		if c.Cursor < b.ring.end || wait <= 0 {
			c.Data = b.ring.read(c.Cursor, max)
			c.Cursor += int64(len(c.Data))
			b.mu.Unlock()
			return c, nil
		}
		if b.notify == nil {
			b.notify = make(chan struct{})
		}
		ch := b.notify
		b.mu.Unlock()
		if timer == nil {
			timer = time.NewTimer(wait)
			defer timer.Stop()
		}
		select {
		case <-ch:
			cursor = c.Cursor
		case <-timer.C:
			return c, nil
		case <-ctx.Done():
			return c, ctx.Err()
		}
	}
}

// Touch makes principal a web watcher of the bench for WebWatchTTL.
func (h *Hub) Touch(benchID, principal string) {
	b := h.bench(benchID)
	now := h.now()
	b.mu.Lock()
	b.web[principal] = now
	if until := now.Add(WebWatchTTL).UnixNano(); until > b.webUntil.Load() {
		b.webUntil.Store(until)
	}
	b.mu.Unlock()
}

// Watchers counts the bench's web viewers touched within WebWatchTTL plus
// its open subscribers, and lists their principals sorted and unique.
func (h *Hub) Watchers(benchID string) (count int, principals []string) {
	b := h.lookup(benchID)
	if b == nil {
		return 0, []string{}
	}
	now := h.now()
	seen := map[string]bool{}
	b.mu.Lock()
	for p, t := range b.web {
		if now.Sub(t) >= WebWatchTTL {
			delete(b.web, p)
			continue
		}
		count++
		seen[p] = true
	}
	for s := range b.subs {
		count++
		seen[s.principal] = true
	}
	b.mu.Unlock()
	principals = make([]string, 0, len(seen))
	for p := range seen {
		principals = append(principals, p)
	}
	sort.Strings(principals)
	return count, principals
}

// End ends every subscriber of the bench with reason.
func (h *Hub) End(benchID, reason string) {
	b := h.lookup(benchID)
	if b == nil {
		return
	}
	b.mu.Lock()
	for s := range b.subs {
		s.endLocked(reason)
	}
	b.mu.Unlock()
}

// Sub is one attach watcher. C delivers the ring and then live output, and
// is closed once the Sub ends; Done then yields the reason ("dropped" for
// one that fell MaxQueued behind, "closed" after Close, or End's reason).
type Sub struct {
	C    <-chan []byte
	Done <-chan string

	b         *bench
	principal string
	c         chan []byte
	done      chan string
	stop      chan struct{}
	wake      chan struct{}

	mu      sync.Mutex
	pending [][]byte
	queued  int
	ended   bool
}

// Subscribe adds an attach watcher for the bench. Its pump goroutine exits
// when the Sub ends; callers Close it when they leave.
func (h *Hub) Subscribe(benchID, principal string) (*Sub, error) {
	if benchID == "" {
		return nil, errors.New("termmirror: subscribe without a bench")
	}
	b := h.bench(benchID)
	s := &Sub{
		b: b, principal: principal,
		c: make(chan []byte), done: make(chan string, 1),
		stop: make(chan struct{}), wake: make(chan struct{}, 1),
	}
	s.C, s.Done = s.c, s.done
	b.mu.Lock()
	b.settleLocked()
	if data := b.ring.read(b.ring.start(), RingBytes); len(data) > 0 {
		s.pending, s.queued = append(s.pending, data), len(data)
	}
	b.subs[s] = struct{}{}
	b.subCount.Add(1)
	b.mu.Unlock()
	go s.pump()
	return s, nil
}

// Close ends the Sub. It is safe to call more than once.
func (s *Sub) Close() {
	s.b.mu.Lock()
	s.endLocked("closed")
	s.b.mu.Unlock()
}

// push queues data without blocking, or ends the Sub once it would hold more
// than MaxQueued unsent bytes. b.mu held.
func (s *Sub) push(data []byte) {
	s.mu.Lock()
	over := s.queued+len(data) > MaxQueued
	if !over {
		s.pending = append(s.pending, data)
		s.queued += len(data)
	}
	s.mu.Unlock()
	if over {
		s.endLocked("dropped")
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// endLocked ends the Sub once with reason. b.mu held.
func (s *Sub) endLocked(reason string) {
	if _, ok := s.b.subs[s]; !ok {
		return
	}
	delete(s.b.subs, s)
	s.b.subCount.Add(-1)
	s.mu.Lock()
	s.ended = true
	s.pending, s.queued = nil, 0
	s.mu.Unlock()
	close(s.stop)
	s.done <- reason
	close(s.done)
}

// pump hands queued chunks to C one at a time, so a reader that stalls holds
// up only its own queue. It closes C when the Sub ends.
func (s *Sub) pump() {
	defer close(s.c)
	for {
		s.mu.Lock()
		for len(s.pending) == 0 && !s.ended {
			s.mu.Unlock()
			select {
			case <-s.wake:
			case <-s.stop:
			}
			s.mu.Lock()
		}
		if s.ended {
			s.mu.Unlock()
			return
		}
		data := s.pending[0]
		s.pending[0] = nil
		s.pending = s.pending[1:]
		s.mu.Unlock()
		select {
		case s.c <- data:
		case <-s.stop:
			return
		}
		s.mu.Lock()
		s.queued -= len(data)
		s.mu.Unlock()
	}
}
