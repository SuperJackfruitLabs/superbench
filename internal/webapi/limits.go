package webapi

import (
	"log"
	"net/netip"
	"strings"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
)

const (
	// viaSocket names the socket relay as a session's opener.
	viaSocket = "socket"
	// MaxRelayFailures is how many failed sign-ins one workspace front may
	// relay inside remotelimit.FailureWindow; one more refuses that front's
	// sign-ins for remotelimit.BlockFor.
	MaxRelayFailures = 100
	// maxOpeners bounds the per-opener tables: the socket and up to the
	// policy's relays, with room for relays a reload replaced.
	maxOpeners = 64
)

// opener is one path's sign-in limits: failures per source it reports, and
// for a workspace front, its own failures in all.
type opener struct {
	sources      *remotelimit.Sources
	start        time.Time // first failure of the current window
	fails        int
	blockedUntil time.Time
	used         uint64 // last use, in limits.uses
}

// limits keeps each opener's limits apart, so one front's failures (or the
// sources it reports) never block the socket relay or another front.
type limits struct {
	mu   sync.Mutex
	now  func() time.Time
	by   map[string]*opener
	uses uint64
}

func newLimits(now func() time.Time) *limits {
	return &limits{now: now, by: map[string]*opener{}}
}

// get is via's limits, made on first use; when maxOpeners are held, the
// least recently used relay's table makes room (the socket's is never
// dropped). l.mu is held.
func (l *limits) get(via string) *opener {
	l.uses++
	if o := l.by[via]; o != nil {
		o.used = l.uses
		return o
	}
	if len(l.by) >= maxOpeners {
		oldest := ""
		for name, o := range l.by {
			if name != viaSocket && (oldest == "" || o.used < l.by[oldest].used) {
				oldest = name
			}
		}
		delete(l.by, oldest)
	}
	o := &opener{sources: remotelimit.New(l.now), used: l.uses}
	l.by[via] = o
	return o
}

// allow reports whether a sign-in through via from source may be tried.
func (l *limits) allow(via string, from netip.Addr) bool {
	l.mu.Lock()
	o := l.get(via)
	blocked := l.now().Before(o.blockedUntil)
	l.mu.Unlock()
	return !blocked && o.sources.Allow(from)
}

// fail records a failed sign-in through via from source.
func (l *limits) fail(via string, from netip.Addr) {
	l.mu.Lock()
	o := l.get(via)
	now, relayBlocked := l.now(), false
	if strings.HasPrefix(via, "relay:") {
		if !o.blockedUntil.IsZero() && !now.Before(o.blockedUntil) || now.Sub(o.start) >= remotelimit.FailureWindow {
			o.start, o.fails, o.blockedUntil = now, 0, time.Time{}
		}
		if o.fails++; o.fails > MaxRelayFailures && o.blockedUntil.IsZero() {
			o.blockedUntil, relayBlocked = now.Add(remotelimit.BlockFor), true
		}
	}
	l.mu.Unlock()
	if o.sources.Fail(from) {
		log.Printf("web: source %s blocked for %s after %d failed sign-ins", remotelimit.SourceKey(from), remotelimit.BlockFor, remotelimit.MaxFailures)
	}
	if relayBlocked {
		log.Printf("web: %s sign-ins refused for %s after %d failed sign-ins", via, remotelimit.BlockFor, MaxRelayFailures+1)
	}
}
