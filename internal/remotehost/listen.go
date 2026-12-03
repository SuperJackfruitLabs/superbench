package remotehost

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

// ErrWildcard is a fleet or public address that would listen on every
// interface. Activation refuses it first; the listener refuses it again.
var ErrWildcard = errors.New("remote access listens only on one exact address, never a wildcard or zoned address")

// ListenOn binds exactly addr, the fleet or the public address. Where the
// kernel allows it (Linux: IP_FREEBIND, IPV6_FREEBIND) the bind succeeds
// before any interface carries the address, so benchd can start before the
// network brings it up and accepts connections from the moment it does. Freebind changes only when the
// address must exist: the listener is still bound to that one address, and
// any other bind error, such as an address already in use, is returned.
func ListenOn(ctx context.Context, addr netip.AddrPort) (net.Listener, error) {
	if !addr.IsValid() || addr.Addr().Unmap().IsUnspecified() || addr.Addr().Zone() != "" {
		return nil, ErrWildcard
	}
	lc := net.ListenConfig{Control: freebind}
	return lc.Listen(ctx, "tcp", addr.String())
}
