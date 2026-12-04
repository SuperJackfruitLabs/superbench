package remoterelay

import (
	"cmp"
	"context"
	"slices"
	"sync"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
)

// admit takes a relay slot for x: at most MaxRelayConns host-wide and
// MaxConnsPerRelay per relay key.
func (s *Server) admit(x *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = map[*conn]struct{}{}
	}
	if len(s.conns) >= MaxRelayConns {
		return false
	}
	n := 0
	for c := range s.conns {
		if c.relay.Fingerprint == x.relay.Fingerprint {
			n++
		}
	}
	if n >= MaxConnsPerRelay {
		return false
	}
	s.conns[x] = struct{}{}
	return true
}

func (s *Server) drop(x *conn) {
	s.mu.Lock()
	delete(s.conns, x)
	s.mu.Unlock()
}

func (s *Server) snapshot() []*conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		out = append(out, c)
	}
	return out
}

// Connections is the relay connections holding a slot, oldest first, as
// their audit rows would read now: relay, fingerprint, source, start and the
// channels opened so far. It never returns a key or a connection.
func (s *Server) Connections() []remoteschema.RelayConn {
	out := []remoteschema.RelayConn{}
	for _, x := range s.snapshot() {
		row := x.row
		row.Channels = x.channels()
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b remoteschema.RelayConn) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.Relay, b.Relay), cmp.Compare(a.Source, b.Source))
	})
	return out
}

// Len is the number of relay connections holding a slot.
func (s *Server) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// conn is one admitted relay connection. mu guards the close reason and the
// channel counts.
type conn struct {
	s      *Server
	sc     *ssh.ServerConn
	relay  remotepolicy.Relay
	row    remoteschema.RelayConn // the audit row as started
	ctx    context.Context        // ends when the connection closes
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	reason string // the first close reason; non-empty once closing
	busy   int    // channels open now
	opened int64  // channels accepted in all
}

// close ends the connection once, with the first reason: handlers see their
// context end and the transport closes, which ends every channel.
func (x *conn) close(reason string) {
	x.mu.Lock()
	if x.reason != "" {
		x.mu.Unlock()
		return
	}
	x.reason = reason
	x.mu.Unlock()
	x.cancel()
	_ = x.sc.Close()
}

func (x *conn) why() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.reason
}

func (x *conn) channels() int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.opened
}

// reserve takes one of the connection's MaxRelayChannels channel slots.
func (x *conn) reserve() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.reason != "" || x.busy >= MaxRelayChannels {
		return false
	}
	x.busy++
	return true
}

// accepted counts a channel the connection accepted.
func (x *conn) accepted() {
	x.mu.Lock()
	x.opened++
	x.mu.Unlock()
}

func (x *conn) release() {
	x.mu.Lock()
	x.busy--
	x.mu.Unlock()
}
