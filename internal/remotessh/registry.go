package remotessh

import (
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
)

// Registry holds the server's connections: the counts the pre-auth and
// connection limits check, every authenticated connection by ID with its
// bench, key fingerprint, claims and deadline, and each bench's open writer
// and watcher session channels. One Registry serves one listener and the
// renewal hook.
type Registry struct {
	mu       sync.Mutex
	next     uint64
	total    int // accepted connections not yet closed
	unauth   int // of those, connections still in the handshake
	creds    int // of those, credential connections
	conns    map[uint64]*conn
	sessions map[slot]int // open session channels
}

// slot is a bench's writer (read false) or watcher session count.
type slot struct {
	bench string
	read  bool
}

func NewRegistry() *Registry {
	return &Registry{conns: map[uint64]*conn{}, sessions: map[slot]int{}}
}

// admitConn counts a new connection, or refuses it when either the
// connection or the unauthenticated limit is reached. Nothing proportional to
// the client's input is allocated before this returns true.
func (r *Registry) admitConn() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.total >= MaxConnections || r.unauth >= MaxUnauthenticated {
		return false
	}
	r.total++
	r.unauth++
	return true
}

// leaveHandshake moves a counted connection out of the unauthenticated count.
func (r *Registry) leaveHandshake() {
	r.mu.Lock()
	r.unauth--
	r.mu.Unlock()
}

// dropConn forgets a counted connection.
func (r *Registry) dropConn(handshaking bool) {
	r.mu.Lock()
	r.total--
	if handshaking {
		r.unauth--
	}
	r.mu.Unlock()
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
// slots, or gives one back.
func (r *Registry) credential(take bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !take || r.creds < MaxCredentialConns {
		r.creds += map[bool]int{true: 1, false: -1}[take]
		return true
	}
	return false
}
