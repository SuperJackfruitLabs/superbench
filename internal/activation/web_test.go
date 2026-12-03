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
	tls := func(s *Switches) { s.WebTLSCert, s.WebTLSKey = "/etc/superbench/web.crt", "/etc/superbench/web.key" }
	addr := func(a string) func(*Switches) {
		return func(s *Switches) { s.WebAddress = netip.MustParseAddrPort(a) }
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
		{"tls without web", func(s *Switches) { tls(s); s.Web, s.WebAddress = false, netip.AddrPort{} }, "web_tls_cert and web_tls_key require web"},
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
	s, err := Parse([]byte(head + `,"web":true,"web_address":"100.64.0.7:8443","web_tls_cert":"/etc/superbench/w.crt","web_tls_key":"/etc/superbench/w.key"}`))
	if err != nil || !s.Web || s.WebAddress != netip.MustParseAddrPort("100.64.0.7:8443") || s.WebTLSCert != "/etc/superbench/w.crt" || s.WebTLSKey != "/etc/superbench/w.key" || !s.Any() {
		t.Fatal(s, err)
	}
	if err := s.Check(okCheck, okCheck); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(s.String(), " web=true web_address=100.64.0.7:8443 web_tls_cert=/etc/superbench/w.crt web_tls_key=/etc/superbench/w.key") {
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
