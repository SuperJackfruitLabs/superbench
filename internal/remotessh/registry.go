package remotessh

import (
	"log"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
)

// Registry holds the server's connections: the counts the pre-auth and
// connection limits check, every authenticated connection by ID with its
// bench, key fingerprint, claims and deadline, and each bench's open writer
// and watcher session channels. One Registry serves every listener and the
// renewal hook: the limits are host-wide, and the public listener's sub-caps
// are counted inside them.
type Registry struct {
	mu           sync.Mutex
	next         uint64
	total        int                     // accepted connections not yet closed
	unauth       int                     // of those, connections still in the handshake
	creds        int                     // of those, credential connections
	publicTotal  int                     // of total, the public listener's
	publicUnauth int                     // of unauth, the public listener's
	publicCreds  int                     // of creds, the public listener's
	sources      map[remotelimit.Key]int // publicUnauth by source; no zero entries
	doors        map[remotelimit.Key]int // publicCreds by source; no zero entries
	fullLogged   time.Time               // when the source table was last logged full
	conns        map[uint64]*conn
	sessions     map[slot]int // open session channels
}

// slot is a bench's writer (read false) or watcher session count.
type slot struct {
	bench string
	read  bool
}

func NewRegistry() *Registry {
	return &Registry{conns: map[uint64]*conn{}, sessions: map[slot]int{}, sources: map[remotelimit.Key]int{}, doors: map[remotelimit.Key]int{}}
}

// admitConn counts a new connection from src, or refuses it when the
// connection or the unauthenticated limit is reached, or for a public source
// the public connection, public unauthenticated or its own unauthenticated
// sub-cap. Nothing proportional to the client's input is allocated before
// this returns true.
func (r *Registry) admitConn(src source) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.total >= MaxConnections || r.unauth >= MaxUnauthenticated {
		return false
	}
	if src.public && (r.publicTotal >= PublicMaxConnections || r.publicUnauth >= PublicMaxUnauthenticated ||
		r.sources[src.key] >= PublicMaxUnauthenticatedPerSource) {
		return false
	}
	r.total++
	r.unauth++
	if src.public {
		r.publicTotal++
		r.publicUnauth++
		bump(r.sources, src.key, 1)
	}
	return true
}

// leaveHandshake moves a counted connection out of the unauthenticated counts.
func (r *Registry) leaveHandshake(src source) {
	r.mu.Lock()
	r.unauthDone(src)
	r.mu.Unlock()
}

// dropConn forgets a counted connection.
func (r *Registry) dropConn(src source, handshaking bool) {
	r.mu.Lock()
	r.total--
	if src.public {
		r.publicTotal--
	}
	if handshaking {
		r.unauthDone(src)
	}
	r.mu.Unlock()
}

func (r *Registry) unauthDone(src source) {
	r.unauth--
	if !src.public {
		return
	}
	r.publicUnauth--
	bump(r.sources, src.key, -1)
}

// bump adds d to a per-source count, deleting it at zero.
func bump(m map[remotelimit.Key]int, k remotelimit.Key, d int) {
	if m[k]+d <= 0 {
		delete(m, k)
		return
	}
	m[k] += d
}

// tableFull logs the public source table full, at most once per fullLogEvery.
func (r *Registry) tableFull(now time.Time) {
	r.mu.Lock()
	due := r.fullLogged.IsZero() || now.Sub(r.fullLogged) >= fullLogEvery
	if due {
		r.fullLogged = now
	}
	r.mu.Unlock()
	if due {
		log.Printf("remote public: source table full, refusing new sources")
	}
}

func (r *Registry) add(c *conn) {
	r.mu.Lock()
	r.next++
	c.id = r.next
	r.conns[c.id] = c
	r.mu.Unlock()
}

func (r *Registry) remove(c *conn) {
	r.mu.Lock()
	delete(r.conns, c.id)
	r.mu.Unlock()
}

// Len is the number of authenticated connections registered: a connection is
// registered once it starts serving, which is after the client saw its
// authentication succeed, and forgotten once every one of its sessions ended.
func (r *Registry) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.conns)
}

func (r *Registry) snapshot() []*conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*conn, 0, len(r.conns))
	for _, c := range r.conns {
		out = append(out, c)
	}
	return out
}

// reserveSession takes one of a bench's MaxSessionsPerBench writer session
// slots, or for a watcher one of its MaxWatchSessionsPerBench.
func (r *Registry) reserveSession(benchID string, read bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, limit := slot{benchID, read}, MaxSessionsPerBench
	if read {
		limit = MaxWatchSessionsPerBench
	}
	if r.sessions[k] >= limit {
		return false
	}
	r.sessions[k]++
	return true
}

func (r *Registry) releaseSession(benchID string, read bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := slot{benchID, read}
	if r.sessions[k] <= 1 {
		delete(r.sessions, k)
		return
	}
	r.sessions[k]--
}

// Extend moves the deadline of every open connection authenticated by this
// key fingerprint with exactly these claims to until, when until is later.
// A renewed certificate never revives a closed connection, and a connection
// whose claims differ (another lease, generation or execution) is untouched.
func (r *Registry) Extend(fingerprint string, c remoteca.Claims, until time.Time) {
	if fingerprint == "" {
		return
	}
	for _, x := range r.snapshot() {
		if x.fingerprint == fingerprint && x.claims == c {
			x.extend(until)
		}
	}
}

// credential takes (take true) one of the MaxCredentialConns credential
// slots, for a public source also one of PublicMaxCredentialConns and of its
// own PublicMaxCredentialConnsPerSource, or gives them back.
func (r *Registry) credential(src source, take bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if take && (r.creds >= MaxCredentialConns || src.public &&
		(r.publicCreds >= PublicMaxCredentialConns || r.doors[src.key] >= PublicMaxCredentialConnsPerSource)) {
		return false
	}
	d := map[bool]int{true: 1, false: -1}[take]
	r.creds += d
	if src.public {
		r.publicCreds += d
		bump(r.doors, src.key, d)
	}
	return true
}
