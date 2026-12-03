package activation

import (
	"net/netip"
	"strconv"
	"strings"
)

// cgnat is the shared address space of carrier-grade NAT and tailnets.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// PrivateAddress reports an address that is not publicly routable: private
// (RFC 1918, unique local), link-local or tailnet space. Loopback is not
// included; callers that admit it say so.
func PrivateAddress(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLinkLocalUnicast() || cgnat.Contains(a)
}

// checkWeb is the web switch's rules (see Check).
func (s Switches) checkWeb() error {
	addr := s.WebAddress
	loopback := addr.Addr().Unmap().IsLoopback()
	switch {
	case s.WebRelay && !s.RemoteAccess:
		return refuse("web_relay requires remote_access")
	case s.WebRelay && !s.RemoteWatchers:
		return refuse("web_relay requires remote_watchers")
	case s.WebRelay && !s.RemoteKeys:
		return refuse("web_relay requires remote_keys")
	case s.WebRelay && !s.RemoteOIDC:
		return refuse("web_relay requires remote_oidc")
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
	case !s.Web && s.WebPublicURL != "":
		return refuse("web_public_url requires web")
	case !s.Web && s.WebACME:
		return refuse("web_acme requires web")
	case s.WebACMEEmail != "" && !s.WebACME:
		return refuse("web_acme_email requires web_acme")
	case addr.Addr().Unmap().IsUnspecified():
		return refuse("web_address must not be a wildcard")
	case sameListener(addr, s.RemoteFleetAddress):
		return refuse("web_address must differ from remote_fleet_address")
	case sameListener(addr, s.RemotePublicAddress):
		return refuse("web_address must differ from remote_public_address")
	case (s.WebTLSCert == "") != (s.WebTLSKey == ""):
		return refuse("web_tls_cert and web_tls_key go together")
	case s.WebACME && s.WebPublicURL == "":
		return refuse("web_acme requires web_public_url")
	case s.WebACME && s.WebTLSCert != "":
		return refuse("web_acme forbids web_tls_cert and web_tls_key")
	case s.WebACME && loopback:
		return refuse("web_acme requires web_address off loopback")
	case s.WebACME && addr.Port() != 443:
		return refuse("web_acme requires web_address on port 443")
	case addr.IsValid() && !loopback && !s.WebACME && s.WebTLSCert == "":
		return refuse("web_address off loopback requires web_tls_cert and web_tls_key")
	case addr.IsValid() && !loopback && s.WebPublicURL == "":
		return refuse("web_address off loopback requires web_public_url")
	case addr.IsValid() && !loopback && !PrivateAddress(addr.Addr()) && !s.RemotePublic:
		return refuse("a public web_address requires remote_access_public")
	}
	return nil
}

func sameListener(a, b netip.AddrPort) bool {
	return a.IsValid() && b.IsValid() && a.Addr().Unmap() == b.Addr().Unmap() && a.Port() == b.Port()
}

// publicURL accepts https://<hostname> or https://<hostname>:<port>: a
// lower-case DNS name of at least two labels whose last is not numeric (so
// never an IP literal), a decimal port 1 to 65535 without a leading zero,
// and no path, query, fragment or userinfo. It returns the URL with ":443"
// dropped, as browsers write the origin.
func publicURL(text string, ok bool) (string, bool) {
	rest, found := strings.CutPrefix(text, "https://")
	if !ok || !found {
		return "", false
	}
	host, port, hasPort := strings.Cut(rest, ":")
	if !hostname(host) {
		return "", false
	}
	if !hasPort {
		return text, true
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || port[0] == '0' {
		return "", false
	}
	if n == 443 {
		return "https://" + host, true
	}
	return text, true
}

// hostname is a lower-case DNS name: at most 253 bytes, at least two labels
// of 1 to 63 bytes from a-z, 0-9 and '-' (not at either end), the last one
// not all digits. remoteproto.ValidWebLoginURL holds links to the same rule.
func hostname(h string) bool {
	labels := strings.Split(h, ".")
	if len(h) > 253 || len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			if c := l[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	_, err := strconv.ParseUint(labels[len(labels)-1], 10, 64)
	return err != nil
}

// plainEmail is a bare address (no display name or comment): at most 254
// bytes of printable ASCII without spaces, quotes or brackets, one '@' with a
// local part of at most 64 bytes before it and a dotted domain after it.
func plainEmail(e string) bool {
	local, domain, ok := strings.Cut(e, "@")
	if !ok || len(e) > 254 || local == "" || len(local) > 64 || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return false
	}
	for i := 0; i < len(e); i++ {
		if c := e[i]; c <= 0x20 || c >= 0x7f || strings.IndexByte(`"(),:;<>[\]`, c) >= 0 {
			return false
		}
	}
	return strings.Count(e, "@") == 1
}

// ValidPublicURL is web_public_url's rule for other readers of the same kind
// of value: it returns the URL as browsers write the origin.
func ValidPublicURL(text string) (string, bool) { return publicURL(text, true) }
