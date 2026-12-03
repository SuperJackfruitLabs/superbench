package webserver

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
)

// proxied is bench-web on loopback behind a proxy for https://bench.example.org.
func proxied() activation.Switches {
	sw := webOn("127.0.0.1:0")
	sw.WebPublicURL = "https://bench.example.org"
	return sw
}

// addCode lets the fake benchd redeem code once.
func (r *rig) addCode(code string) {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	r.b.codes[code] = true
}

func keyPost(b *tab, code string, headers ...string) (*http.Response, string) {
	return b.do("POST", "/key-login", `{"code":"`+code+`"}`, append([]string{"Content-Type", "application/json", "Sec-Fetch-Site", "same-origin"}, headers...)...)
}

func TestRedirectAndOriginUsePublicURL(t *testing.T) {
	for _, tc := range []struct {
		addr         string
		tls          bool
		public, want string
	}{
		{"127.0.0.1:8080", false, "", "http://127.0.0.1:8080"},
		{"127.0.0.1:80", false, "", "http://127.0.0.1"},
		{"[::1]:80", false, "", "http://[::1]"},
		{"[::ffff:127.0.0.1]:8080", false, "", "http://127.0.0.1:8080"},
		{"127.0.0.1:443", true, "", "https://127.0.0.1"},
		{"100.64.0.9:443", true, "", "https://100.64.0.9"},
		{"[::ffff:100.64.0.9]:8443", true, "", "https://100.64.0.9:8443"},
		{"[fd00::9]:443", true, "", "https://[fd00::9]"},
		{"[fd00::9]:8443", true, "", "https://[fd00::9]:8443"},
		{"203.0.113.5:443", true, "https://b1.hosts.example.dev", "https://b1.hosts.example.dev"},
		{"127.0.0.1:8080", false, "https://bench.example.org:8443", "https://bench.example.org:8443"},
	} {
		s := &Server{address: netip.MustParseAddrPort(tc.addr), public: tc.public}
		if tc.tls {
			s.tls = &tls.Config{}
		}
		if s.origin() != tc.want || s.redirectURI() != tc.want+"/callback" {
			t.Errorf("%s tls=%t public=%q: origin %q redirect %q, want %q", tc.addr, tc.tls, tc.public, s.origin(), s.redirectURI(), tc.want)
		}
	}

	// Behind a proxy the issuer sends the browser back to the public URL
	// (authorize checks redirect_uri), and the token request names it too.
	r := newRigWith(t, proxied())
	resp, _ := r.signInOIDC(t, r.tab(), "/")
	r.iss.mu.Lock()
	form := r.iss.forms[0]
	r.iss.mu.Unlock()
	if resp.StatusCode != 302 || form.Get("redirect_uri") != "https://bench.example.org/callback" {
		t.Fatalf("callback %d, token redirect_uri %q", resp.StatusCode, form.Get("redirect_uri"))
	}
	// A POST without Sec-Fetch-Site: its Origin must be the public origin.
	for origin, want := range map[string]int{"https://bench.example.org": 303, "http://" + r.s.address.String(): 403,
		"https://bench.example.org:443": 403, "http://bench.example.org": 403, "https://evil.example": 403} {
		if resp, _ := r.tab().do("POST", "/signout", "", "Origin", origin); resp.StatusCode != want {
			t.Errorf("sign-out with Origin %s: %d, want %d", origin, resp.StatusCode, want)
		}
	}
	// Direct on port 443: the browser's Origin has no port, and matches.
	direct := &Server{address: netip.MustParseAddrPort("[::ffff:100.64.0.9]:443"), tls: &tls.Config{}}
	req := httptest.NewRequest("POST", "/signout", nil)
	req.Header.Set("Origin", "https://100.64.0.9")
	if !direct.sameOrigin(req) {
		t.Fatal("Origin https://100.64.0.9 refused on 100.64.0.9:443")
	}
}

func TestHSTSOnHTTPSOrigins(t *testing.T) {
	cert, key := selfSigned(t)
	withTLS := webOn("127.0.0.1:0")
	withTLS.WebTLSCert, withTLS.WebTLSKey = cert, key
	for _, tc := range []struct {
		name string
		sw   activation.Switches
		want []string
	}{
		{"plain loopback", webOn("127.0.0.1:0"), nil},
		{"behind a proxy", proxied(), []string{"max-age=31536000"}},
		{"own tls", withTLS, []string{"max-age=31536000"}},
	} {
		s, err := New(Config{Socket: "/nonexistent", Switches: tc.sw})
		if err != nil {
			t.Fatal(tc.name, err)
		}
		h := s.Handler()
		for _, path := range []string{"/", "/nowhere", "/signin", "/key-login", "/assets/nothing.js", "/api/me"} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
			if got := rec.Header().Values("Strict-Transport-Security"); !slices.Equal(got, tc.want) {
				t.Errorf("%s %s: HSTS %q, want %q", tc.name, path, got, tc.want)
			}
		}
		s.ln.Close()
	}
}

func TestKeyLoginOnlyFromPrivateSources(t *testing.T) {
	r := newRig(t)
	code := strings.Repeat("Q", 43)
	r.addCode(code)
	for _, remote := range []string{"203.0.113.9:4000", "[2001:db8::9]:4000", "[::ffff:198.51.100.4]:4000", "100.128.0.1:4000"} {
		b := r.tabFrom(remote)
		for _, site := range []string{"none", ""} {
			resp, body := b.do("GET", "/key-login", "", "Sec-Fetch-Site", site)
			if resp.StatusCode != 403 || strings.Contains(body, "<script") || strings.Contains(body, "bench web-login") ||
				!strings.Contains(body, "Sign in with accounts") || !strings.Contains(body, "private network or tailnet") {
				t.Fatalf("%s: key-login page %d %s", remote, resp.StatusCode, body)
			}
		}
		if resp, _ := keyPost(b, code); resp.StatusCode != 403 || b.jar["__Host-sb_session"] != nil {
			t.Fatalf("%s: key login %d", remote, resp.StatusCode)
		}
		// The sign-in page offers the issuer alone.
		if _, page := b.do("GET", "/signin", ""); strings.Contains(page, "bench web-login") || !strings.Contains(page, "Sign in with accounts") {
			t.Fatalf("%s: sign-in page %s", remote, page)
		}
	}
	r.b.mu.Lock()
	unspent := r.b.codes[code]
	r.b.mu.Unlock()
	if n := len(r.signIns()); n != 0 || !unspent {
		t.Fatalf("%d public key logins reached benchd (code unspent: %t)", n, unspent)
	}
	// From loopback, private, link-local and tailnet addresses the link works.
	for i, remote := range []string{"127.0.0.1:4000", "[::1]:4000", "10.1.2.3:4000", "172.16.5.5:4000", "192.168.1.9:4000",
		"169.254.3.3:4000", "[fe80::3%eth0]:4000", "100.100.1.1:4000", "[fd7a:115c:a1e0::5]:4000", "[::ffff:10.0.0.7]:4000"} {
		c := fmt.Sprintf("%042d", i) + "w"
		r.addCode(c)
		b := r.tabFrom(remote)
		if resp, body := b.do("GET", "/key-login", "", "Sec-Fetch-Site", "none"); resp.StatusCode != 200 || !strings.Contains(body, `<script src="/key-login.js"`) {
			t.Fatalf("%s: key-login page %d", remote, resp.StatusCode)
		}
		if resp, body := keyPost(b, c); resp.StatusCode != 200 || b.jar["__Host-sb_session"] == nil {
			t.Fatalf("%s: key login %d %s", remote, resp.StatusCode, body)
		}
		if _, page := r.tabFrom(remote).do("GET", "/signin", ""); !strings.Contains(page, "bench web-login") {
			t.Fatalf("%s: no key hint", remote)
		}
	}
}

// TestProxyModeUsesForwardedSource: behind a loopback proxy, the viewer is
// the proxy's right-most X-Forwarded-For entry, for benchd's source, the
// key-link rule and the sign-in cap; from any other peer the header is
// ignored, and without proxy mode it is never read.
func TestProxyModeUsesForwardedSource(t *testing.T) {
	r := newRigWith(t, proxied())
	source := func() string { s := r.signIns(); return s[len(s)-1].source }
	r.addCode(strings.Repeat("1", 43))
	if resp, _ := keyPost(r.tabFrom("127.0.0.1:6000"), strings.Repeat("1", 43), "X-Forwarded-For", "10.0.0.1, 100.64.3.3"); resp.StatusCode != 200 || source() != "100.64.3.3" {
		t.Fatalf("forwarded tailnet viewer: %d", resp.StatusCode)
	}
	code := strings.Repeat("2", 43)
	r.addCode(code)
	for _, tc := range []struct{ remote, xff string }{
		{"127.0.0.1:6001", "100.64.3.3, 203.0.113.9"}, // a public viewer, whatever it puts on the left
		{"127.0.0.1:6001", ""},                        // the proxy sent no address
		{"[::1]:6001", "garbage"},
		{"203.0.113.9:6002", "100.64.3.3"}, // not the proxy: its header is ignored
	} {
		headers := []string{}
		if tc.xff != "" {
			headers = []string{"X-Forwarded-For", tc.xff}
		}
		if resp, _ := keyPost(r.tabFrom(tc.remote), code, headers...); resp.StatusCode != 403 {
			t.Errorf("%s %q: key login %d", tc.remote, tc.xff, resp.StatusCode)
		}
		if resp, _ := r.tabFrom(tc.remote).do("GET", "/key-login", "", append(headers, "Sec-Fetch-Site", "none")...); resp.StatusCode != 403 {
			t.Errorf("%s %q: key-login page %d", tc.remote, tc.xff, resp.StatusCode)
		}
	}
	if logs := r.logs.String(); !strings.Contains(logs, "bench-web: proxy mode: request has no usable X-Forwarded-For") || strings.Contains(logs, "garbage") {
		t.Errorf("proxy-mode log: %q", logs)
	}
	if resp, _ := keyPost(r.tabFrom("100.64.0.30:6003"), code, "X-Forwarded-For", "203.0.113.9"); resp.StatusCode != 200 || source() != "100.64.0.30" {
		t.Fatalf("private peer with a forged header: %d", resp.StatusCode)
	}
	// The start cap counts the forwarded viewer, not the proxy.
	start := func(xff string) int {
		resp, _ := r.tabFrom("127.0.0.1:7000").do("GET", "/signin?"+url.Values{"issuer": {"accounts"}}.Encode(), "", "X-Forwarded-For", xff)
		return resp.StatusCode
	}
	for i := 0; i < maxStartsPerSource; i++ {
		if got := start("198.51.100.7"); got != 302 {
			t.Fatalf("start %d: %d", i, got)
		}
	}
	if start("198.51.100.7") != 429 || start("10.9.9.9, 198.51.100.7") != 429 || start("198.51.100.8") != 302 {
		t.Fatal("the cap is not per forwarded viewer")
	}

	// Without web_public_url a loopback peer's header is never read.
	direct := newRig(t)
	direct.addCode(code)
	if resp, _ := keyPost(direct.tabFrom("127.0.0.1:6000"), code, "X-Forwarded-For", "203.0.113.9"); resp.StatusCode != 200 {
		t.Fatalf("direct loopback: %d", resp.StatusCode)
	}
	if s := direct.signIns(); s[len(s)-1].source != "127.0.0.1" {
		t.Fatalf("direct loopback source %q", s[len(s)-1].source)
	}
}

func TestACMEListenerIsTheOnlyOne(t *testing.T) {
	var calls []string
	old := bind
	bind = func(network, addr string) (net.Listener, error) {
		calls = append(calls, network+" "+addr)
		return net.Listen("tcp4", "127.0.0.1:0")
	}
	t.Cleanup(func() { bind = old })
	sw := webOn("203.0.113.5:443")
	sw.RemotePublic, sw.RemotePublicAddress = true, netip.MustParseAddrPort("203.0.113.5:2222")
	sw.WebPublicURL, sw.WebACME, sw.WebACMEEmail = "https://b1.hosts.example.dev", true, "ops@example.org"
	s, err := New(Config{Socket: "/nonexistent", Switches: sw, ACMECache: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	// One listener, on web_address: no HTTP-01 listener on port 80.
	if !slices.Equal(calls, []string{"tcp4 203.0.113.5:443"}) {
		t.Fatalf("bound %v", calls)
	}
	if s.tls == nil || s.tls.MinVersion != tls.VersionTLS12 || !slices.Contains(s.tls.NextProtos, "acme-tls/1") || s.proxy || s.origin() != "https://b1.hosts.example.dev" {
		t.Fatalf("tls %+v proxy %t origin %s", s.tls, s.proxy, s.origin())
	}
	serve(t, s)
	// A handshake for another name gets no certificate.
	conn, err := tls.Dial("tcp", s.Addr().String(), &tls.Config{ServerName: "evil.example", InsecureSkipVerify: true})
	if err == nil {
		conn.Close()
		t.Fatal("handshake for another name succeeded")
	}
}
