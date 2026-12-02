package remotessh

import (
	"encoding/json"
	"log"
	"net"
	"net/netip"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// The public listener's sub-caps. They sit inside MaxConnections,
// MaxUnauthenticated and MaxCredentialConns, so a flood on the public
// listener, authenticated or not, always leaves the fleet listener room.
const (
	PublicMaxConnections              = 32
	PublicMaxUnauthenticated          = 8
	PublicMaxUnauthenticatedPerSource = 2
	PublicMaxCredentialConns          = 4
	PublicMaxCredentialConnsPerSource = 1
)

// fullLogEvery spaces the source-table-full log line.
const fullLogEvery = time.Minute

// source is where a connection came from. On the fleet listener it is the
// zero source: no table, no sub-caps.
type source struct {
	public bool
	addr   netip.Addr
	key    remotelimit.Key
}

// gate decides an accepted connection before any SSH byte is sent. On the
// public listener it refuses an address that is not TCP/IP and a source the
// table refuses (blocked, or new while every tracked source is blocked).
func (c Config) gate(nc net.Conn) (source, bool) {
	if !c.Public {
		return source{}, true
	}
	tcp, ok := nc.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return source{}, false
	}
	a := tcp.AddrPort().Addr().Unmap()
	if !a.IsValid() {
		return source{}, false
	}
	if !c.Sources.Allow(a) {
		if c.Sources.Full() {
			c.Registry.tableFull(c.now())
		}
		return source{}, false
	}
	return source{public: true, addr: a, key: remotelimit.SourceKey(a)}, true
}

// fail counts one failed authentication against a public source. Only the
// failure that starts a block is logged, by its key, never the raw address.
func (c Config) fail(src source) {
	if src.public && c.Sources.Fail(src.addr) {
		log.Printf("remote public: blocked %s for %dm after %d failed authentications",
			src.key, remotelimit.BlockFor/time.Minute, remotelimit.MaxFailures)
	}
}

// countedRefusal reports whether a door reply is a refusal that counts as a
// failed authentication: any reply but ok to an unlisted key, which proved
// nothing; otherwise a malformed request, OIDC off, or a token not accepted.
// A listed key's other refusals (forbidden, conflict, unavailable) do not.
func countedRefusal(reply []byte, unlisted bool) bool {
	var r remoteproto.Response
	if json.Unmarshal(reply, &r) != nil || r.OK || r.Error == nil {
		return unlisted && !r.OK
	}
	if unlisted {
		return true
	}
	switch r.Error.Code {
	case "invalid_request", "oidc_off", "invalid_token":
		return true
	}
	return false
}
