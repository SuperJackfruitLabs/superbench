package activation

import (
	"net/netip"
	"strings"
	"testing"
)

// webBase is a valid web setup on a loopback address.
func webBase() Switches {
	return Switches{FreshPayload: true, Cancellation: true, RemoteAccess: true, RemoteFleetAddress: netip.MustParseAddrPort("100.64.0.7:2222"),
		RemoteWatchers: true, RemoteKeys: true, Web: true, WebAddress: netip.MustParseAddrPort("127.0.0.1:8443")}
}

func TestWebActivationRules(t *testing.T) {
	// tls is an off-loopback setup with its own files and its public URL.
	tls := func(s *Switches) {
		s.WebTLSCert, s.WebTLSKey = "/etc/superbench/web.crt", "/etc/superbench/web.key"
		s.WebPublicURL = "https://bench.example.org"
	}
	addr := func(a string) func(*Switches) {
		return func(s *Switches) { s.WebAddress = netip.MustParseAddrPort(a) }
	}
	acme := func(s *Switches) {
		addr("203.0.113.5:443")(s)
		s.WebPublicURL, s.WebACME, s.WebACMEEmail = "https://bench.example.org", true, "ops@example.org"
		s.RemotePublic, s.RemotePublicAddress = true, netip.MustParseAddrPort("203.0.113.5:2222")
	}
	cases := []struct {
		name string
		edit func(*Switches)
		want string
	}{
		{"valid loopback", nil, ""},
		{"valid loopback with tls", tls, ""},
		{"oidc instead of keys", func(s *Switches) { s.RemoteKeys, s.RemoteOIDC = false, true }, ""},
		{"valid tailnet", func(s *Switches) { tls(s); addr("100.64.0.9:8443")(s) }, ""},
		{"valid rfc1918", func(s *Switches) { tls(s); addr("10.0.0.5:8443")(s) }, ""},
		{"valid ula", func(s *Switches) { tls(s); addr("[fd00::5]:8443")(s) }, ""},
		{"valid public with public listener", func(s *Switches) {
			tls(s)
			addr("203.0.113.5:8443")(s)
			s.RemotePublic, s.RemotePublicAddress = true, netip.MustParseAddrPort("203.0.113.5:2222")
		}, ""},
		{"no remote_access", func(s *Switches) {
			s.RemoteAccess, s.RemoteWatchers, s.RemoteKeys = false, false, false
			s.RemoteFleetAddress = netip.AddrPort{}
		}, "web requires remote_access"},
		{"no watchers", func(s *Switches) { s.RemoteWatchers = false }, "web requires remote_watchers"},
		{"no sign-in", func(s *Switches) { s.RemoteKeys = false }, "web requires remote_keys or remote_oidc"},
		{"no address", func(s *Switches) { s.WebAddress = netip.AddrPort{} }, "web requires web_address"},
		{"address without web", func(s *Switches) { s.Web = false }, "web_address requires web"},
		{"valid link-local v4", func(s *Switches) { tls(s); addr("169.254.1.5:8443")(s) }, ""},
		{"valid link-local v6", func(s *Switches) { tls(s); addr("[fe80::5]:8443")(s) }, ""},
		{"valid mapped private", func(s *Switches) { tls(s); addr("[::ffff:10.0.0.5]:8443")(s) }, ""},
		{"valid mapped loopback", addr("[::ffff:127.0.0.1]:8443"), ""},
		{"mapped public needs public listener", func(s *Switches) { tls(s); addr("[::ffff:203.0.113.5]:8443")(s) }, "a public web_address requires remote_access_public"},
		{"same as fleet", addr("100.64.0.7:2222"), "web_address must differ from remote_fleet_address"},
		{"same as fleet mapped", func(s *Switches) { tls(s); addr("[::ffff:100.64.0.7]:2222")(s) }, "web_address must differ from remote_fleet_address"},
		{"same as public", func(s *Switches) {
			tls(s)
			addr("203.0.113.5:2222")(s)
			s.RemotePublic, s.RemotePublicAddress = true, netip.MustParseAddrPort("203.0.113.5:2222")
		}, "web_address must differ from remote_public_address"},
		{"wildcard", addr("0.0.0.0:8443"), "web_address must not be a wildcard"},
		{"wildcard v6", addr("[::]:8443"), "web_address must not be a wildcard"},
		{"wildcard mapped", addr("[::ffff:0.0.0.0]:8443"), "web_address must not be a wildcard"},
		{"off loopback no tls", addr("100.64.0.9:8443"), "web_address off loopback requires web_tls_cert and web_tls_key"},
		{"off loopback only cert", func(s *Switches) { addr("100.64.0.9:8443")(s); s.WebTLSCert = "/etc/c.crt" }, "web_tls_cert and web_tls_key go together"},
		{"public without public listener", func(s *Switches) { tls(s); addr("203.0.113.5:8443")(s) }, "a public web_address requires remote_access_public"},
		{"tls without web", func(s *Switches) { tls(s); s.Web, s.WebAddress, s.WebPublicURL = false, netip.AddrPort{}, "" }, "web_tls_cert and web_tls_key require web"},
		{"off loopback without public url", func(s *Switches) { tls(s); addr("100.64.0.9:8443")(s); s.WebPublicURL = "" }, "web_address off loopback requires web_public_url"},
		{"proxy mode", func(s *Switches) { s.WebPublicURL = "https://bench.example.org" }, ""},
		{"public url without web", func(s *Switches) {
			s.Web, s.WebAddress, s.WebPublicURL = false, netip.AddrPort{}, "https://bench.example.org"
		}, "web_public_url requires web"},
		{"valid acme", acme, ""},
		{"valid acme on a forwarded private address", func(s *Switches) { acme(s); addr("10.0.0.5:443")(s) }, ""},
		{"acme without web", func(s *Switches) { s.Web, s.WebAddress, s.WebACME = false, netip.AddrPort{}, true }, "web_acme requires web"},
		{"acme email without acme", func(s *Switches) { tls(s); addr("10.0.0.5:8443")(s); s.WebACMEEmail = "ops@example.org" }, "web_acme_email requires web_acme"},
		{"acme without public url", func(s *Switches) { acme(s); s.WebPublicURL = "" }, "web_acme requires web_public_url"},
		{"acme with tls files", func(s *Switches) { acme(s); s.WebTLSCert, s.WebTLSKey = "/etc/c.crt", "/etc/c.k" }, "web_acme forbids web_tls_cert and web_tls_key"},
		{"acme on loopback", func(s *Switches) { acme(s); addr("127.0.0.1:443")(s) }, "web_acme requires web_address off loopback"},
		{"acme not on 443", func(s *Switches) { acme(s); addr("203.0.113.5:8443")(s) }, "web_acme requires web_address on port 443"},
		{"acme public without public listener", func(s *Switches) { acme(s); s.RemotePublic, s.RemotePublicAddress = false, netip.AddrPort{} }, "a public web_address requires remote_access_public"},
	}
	for _, tc := range cases {
		s := webBase()
		if tc.edit != nil {
			tc.edit(&s)
		}
		err := s.Check(okCheck, okCheck)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.HasSuffix(err.Error(), ": "+tc.want)):
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestWebActivationParses(t *testing.T) {
	head := remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222","remote_watchers":true,"remote_keys":true`
	s, err := Parse([]byte(head + `,"web":true,"web_address":"100.64.0.7:8443","web_tls_cert":"/etc/superbench/w.crt","web_tls_key":"/etc/superbench/w.key","web_public_url":"https://b1.hosts.example.dev:8443"}`))
	if err != nil || !s.Web || s.WebAddress != netip.MustParseAddrPort("100.64.0.7:8443") || s.WebTLSCert != "/etc/superbench/w.crt" || s.WebTLSKey != "/etc/superbench/w.key" || s.WebPublicURL != "https://b1.hosts.example.dev:8443" || !s.Any() {
		t.Fatal(s, err)
	}
	if err := s.Check(okCheck, okCheck); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(s.String(), " web=true web_address=100.64.0.7:8443 web_tls_cert=/etc/superbench/w.crt web_tls_key=/etc/superbench/w.key web_public_url=https://b1.hosts.example.dev:8443 web_acme=false web_acme_email=-") {
		t.Fatal(s.String())
	}
	if only, err := Parse([]byte(`{"version":"superbench.activation.v1","web":true}`)); err != nil || !only.Any() {
		t.Fatal(only, err)
	}
	for _, field := range []string{`"web":"yes"`, `"web":null`, `"web_address":"host:8443"`, `"web_address":"127.0.0.1:0"`, `"web_address":"127.0.0.1"`,
		`"web_address":8443`, `"web_address":"[fe80::1%eth0]:80"`, `"web_tls_cert":"rel/c.crt"`, `"web_tls_cert":"/a/../b"`, `"web_tls_key":"/a//b"`,
		`"web_tls_key":""`, `"web_tls_cert":"/a/"`, `"web_tls_key":7`, `"web":true,"web":true`, `"web_address":"127.0.0.1:1","web_address":"127.0.0.1:1"`} {
		if _, err := Parse([]byte(head + "," + field + "}")); err == nil {
			t.Errorf("%s accepted", field)
		}
	}
	// A wildcard parses (so Check gives the exact refusal) and is refused there.
	w, err := Parse([]byte(head + `,"web":true,"web_address":"0.0.0.0:8443"}`))
	if err != nil || w.Check(okCheck, okCheck) == nil {
		t.Fatal("wildcard", w, err)
	}
}

func TestWebPublicURLAndACMEParse(t *testing.T) {
	head := remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222","remote_watchers":true,"remote_keys":true,"remote_access_public":true,"remote_public_address":"203.0.113.5:2222"`
	s, err := Parse([]byte(head + `,"web":true,"web_address":"203.0.113.5:443","web_public_url":"https://b1.hosts.example.dev:443","web_acme":true,"web_acme_email":"ops@example.org"}`))
	if err != nil || !s.WebACME || s.WebACMEEmail != "ops@example.org" || s.Check(okCheck, okCheck) != nil {
		t.Fatal(s, err)
	}
	// ":443" is the default port: the origin browsers send has none.
	if s.WebPublicURL != "https://b1.hosts.example.dev" || !strings.HasSuffix(s.String(), " web_public_url=https://b1.hosts.example.dev web_acme=true web_acme_email=ops@example.org") {
		t.Fatal(s.WebPublicURL, s.String())
	}
	for _, good := range []string{"https://bench.example.org", "https://a-1.b2.example.org:8443", "https://x.y:1", "https://x.y:65535"} {
		if s, err := Parse([]byte(head + `,"web_public_url":"` + good + `"}`)); err != nil || s.WebPublicURL != good {
			t.Errorf("%s: %q %v", good, s.WebPublicURL, err)
		}
	}
	for _, bad := range []string{`"http://bench.example.org"`, `"https://Bench.example.org"`, `"https://bench.example.org/"`, `"https://bench.example.org/x"`,
		`"https://bench.example.org?x=1"`, `"https://bench.example.org#f"`, `"https://u@bench.example.org"`, `"https://203.0.113.5"`, `"https://[::1]:443"`,
		`"https://localhost"`, `"https://bench.example.org:0"`, `"https://bench.example.org:080"`, `"https://bench.example.org:65536"`, `"https://bench.example.org:"`,
		`"https://-a.example.org"`, `"https://a-.example.org"`, `"https://a..example.org"`, `"https://bench.example.org."`, `"https://bench_1.example.org"`,
		`"https://bench.example.org:443:1"`, `"https://` + strings.Repeat("a", 64) + `.org"`, `""`, `7`, `null`, `true`} {
		if _, err := Parse([]byte(head + `,"web_public_url":` + bad + `}`)); err == nil || !strings.HasSuffix(err.Error(), ": web_public_url must be https://<hostname>") {
			t.Errorf("web_public_url %s: %v", bad, err)
		}
	}
	for _, bad := range []string{`"ops"`, `"ops@example"`, `"@example.org"`, `"ops@@example.org"`, `"Ops <ops@example.org>"`, `"ops @example.org"`, `"ops@example.org."`,
		`"` + strings.Repeat("a", 65) + `@example.org"`, `"a@` + strings.Repeat("b", 250) + `.org"`, `""`, `false`} {
		if _, err := Parse([]byte(head + `,"web_acme_email":` + bad + `}`)); err == nil || !strings.HasSuffix(err.Error(), ": web_acme_email must be a plain address of at most 254 bytes") {
			t.Errorf("web_acme_email %s: %v", bad, err)
		}
	}
	for _, field := range []string{`"web_acme":"yes"`, `"web_acme":null`, `"web_acme":true,"web_acme":true`, `"web_public_url":"https://a.b","web_public_url":"https://a.b"`} {
		if _, err := Parse([]byte(head + "," + field + "}")); err == nil {
			t.Errorf("%s accepted", field)
		}
	}
}

func TestPrivateAddress(t *testing.T) {
	for a, want := range map[string]bool{"10.1.2.3": true, "172.16.0.1": true, "192.168.1.1": true, "100.64.0.1": true, "100.127.255.254": true,
		"169.254.1.1": true, "fe80::1": true, "fd7a:115c:a1e0::1": true, "::ffff:10.0.0.1": true,
		"127.0.0.1": false, "::1": false, "203.0.113.5": false, "100.128.0.1": false, "8.8.8.8": false, "2001:db8::1": false, "::ffff:8.8.8.8": false} {
		if PrivateAddress(netip.MustParseAddr(a)) != want {
			t.Errorf("%s: want %t", a, want)
		}
	}
}

func TestWebRelayRules(t *testing.T) {
	base := func() Switches {
		return Switches{FreshPayload: true, Cancellation: true, RemoteAccess: true, RemoteFleetAddress: netip.MustParseAddrPort("100.64.0.7:2222"),
			RemoteWatchers: true, RemoteKeys: true, RemoteOIDC: true, WebRelay: true}
	}
	cases := []struct {
		name string
		edit func(*Switches)
		want string
	}{
		{"valid", nil, ""},
		{"with web", func(s *Switches) { s.Web, s.WebAddress = true, netip.MustParseAddrPort("127.0.0.1:8443") }, ""},
		{"no remote_access", func(s *Switches) {
			s.RemoteAccess, s.RemoteWatchers, s.RemoteKeys, s.RemoteOIDC = false, false, false, false
			s.RemoteFleetAddress = netip.AddrPort{}
		}, "web_relay requires remote_access"},
		{"no watchers", func(s *Switches) { s.RemoteWatchers = false }, "web_relay requires remote_watchers"},
		{"no keys", func(s *Switches) { s.RemoteKeys = false }, "web_relay requires remote_keys"},
		{"no oidc", func(s *Switches) { s.RemoteOIDC = false }, "web_relay requires remote_oidc"},
	}
	for _, tc := range cases {
		s := base()
		if tc.edit != nil {
			tc.edit(&s)
		}
		err := s.Check(okCheck, okCheck)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.HasSuffix(err.Error(), ": "+tc.want)):
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
	head := remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222","remote_watchers":true,"remote_keys":true,"remote_oidc":true`
	s, err := Parse([]byte(head + `,"web_relay":true}`))
	if err != nil || !s.WebRelay || !s.Any() || !strings.Contains(s.String(), " web_relay=true web=false ") {
		t.Fatal(s, err)
	}
	if only, err := Parse([]byte(`{"version":"superbench.activation.v1","web_relay":true}`)); err != nil || !only.Any() {
		t.Fatal(only, err)
	}
}
