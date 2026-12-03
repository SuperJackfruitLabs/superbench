package webreach

import (
	"context"
	"crypto/tls"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"testing"

	"golang.org/x/crypto/acme/autocert"
)

func TestACMEManagerConfig(t *testing.T) {
	dir := t.TempDir() + "/acme"
	cfg, m := ACME("b1.hosts.example.dev", "ops@example.org", dir)
	if m.Cache != autocert.DirCache(dir) || m.Email != "ops@example.org" || m.Prompt == nil || !m.Prompt("https://tos.example/") {
		t.Fatalf("manager: cache %v email %q", m.Cache, m.Email)
	}
	if CacheDir != "/var/lib/superbench-web/acme" {
		t.Fatal("cache dir", CacheDir)
	}
	ctx := context.Background()
	if err := m.HostPolicy(ctx, "b1.hosts.example.dev"); err != nil {
		t.Fatal("own name refused:", err)
	}
	for _, other := range []string{"evil.example", "b2.hosts.example.dev", "hosts.example.dev", "x.b1.hosts.example.dev"} {
		if err := m.HostPolicy(ctx, other); err == nil {
			t.Errorf("host policy admits %s", other)
		}
		// A ClientHello for another name is refused before any ACME call:
		// nothing is created in the cache (no account key, no order).
		if c, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: other}); err == nil || c != nil {
			t.Errorf("certificate for %s", other)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("cache written for a refused name: %v", entries)
	}
	// TLS-ALPN-01 only, on the serving listener; no h2, TLS 1.2 at least.
	if cfg.MinVersion != tls.VersionTLS12 || !slices.Equal(cfg.NextProtos, []string{"http/1.1", "acme-tls/1"}) || cfg.GetCertificate == nil || len(cfg.Certificates) != 0 {
		t.Fatalf("tls config: min %x protos %v", cfg.MinVersion, cfg.NextProtos)
	}
}

func TestForwardedForOnlyFromLoopbackPeer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remote string
		xff    []string
		proxy  bool
		want   string // "" is no source
	}{
		{"direct ignores the header", "203.0.113.9:4000", []string{"10.0.0.1"}, false, "203.0.113.9"},
		{"direct loopback ignores the header", "127.0.0.1:4000", []string{"198.51.100.4"}, false, "127.0.0.1"},
		{"proxy mode, peer not loopback: header ignored", "100.64.0.20:4000", []string{"10.0.0.1"}, true, "100.64.0.20"},
		{"proxy mode, loopback peer: the entry", "127.0.0.1:4000", []string{"198.51.100.4"}, true, "198.51.100.4"},
		{"proxy mode, v6 loopback peer", "[::1]:4000", []string{"2001:db8::4"}, true, "2001:db8::4"},
		{"right-most of a list", "127.0.0.1:4000", []string{"10.0.0.1, 100.64.0.1 ,198.51.100.4"}, true, "198.51.100.4"},
		{"right-most of several lines", "127.0.0.1:4000", []string{"10.0.0.1", "192.168.1.1, 198.51.100.4"}, true, "198.51.100.4"},
		{"forged private entry on the left loses", "127.0.0.1:4000", []string{"127.0.0.1, 10.0.0.1", "203.0.113.50"}, true, "203.0.113.50"},
		{"mapped entry unmapped", "127.0.0.1:4000", []string{"::ffff:198.51.100.4"}, true, "198.51.100.4"},
		{"mapped loopback peer", "[::ffff:127.0.0.1]:4000", []string{"198.51.100.4"}, true, "198.51.100.4"},
		{"proxy mode without the header", "127.0.0.1:4000", nil, true, ""},
		{"empty right-most entry", "127.0.0.1:4000", []string{"10.0.0.1, "}, true, ""},
		{"right-most not an address", "127.0.0.1:4000", []string{"10.0.0.1, unknown"}, true, ""},
		{"right-most with a port", "127.0.0.1:4000", []string{"198.51.100.4:5555"}, true, ""},
		{"right-most with a zone", "127.0.0.1:4000", []string{"fe80::1%eth0"}, true, ""},
		{"right-most unspecified", "127.0.0.1:4000", []string{"0.0.0.0"}, true, ""},
		{"no peer address", "pipe", []string{"198.51.100.4"}, true, ""},
		{"peer zone dropped", "[fe80::1%eth0]:4000", nil, false, "fe80::1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		for _, v := range tc.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		// Never read: other forwarding claims.
		r.Header.Set("Forwarded", "for=10.9.9.9")
		r.Header.Set("X-Real-IP", "10.9.9.9")
		got, ok := Source(r, tc.proxy)
		switch {
		case tc.want == "" && ok:
			t.Errorf("%s: source %s, want none", tc.name, got)
		case tc.want != "" && (!ok || got != netip.MustParseAddr(tc.want)):
			t.Errorf("%s: %s %t, want %s", tc.name, got, ok, tc.want)
		}
	}
}
