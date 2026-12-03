package webapi

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

func keyGrant(mode string) remotegrant.Grant {
	return remotegrant.Grant{ID: "g-" + mode, Principal: "bob", Scope: "label:board=a", Mode: mode, CreatedBy: remotegrant.KeyListCreator("bob")}
}

func TestWebLoginURLScheme(t *testing.T) {
	for _, c := range []struct {
		addr   string
		tls    bool
		prefix string
	}{
		{"127.0.0.1:8080", false, "http://127.0.0.1:8080/key-login#"},
		{"[::1]:8080", false, "http://[::1]:8080/key-login#"},
		{"127.0.0.1:8443", true, "https://127.0.0.1:8443/key-login#"},
		{"100.64.0.9:8443", true, "https://100.64.0.9:8443/key-login#"},
		{"[fd00::9]:443", true, "https://[fd00::9]:443/key-login#"},
		{"[::ffff:127.0.0.1]:8080", false, "http://127.0.0.1:8080/key-login#"},
		{"[::ffff:100.64.0.9]:8443", true, "https://100.64.0.9:8443/key-login#"},
	} {
		h := New(Config{Address: netip.MustParseAddrPort(c.addr), TLS: c.tls})
		u, err := h.WebLogin("bob", []remotegrant.Grant{keyGrant("read")})
		if err != nil || !strings.HasPrefix(u, c.prefix) || len(strings.TrimPrefix(u, c.prefix)) != 43 || !remoteproto.ValidWebLoginURL(u) {
			t.Errorf("%s tls=%t: %q %v", c.addr, c.tls, u, err)
		}
	}
	if _, err := New(Config{}).WebLogin("bob", []remotegrant.Grant{keyGrant("read")}); err == nil {
		t.Error("minted without a web address")
	}
	// With web_public_url the link names it, whatever the listener's address.
	for _, c := range []struct{ addr, public string }{
		{"203.0.113.5:443", "https://b1.hosts.example.dev"},
		{"127.0.0.1:8080", "https://bench.example.org:8443"},
	} {
		h := New(Config{Address: netip.MustParseAddrPort(c.addr), PublicURL: c.public})
		u, err := h.WebLogin("bob", []remotegrant.Grant{keyGrant("read")})
		if err != nil || !strings.HasPrefix(u, c.public+"/key-login#") || len(strings.TrimPrefix(u, c.public+"/key-login#")) != 43 || !remoteproto.ValidWebLoginURL(u) {
			t.Errorf("%s: %q %v", c.public, u, err)
		}
	}
}

func TestWebLoginCodeCarriesReadGrantsOnly(t *testing.T) {
	h := New(Config{Address: netip.MustParseAddrPort("127.0.0.1:8080")})
	u, err := h.WebLogin("bob", []remotegrant.Grant{keyGrant("write"), keyGrant("read")})
	if err != nil {
		t.Fatal(err)
	}
	_, code, _ := strings.Cut(u, "#")
	principal, grants, ok := h.sessions.RedeemKeyCode(code)
	if !ok || principal != "bob" || len(grants) != 1 || grants[0].Mode != remotegrant.ModeRead {
		t.Fatal("redeemed", principal, grants, ok)
	}
	if _, _, ok := h.sessions.RedeemKeyCode(code); ok {
		t.Fatal("code redeemed twice")
	}
	if _, err := h.WebLogin("bob", []remotegrant.Grant{keyGrant("write")}); err == nil {
		t.Fatal("minted a code without a read grant")
	}
}

func TestWebLoginLimitedPerPrincipal(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	h := New(Config{Address: netip.MustParseAddrPort("127.0.0.1:8080"), Now: func() time.Time { return now }})
	read := []remotegrant.Grant{keyGrant("read")}
	for i := range 10 {
		if _, err := h.WebLogin("bob", read); err != nil {
			t.Fatal(i, err)
		}
		now = now.Add(time.Second)
	}
	if _, err := h.WebLogin("bob", read); !errors.Is(err, remoteproto.ErrWebLoginLimited) {
		t.Fatal("eleventh code in a minute", err)
	}
	// Another principal has its own allowance.
	if _, err := h.WebLogin("carol", read); err != nil {
		t.Fatal("carol", err)
	}
	// A minute after the first code, one more is allowed, and only one.
	now = now.Add(time.Minute - 10*time.Second)
	if _, err := h.WebLogin("bob", read); err != nil {
		t.Fatal("after a minute", err)
	}
	if _, err := h.WebLogin("bob", read); !errors.Is(err, remoteproto.ErrWebLoginLimited) {
		t.Fatal("window not sliding", err)
	}
}
