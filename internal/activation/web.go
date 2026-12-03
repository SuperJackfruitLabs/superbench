package activation

import "net/netip"

// cgnat is the shared address space of carrier-grade NAT and tailnets.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// privateAddress reports an address that is not publicly routable: private
// (RFC 1918, unique local), link-local or tailnet space.
func privateAddress(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLinkLocalUnicast() || cgnat.Contains(a)
}

// checkWeb is the web switch's rules (see Check).
func (s Switches) checkWeb() error {
	addr := s.WebAddress
	switch {
	case s.Web && !s.RemoteAccess:
		return refuse("web requires remote_access")
	case s.Web && !s.RemoteWatchers:
		return refuse("web requires remote_watchers")
	case s.Web && !s.RemoteKeys && !s.RemoteOIDC:
		return refuse("web requires remote_keys or remote_oidc")
	case s.Web && !addr.IsValid():
		return refuse("web requires web_address")
	case !s.Web && (addr.IsValid() || s.WebTLSCert != "" || s.WebTLSKey != ""):
		if addr.IsValid() {
			return refuse("web_address requires web")
		}
		return refuse("web_tls_cert and web_tls_key require web")
	case addr.Addr().Unmap().IsUnspecified():
		return refuse("web_address must not be a wildcard")
	case sameListener(addr, s.RemoteFleetAddress):
		return refuse("web_address must differ from remote_fleet_address")
	case sameListener(addr, s.RemotePublicAddress):
		return refuse("web_address must differ from remote_public_address")
	case (s.WebTLSCert == "") != (s.WebTLSKey == ""):
		return refuse("web_tls_cert and web_tls_key go together")
	case addr.IsValid() && !addr.Addr().Unmap().IsLoopback() && (s.WebTLSCert == "" || s.WebTLSKey == ""):
		return refuse("web_address off loopback requires web_tls_cert and web_tls_key")
	case addr.IsValid() && !addr.Addr().Unmap().IsLoopback() && !privateAddress(addr.Addr()) && !s.RemotePublic:
		return refuse("a public web_address requires remote_access_public")
	}
	return nil
}

func sameListener(a, b netip.AddrPort) bool {
	return a.IsValid() && b.IsValid() && a.Addr().Unmap() == b.Addr().Unmap() && a.Port() == b.Port()
}
