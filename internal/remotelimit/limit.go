// Package remotelimit limits failed authentications per source address.
// When the table is full, the oldest unblocked source is evicted for a new one;
// a new source is refused only when every tracked source is blocked.
package remotelimit

import (
	"net/netip"
	"sync"
	"time"
)

const (
	// MaxFailures is how many failures inside one window block a source.
	MaxFailures = 10
	// FailureWindow is how long failures are counted from the first one.
	FailureWindow = 10 * time.Minute
	// BlockFor is how long a blocked source stays blocked.
	BlockFor = 10 * time.Minute
	// MaxSources is the most sources the table tracks at once.
	MaxSources = 4096
)

// Key identifies a source: its /32 for IPv4 or its /64 for IPv6.
type Key netip.Prefix

// SourceKey maps an address to its Key, unmapping IPv4-in-IPv6 first.
// The zero Addr maps to one shared key, so invalid addresses fail closed together.
func SourceKey(a netip.Addr) Key {
	a = a.Unmap().WithZone("")
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return Key{}
	}
	return Key(p)
}

// String returns the key in prefix form.
func (k Key) String() string { return netip.Prefix(k).String() }

type entry struct {
	start        time.Time
	last         time.Time
	count        int
	blockedUntil time.Time
}

// Sources is a concurrency-safe table of failure counts per source.
type Sources struct {
	mu  sync.Mutex
	m   map[Key]*entry
	now func() time.Time
	// blocked counts the blocked entries; nextUnblock is the earliest
	// blockedUntil among them. Blocks end lazily, so the count is redone
	// once nextUnblock has passed: one scan per expiry, never one per call.
	blocked     int
	nextUnblock time.Time
}

// New returns an empty table; a nil clock means time.Now.
func New(now func() time.Time) *Sources {
	if now == nil {
		now = time.Now
	}
	return &Sources{m: make(map[Key]*entry), now: now}
}

// Allow reports whether the source may try to authenticate.
// It never changes the table's entries, so only Fail evicts or inserts.
// It is not atomic with Fail: if the table fills in between, that Fail is
// dropped and the next Allow refuses the source.
func (s *Sources) Allow(a netip.Addr) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	e := s.m[SourceKey(a)]
	if e == nil {
		return s.admitsLocked(now)
	}
	return !now.Before(e.blockedUntil)
}

// Fail records a failure and reports true when it starts a block.
func (s *Sources) Fail(a netip.Addr) (blocked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.recountLocked(now)
	k := SourceKey(a)
	e := s.m[k]
	if e == nil {
		if s.fullLocked(now) {
			return false
		}
		e = &entry{start: now}
		s.m[k] = e
	}
	if now.Before(e.blockedUntil) {
		return false
	}
	if !e.blockedUntil.IsZero() || now.Sub(e.start) >= FailureWindow {
		*e = entry{start: now}
	}
	e.last = now
	e.count++
	if e.count >= MaxFailures {
		e.blockedUntil = now.Add(BlockFor)
		s.noteBlockLocked(e.blockedUntil)
		return true
	}
	return false
}

// Full reports whether the table is at MaxSources and every entry is blocked.
func (s *Sources) Full() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.admitsLocked(s.now())
}

// admitsLocked reports whether an unknown source could be added, without
// changing the map: in constant time between block expiries.
func (s *Sources) admitsLocked(now time.Time) bool {
	s.recountLocked(now)
	return len(s.m) < MaxSources || s.blocked < len(s.m)
}

// recountLocked makes blocked exact for now: once the earliest counted block
// has ended, it counts the entries still blocked. Only unblocked entries are
// ever removed or reset, so between expiries the count stays exact.
func (s *Sources) recountLocked(now time.Time) {
	if s.blocked == 0 || now.Before(s.nextUnblock) {
		return
	}
	s.blocked, s.nextUnblock = 0, time.Time{}
	for _, e := range s.m {
		if now.Before(e.blockedUntil) {
			s.noteBlockLocked(e.blockedUntil)
		}
	}
}

func (s *Sources) noteBlockLocked(until time.Time) {
	s.blocked++
	if s.nextUnblock.IsZero() || until.Before(s.nextUnblock) {
		s.nextUnblock = until
	}
}

// fullLocked (Fail only) makes room when at capacity and reports whether it could not.
// It drops idle entries, then evicts the unblocked entry with the oldest failure.
func (s *Sources) fullLocked(now time.Time) bool {
	if len(s.m) < MaxSources {
		return false
	}
	var oldest Key
	var oldestAt time.Time
	found := false
	for k, e := range s.m {
		if !now.Before(e.blockedUntil) && now.Sub(e.start) >= FailureWindow {
			delete(s.m, k)
			continue
		}
		if now.Before(e.blockedUntil) {
			continue
		}
		if !found || e.last.Before(oldestAt) {
			oldest, oldestAt, found = k, e.last, true
		}
	}
	if len(s.m) < MaxSources {
		return false
	}
	if !found {
		return true
	}
	delete(s.m, oldest)
	return false
}
