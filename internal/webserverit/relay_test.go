package webserverit

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webreach"
	. "forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

// fakeBenchd answers on a Unix socket and records every request it saw.
type fakeBenchd struct {
	mu    sync.Mutex
	seen  []*http.Request
	body  [][]byte
	reply func(w http.ResponseWriter)
}

// requests is what the fake has seen so far.
func (f *fakeBenchd) requests() ([]*http.Request, [][]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen), slices.Clone(f.body)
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

// listenUnix serves h on a fresh Unix socket (short path) until the test ends.
func listenUnix(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sbw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

// browser is a request carrying everything a browser (or an attacker) might
// send: cookies, credentials, forwarding claims and spoofed relay headers.
func browser(remote string) *http.Request {
	r := httptest.NewRequest("POST", "https://bench.example/callback", strings.NewReader("{}"))
	r.RemoteAddr = remote
	r.Header.Set("Cookie", "__Host-sb_session=secret-cookie; __Host-sb_login=sealed")
	r.Header.Set("Authorization", "Bearer browser-token")
	r.Header.Set("X-Forwarded-For", "198.51.100.66")
	r.Header.Set("Forwarded", "for=198.51.100.66")
	r.Header.Set(webproto.HeaderSource, "198.51.100.66")
	r.Header.Set(webproto.HeaderSession, "spoofed-handle")
	r.Header.Set("Superbench-Web-Principal", "root")
	return r
}

func TestRelayCarriesSessionHeaderOnly(t *testing.T) {
	f := &fakeBenchd{}
	relay := NewRelay(startBenchd(t, f))
	handle := strings.Repeat("A", 43)
	allowed := []string{"Content-Length", "Content-Type", webproto.HeaderSession}
	onlyAllowed := func(what string, r *http.Request, extra ...string) {
		t.Helper()
		for name := range r.Header {
			if !slices.Contains(allowed, name) && !slices.Contains(extra, name) {
				t.Errorf("%s: header %s reached the socket", what, name)
			}
		}
		if len(r.Cookies()) != 0 {
			t.Errorf("%s: a cookie reached the socket", what)
		}
	}

	status, reply, err := relay.Do(context.Background(), "POST", "/v2/web/observe", handle, []byte(`{"q":1}`))
	if err != nil || status != 200 || string(reply) != `{"ok":true}` {
		t.Fatalf("Do: %d %q %v", status, reply, err)
	}
	seen, bodies := f.requests()
	got := seen[0]
	onlyAllowed("observe", got)
	if got.Method != "POST" || got.URL.Path != "/v2/web/observe" || got.Header.Get(webproto.HeaderSession) != handle || string(bodies[0]) != `{"q":1}` {
		t.Fatalf("observe: %s %s %q %q", got.Method, got.URL.Path, got.Header.Get(webproto.HeaderSession), bodies[0])
	}

	// No session: no session header at all.
	if _, _, err := relay.Do(context.Background(), "POST", "/v2/web/config", "", nil); err != nil {
		t.Fatal(err)
	}
	seen, _ = f.requests()
	onlyAllowed("config", seen[1])
	if _, ok := seen[1].Header[webproto.HeaderSession]; ok {
		t.Fatal("empty session sent a header")
	}

	// Sign-in: Source comes from the connection, never from the browser's headers.
	for i, tc := range []struct{ remote, want string }{
		{"203.0.113.9:51234", "203.0.113.9"},
		{"[2001:db8::7]:443", "2001:db8::7"},
		{"[::ffff:192.0.2.4]:443", "192.0.2.4"},
		{"[fe80::1%eth0]:443", "fe80::1"},
	} {
		source, _ := webreach.Source(browser(tc.remote), false)
		if _, _, err := relay.SignIn(context.Background(), source, "", []byte(`{"key_login":"x"}`)); err != nil {
			t.Fatalf("%s: %v", tc.remote, err)
		}
		seen, _ = f.requests()
		r := seen[2+i]
		onlyAllowed("sign-in", r, webproto.HeaderSource)
		if r.Method != "POST" || r.URL.Path != "/v2/web/sessions" || r.Header.Values(webproto.HeaderSource)[0] != tc.want || len(r.Header.Values(webproto.HeaderSource)) != 1 {
			t.Errorf("%s: %s %s source %q", tc.remote, r.Method, r.URL.Path, r.Header.Values(webproto.HeaderSource))
		}
		if _, ok := r.Header[webproto.HeaderSession]; ok {
			t.Errorf("%s: browser's session header forwarded", tc.remote)
		}
	}
	seen, _ = f.requests()
	n := len(seen)
	// A connection without a usable IP refuses before the socket.
	if _, _, err := relay.SignIn(context.Background(), netip.Addr{}, "", nil); err == nil {
		t.Fatal("sign-in without a source accepted")
	}
	// Refused before the socket: a path outside /v2/web/, a malformed handle.
	for _, tc := range []struct{ path, session string }{
		{"/v2/remote/sessions", ""},
		{"/v1/operations", ""},
		{"/v2/web/observe?x=1", ""},
		{"/v2/web/../operations", ""},
		{"/v2/web/observe", "bad\r\nX-Evil: 1"},
		{"/v2/web/observe", "short"},
	} {
		if _, _, err := relay.Do(context.Background(), "POST", tc.path, tc.session, nil); err == nil {
			t.Errorf("%q %q accepted", tc.path, tc.session)
		}
	}
	if seen, _ = f.requests(); len(seen) != n {
		t.Fatalf("%d refused calls reached the socket", len(seen)-n)
	}
}
