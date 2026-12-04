package webserver

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/user"
	"strconv"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webreach"
)

// bind is net.Listen; tests replace it to prove a refusal binds nothing.
var bind = net.Listen

// installed stands in for the Fresh payload checks Check runs: those are
// benchd's to make, which refuses to start without them; bench-web only
// needs the file's web rules, with their messages.
func installed() error { return nil }

// listen applies the activation rules (loopback may be plain HTTP, any other
// address needs web_tls_cert and web_tls_key or web_acme, never a wildcard),
// loads the TLS pair with TLS 1.2 as the minimum, or with web_acme sets up
// the certificate manager for web_public_url's host with its cache in
// acmeCache, and only then binds web_address: one listener, no other port.
func listen(s activation.Switches, acmeCache string) (net.Listener, *tls.Config, error) {
	if err := s.Check(installed, installed); err != nil {
		return nil, nil, err
	}
	if !s.Web {
		return nil, nil, ErrOff
	}
	var cfg *tls.Config
	if s.WebACME {
		host, _, _ := strings.Cut(strings.TrimPrefix(s.WebPublicURL, "https://"), ":")
		cfg, _ = webreach.ACME(host, s.WebACMEEmail, acmeCache)
	}
	if s.WebTLSCert != "" {
		pair, err := tls.LoadX509KeyPair(s.WebTLSCert, s.WebTLSKey)
		if err != nil {
			return nil, nil, fmt.Errorf("web_tls_cert and web_tls_key: %w", err)
		}
		cfg = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	}
	ln, err := bindAddr(s.WebAddress)
	if err != nil {
		return nil, nil, fmt.Errorf("web_address: %w", err)
	}
	return ln, cfg, nil
}

// bindAddr binds one address, one family: a mapped IPv4 address binds as IPv4.
func bindAddr(a netip.AddrPort) (net.Listener, error) {
	addr := netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
	network := "tcp4"
	if addr.Addr().Is6() {
		network = "tcp6"
	}
	return bind(network, addr.String())
}

// bindLoopback is a workspace front's listener: plain HTTP on loopback
// only, behind its tunnel or proxy (the workspace config's listen).
func bindLoopback(a netip.AddrPort) (net.Listener, error) {
	if !a.IsValid() || !a.Addr().Unmap().IsLoopback() {
		return nil, errors.New("workspace listen must be a loopback ip:port")
	}
	ln, err := bindAddr(a)
	if err != nil {
		return nil, fmt.Errorf("workspace listen: %w", err)
	}
	return ln, nil
}

// ServiceUser is benchd's account, which bench-web must never run as.
const ServiceUser = "superbench"

// RefuseUser refuses a uid or euid that is root or the service user's,
// found by name with lookup (user.Lookup). When no such user exists only
// root is refused; any other lookup failure refuses.
func RefuseUser(uid, euid int, lookup func(string) (*user.User, error)) error {
	if uid == 0 || euid == 0 {
		return errors.New("bench-web refuses to run as root")
	}
	u, err := lookup(ServiceUser)
	var unknown user.UnknownUserError
	switch {
	case errors.As(err, &unknown):
		return nil
	case err != nil:
		return fmt.Errorf("bench-web: looking up the %s user: %w", ServiceUser, err)
	}
	service, err := strconv.Atoi(u.Uid)
	if err != nil {
		return fmt.Errorf("bench-web: the %s user has uid %q", ServiceUser, u.Uid)
	}
	if uid == service || euid == service {
		return fmt.Errorf("bench-web refuses to run as the %s user", ServiceUser)
	}
	return nil
}
