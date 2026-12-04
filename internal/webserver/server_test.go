package webserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// webOn is a valid web setup on loopback (plain HTTP allowed there).
func webOn(addr string) activation.Switches {
	return activation.Switches{FreshPayload: true, Cancellation: true, RemoteAccess: true,
		RemoteFleetAddress: netip.MustParseAddrPort("100.64.0.7:2222"), RemoteWatchers: true, RemoteKeys: true,
		Web: true, WebAddress: netip.MustParseAddrPort(addr)}
}

// noBind fails the test if New ever binds.
func noBind(t *testing.T) {
	t.Helper()
	old := bind
	bind = func(string, string) (net.Listener, error) {
		t.Error("bound a listener")
		return nil, errors.New("bind called")
	}
	t.Cleanup(func() { bind = old })
}

func TestRefusesPlainHTTPOffLoopback(t *testing.T) {
	noBind(t)
	public := webOn("203.0.113.5:8443")
	public.WebTLSCert, public.WebTLSKey = "/etc/superbench/w.crt", "/etc/superbench/w.key"
	public.WebPublicURL = "https://bench.example.org"
	cases := []struct {
		name string
		s    activation.Switches
		want string
	}{
		{"tailnet without tls", webOn("100.64.0.9:8443"), "web_address off loopback requires web_tls_cert and web_tls_key"},
		{"rfc1918 without tls", webOn("10.0.0.5:8443"), "web_address off loopback requires web_tls_cert and web_tls_key"},
		{"wildcard", webOn("0.0.0.0:8443"), "web_address must not be a wildcard"},
		{"public without public listener", public, "a public web_address requires remote_access_public"},
	}
	for _, tc := range cases {
		s, err := New(Config{Socket: "/run/superbench/benchd.sock", Switches: tc.s})
		if s != nil || !errors.Is(err, activation.ErrActivation) || !strings.HasSuffix(err.Error(), ": "+tc.want) {
			t.Errorf("%s: got %v, %v; want the activation refusal %q", tc.name, s, err, tc.want)
		}
	}
}

func TestWebOffIsErrOff(t *testing.T) {
	noBind(t)
	if s, err := New(Config{Switches: activation.Switches{}}); s != nil || !errors.Is(err, ErrOff) {
		t.Fatalf("web off: %v, %v; want ErrOff", s, err)
	}
	// A web_address without web is the activation refusal, not off.
	off := webOn("127.0.0.1:8443")
	off.Web = false
	if _, err := New(Config{Switches: off}); errors.Is(err, ErrOff) || !errors.Is(err, activation.ErrActivation) {
		t.Fatalf("address without web: %v", err)
	}
}

// selfSigned writes a loopback certificate and key and returns their paths.
func selfSigned(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "bench-web test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, keyFile := filepath.Join(dir, "w.crt"), filepath.Join(dir, "w.key")
	if os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600) != nil ||
		os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}), 0o600) != nil {
		t.Fatal("write")
	}
	return cert, keyFile
}

// serve starts s and stops it when the test ends.
func serve(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
}

func checkHeaders(t *testing.T, what string, h http.Header, cache string) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy": "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           cache,
	}
	for name, value := range want {
		if got := h.Values(name); len(got) != 1 || got[0] != value {
			t.Errorf("%s: %s = %q, want %q", what, name, got, value)
		}
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	s, err := New(Config{Socket: "/nonexistent", Switches: webOn("127.0.0.1:0")})
	if err != nil {
		t.Fatal(err)
	}
	s.static = fstest.MapFS{
		"assets/index-AbCd12_-.js": {Data: []byte("console.log(1)")},
		"favicon.svg":              {Data: []byte("<svg/>")},
	}
	serve(t, s)
	base := "http://" + s.Addr().String()
	immutable := "public, max-age=31536000, immutable"
	for _, tc := range []struct {
		method, path string
		status       int
		cache        string
	}{
		{"GET", "/", 302, "no-store"}, // to sign-in: no session
		{"GET", "/k/missing/changes", 302, "no-store"},
		{"GET", "/api/benches", 401, "no-store"},
		{"GET", "/signin", 503, "no-store"}, // benchd unreachable
		{"GET", "/key-login", 200, "no-store"},
		{"GET", "/nowhere", 404, "no-store"},
		{"GET", "/healthz", 200, "no-store"}, // no session needed, benchd unreachable
		{"HEAD", "/healthz", 200, "no-store"},
		{"POST", "/healthz", 405, "no-store"},
		{"GET", "/healthz/", 404, "no-store"},
		{"GET", "/assets/index-AbCd12_-.js", 200, immutable},
		{"HEAD", "/assets/index-AbCd12_-.js", 200, immutable},
		{"GET", "/assets/missing-AbCd12_-.js", 404, "no-store"},
		{"GET", "/assets/../favicon.svg", 404, "no-store"},
		{"GET", "/favicon.svg", 404, "no-store"}, // only hashed assets are served in this skeleton
		{"POST", "/assets/index-AbCd12_-.js", 405, "no-store"},
	} {
		req, _ := http.NewRequest(tc.method, base+tc.path, nil)
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		what := tc.method + " " + tc.path
		if resp.StatusCode != tc.status {
			t.Errorf("%s: status %d, want %d", what, resp.StatusCode, tc.status)
		}
		checkHeaders(t, what, resp.Header, tc.cache)
		if tc.path == "/healthz" && tc.method == "GET" && (string(body) != "ok\n" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain")) {
			t.Errorf("%s: %q %q", what, body, resp.Header.Get("Content-Type"))
		}
		if tc.status == 200 && tc.method == "GET" && strings.HasPrefix(tc.path, "/assets/") && (string(body) != "console.log(1)" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript")) {
			t.Errorf("%s: %q %q", what, body, resp.Header.Get("Content-Type"))
		}
	}
	// The recorder path covers a handler panic-free 404 with no listener.
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/signin", nil))
	checkHeaders(t, "recorder /signin", rec.Header(), "no-store")
}

func TestServesTLSOneTwoMinimum(t *testing.T) {
	cert, key := selfSigned(t)
	sw := webOn("127.0.0.1:0")
	sw.WebTLSCert, sw.WebTLSKey = cert, key
	s, err := New(Config{Socket: "/nonexistent", Switches: sw})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, s)
	url := "https://" + s.Addr().String() + "/nowhere"
	client := func(max uint16) *http.Client {
		return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MaxVersion: max}}}
	}
	resp, err := client(tls.VersionTLS12).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 || resp.TLS == nil || resp.TLS.Version != tls.VersionTLS12 {
		t.Fatalf("TLS 1.2: %d %v", resp.StatusCode, resp.TLS)
	}
	checkHeaders(t, "tls", resp.Header, "no-store")
	if _, err := client(tls.VersionTLS11).Get(url); err == nil {
		t.Fatal("a TLS 1.1 client was served")
	}
	// Plain HTTP on a TLS listener is not served: at most the server's own
	// 400, never a handler's reply.
	if resp, err := http.Get("http://" + s.Addr().String() + "/"); err == nil {
		resp.Body.Close()
		if resp.StatusCode != 400 || resp.Header.Get("Content-Security-Policy") != "" {
			t.Fatalf("plain HTTP on the TLS listener: %d %v", resp.StatusCode, resp.Header)
		}
	}
	// Unreadable TLS files refuse at New, before binding.
	noBind(t)
	sw.WebTLSKey = filepath.Join(t.TempDir(), "absent.key")
	if _, err := New(Config{Switches: sw}); err == nil {
		t.Fatal("missing key accepted")
	}
}

// fakeBenchd answers on a Unix socket and records every request it saw.
type fakeBenchd struct {
	mu    sync.Mutex
	seen  []*http.Request
	body  [][]byte
	reply func(w http.ResponseWriter)
}

func (f *fakeBenchd) set(reply func(http.ResponseWriter)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reply = reply
}

func startBenchd(t *testing.T, f *fakeBenchd) string {
	t.Helper()
	return listenUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen, f.body = append(f.seen, r), append(f.body, raw)
		reply := f.reply
		f.mu.Unlock()
		if reply != nil {
			reply(w)
			return
		}
		w.WriteHeader(200)
		w.Write([]byte(`{"ok":true}`))
	}))
}

func TestRelayBoundsReply(t *testing.T) {
	f := &fakeBenchd{reply: func(w http.ResponseWriter) {
		w.WriteHeader(200)
		w.Write(make([]byte, webproto.MaxReply+1))
	}}
	relay := NewRelay(startBenchd(t, f))
	if _, _, err := relay.Do(context.Background(), "POST", "/v2/web/config", "", nil); err == nil {
		t.Fatal("a reply over 1 MiB was accepted")
	}
	f.set(func(w http.ResponseWriter) {
		w.WriteHeader(403)
		w.Write(make([]byte, webproto.MaxReply))
	})
	if status, reply, err := relay.Do(context.Background(), "POST", "/v2/web/config", "", nil); err != nil || status != 403 || len(reply) != webproto.MaxReply {
		t.Fatalf("1 MiB reply: %d %d %v", status, len(reply), err)
	}
	// A stalled benchd ends at the timeout.
	old := callTimeout
	callTimeout = 100 * time.Millisecond
	t.Cleanup(func() { callTimeout = old })
	f.set(func(w http.ResponseWriter) { time.Sleep(2 * time.Second) })
	start := time.Now()
	if _, _, err := relay.Do(context.Background(), "POST", "/v2/web/config", "", nil); err == nil || time.Since(start) > time.Second {
		t.Fatalf("stalled call: %v after %s", err, time.Since(start))
	}
}
