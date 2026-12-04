package remotessh

import (
	"context"
	"net"
	"net/netip"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// Relay is the door's relay path: remoterelay.Server satisfies it. Lookup
// names the relay a plain key belongs to in the live policy; Serve serves a
// connection that authenticated with one until it ends, long-lived, in
// slots of its own; Sweep closes relay connections whose key is gone. With
// Relay nil a relay key is any other key: refused, or with OIDC on admitted
// as an unlisted key, which never reaches the relay path.
type Relay interface {
	Lookup(fingerprint string) (remotepolicy.Relay, bool)
	Serve(ctx context.Context, sc *ssh.ServerConn, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request, relay remotepolicy.Relay, src netip.Addr)
	Sweep()
}

type relayIdentityKey struct{}

// relayKey authenticates a relay key on the credential user, or reports
// that the key is no relay's. The public listener never takes one, whatever
// its Relay holds.
func (c Config) relayKey(fingerprint string) (*ssh.Permissions, bool) {
	if c.Relay == nil || c.Public {
		return nil, false
	}
	r, ok := c.Relay.Lookup(fingerprint)
	if !ok {
		return nil, false
	}
	return &ssh.Permissions{ExtraData: map[any]any{relayIdentityKey{}: r}}, true
}

// relayListed looks a relay up again once its key was proved: a reload may
// have removed or changed it.
func (c Config) relayListed(p *ssh.Permissions) (bool, bool) {
	r, ok := p.ExtraData[relayIdentityKey{}].(remotepolicy.Relay)
	if !ok {
		return false, false
	}
	now, listed := c.Relay.Lookup(r.Fingerprint)
	return true, listed && now == r
}

// serveRelay hands a relay connection to the relay path, with its source
// address when it came over TCP/IP.
func (c Config) serveRelay(ctx context.Context, nc net.Conn, sc *ssh.ServerConn, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request) bool {
	r, ok := sc.Permissions.ExtraData[relayIdentityKey{}].(remotepolicy.Relay)
	if !ok {
		return false
	}
	var src netip.Addr
	if tcp, ok := nc.RemoteAddr().(*net.TCPAddr); ok {
		src = tcp.AddrPort().Addr().Unmap()
	}
	c.Relay.Serve(ctx, sc, chans, reqs, r, src)
	return true
}
