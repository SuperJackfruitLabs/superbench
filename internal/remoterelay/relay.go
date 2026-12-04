// Package remoterelay is the SSH door's relay path: long-lived connections
// from a workspace front, authenticated by a relay key the remote policy
// lists, that may open only the webproto.RelaySubsystem. remotessh hands it
// a connection once the key's authentication succeeded on the credential
// user; remoterelay owns what follows: its own connection slots (inside
// the door's MaxConnections, never the credential door's), the channels,
// the audit row and the sweep that closes a relay the policy dropped.
package remoterelay

import (
	"context"
	"log"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

const (
	// MaxRelayConns bounds relay connections host-wide; they count inside
	// the door's MaxConnections too.
	MaxRelayConns = 4
	// MaxConnsPerRelay bounds one relay key's connections.
	MaxConnsPerRelay = 2
	// MaxRelayChannels bounds one connection's concurrent channels.
	MaxRelayChannels = 16
	// RequestTimeout bounds a channel from its opening until its request
	// was read whole.
	RequestTimeout = 10 * time.Second
)

// The host's keepalive on relay connections; tests shorten it.
var (
	keepaliveEvery  = 30 * time.Second
	keepaliveMissed = 3
)

// The audit row's end reasons.
const (
	endClosed  = "closed"
	endRevoked = "revoked"
	endLimit   = "limit"
)

// RelayHandler answers one relay request; relay is the relay's name.
type RelayHandler interface {
	ServeRelay(ctx context.Context, relay string, req webproto.RelayRequest) webproto.RelayReply
}

// Audit records one row per relay connection: remotestate.Manager
// satisfies it.
type Audit interface {
	RelayStarted(c remoteschema.RelayConn) (int64, error)
	RelayEnded(id int64, reason string, channels int64) error
}

// Server is the relay path. Policy is the live remote policy; a relay key is
// one its Relays list. A nil Handler answers every request 503.
type Server struct {
	Policy  func() remotepolicy.Policy
	Handler RelayHandler
	Audit   Audit
	Now     func() time.Time

	mu    sync.Mutex
	conns map[*conn]struct{}
}

func (s *Server) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// Lookup names the relay whose key has this fingerprint in the live policy.
func (s *Server) Lookup(fingerprint string) (remotepolicy.Relay, bool) {
	if s.Policy == nil {
		return remotepolicy.Relay{}, false
	}
	return s.Policy().RelayByFingerprint(fingerprint)
}

// Serve serves one authenticated relay connection until it closes: it
// records the connection, refuses it ("limit") without a free relay slot,
// refuses every global request and every channel but a session channel
// carrying the relay subsystem. A connection whose row cannot be written is
// closed at once. It returns after every channel ended and the row was ended.
func (s *Server) Serve(ctx context.Context, sc *ssh.ServerConn, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request, relay remotepolicy.Relay, src netip.Addr) {
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	defer func() {
		_ = sc.Close()
		for nc := range chans {
			_ = nc.Reject(ssh.Prohibited, "closed")
		}
	}()
	row := remoteschema.RelayConn{Relay: relay.Name, Fingerprint: relay.Fingerprint, StartedAt: s.now().UTC()}
	if src.IsValid() {
		row.Source = src.String()
	}
	id, err := s.Audit.RelayStarted(row)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	x := &conn{s: s, sc: sc, relay: relay, row: row, ctx: ctx, cancel: cancel}
	if !s.admit(x) {
		s.ended(id, endLimit, 0)
		return
	}
	defer s.drop(x)
	x.serve(chans)
	s.ended(id, x.why(), x.channels())
}

// ended ends the connection's row; a failure is logged, the row stays open
// until the next start ends it "restart".
func (s *Server) ended(id int64, reason string, channels int64) {
	if s.Audit.RelayEnded(id, reason, channels) != nil {
		log.Printf("remote relay: connection end not recorded")
	}
}

// Sweep closes ("revoked") every relay connection whose relay the live
// policy no longer lists with the same key. It fails closed: a panic closes
// every relay connection.
func (s *Server) Sweep() {
	conns := s.snapshot()
	defer func() {
		if recover() != nil {
			for _, x := range conns {
				x.close(endRevoked)
			}
		}
	}()
	p := s.Policy()
	for _, x := range conns {
		if r, ok := p.RelayByFingerprint(x.relay.Fingerprint); !ok || r != x.relay {
			x.close(endRevoked)
		}
	}
}
