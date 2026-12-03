// Package webreach is how browsers beyond a tailnet reach bench-web: the
// certificate it obtains for its public hostname (ACME, TLS-ALPN-01 only) and
// the viewer's address behind a loopback reverse proxy or tunnel.
package webreach

import (
	"crypto/tls"
	"net/http"
	"net/netip"
	"strings"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// CacheDir holds the ACME account key and certificates. The unit's
// StateDirectory creates /var/lib/superbench-web 0700 for superbench-web;
// autocert creates this directory 0700 inside it.
const CacheDir = "/var/lib/superbench-web/acme"

// ACME is a certificate manager for host alone and the TLS configuration
// that serves it: TLS 1.2 at least, HTTP/1.1, and the acme-tls/1 protocol for
// the TLS-ALPN-01 challenge on the same listener. There is no HTTP-01
// handler: nothing listens on port 80. A ClientHello for any other name is
// refused before any call to the ACME directory.
func ACME(host, email, cache string) (*tls.Config, *autocert.Manager) {
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(host),
		Cache:      autocert.DirCache(cache),
		Email:      email,
	}
	return &tls.Config{GetCertificate: m.GetCertificate, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1", acme.ALPNProto}}, m
}

// Source is the viewer's address for r, unmapped and without a zone.
// Without proxy it is the connection's peer. With proxy (bench-web on
// loopback behind a reverse proxy or tunnel) and a loopback peer, it is the
// right-most X-Forwarded-For entry, the one the proxy itself appended:
// anything to its left came from the browser and is never read. A loopback
// peer in proxy mode without a usable entry has no source. A peer that is
// not loopback is never a proxy: its X-Forwarded-For is ignored. Nothing
// else in the request (Forwarded, X-Real-IP, Host) is read.
func Source(r *http.Request, proxy bool) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	peer := ap.Addr().Unmap().WithZone("")
	if !proxy || !peer.IsLoopback() {
		return peer, true
	}
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return netip.Addr{}, false
	}
	last := values[len(values)-1]
	last = strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])
	a, err := netip.ParseAddr(last)
	if err != nil || a.Zone() != "" || a.Unmap().IsUnspecified() {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}
