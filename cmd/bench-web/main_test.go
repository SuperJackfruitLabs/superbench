package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http/httptest"
	"net/netip"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webfront"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

func noService(name string) (*user.User, error) { return nil, user.UnknownUserError(name) }

func loaded(s activation.Switches, err error) func() (activation.Switches, error) {
	return func() (activation.Switches, error) { return s, err }
}

func TestWebOffExitsZero(t *testing.T) {
	var stderr bytes.Buffer
	e := env{uid: 1000, euid: 1000, lookup: noService, load: loaded(activation.Switches{FreshPayload: true, Cancellation: true}, nil), stderr: &stderr}
	if code := run([]string{"bench-web"}, e); code != 0 || !strings.Contains(stderr.String(), "web is off") {
		t.Fatalf("web off: exit %d, %q; want 0 and \"web is off\"", code, stderr.String())
	}
}

func TestRefusesPlainHTTPOffLoopbackAtStart(t *testing.T) {
	s := activation.Switches{FreshPayload: true, Cancellation: true, RemoteAccess: true,
		RemoteFleetAddress: netip.MustParseAddrPort("100.64.0.7:2222"), RemoteWatchers: true, RemoteKeys: true,
		Web: true, WebAddress: netip.MustParseAddrPort("100.64.0.9:8443")}
	var stderr bytes.Buffer
	code := run([]string{"bench-web"}, env{uid: 1000, euid: 1000, lookup: noService, load: loaded(s, nil), stderr: &stderr})
	if code != 1 || !strings.Contains(stderr.String(), "web_address off loopback requires web_tls_cert and web_tls_key") {
		t.Fatalf("exit %d, %q", code, stderr.String())
	}
}

func TestStartRefusals(t *testing.T) {
	service := func(string) (*user.User, error) { return &user.User{Uid: "991", Username: "superbench"}, nil }
	off := loaded(activation.Switches{}, nil)
	for _, tc := range []struct {
		name string
		args []string
		e    env
		code int
		want string
	}{
		{"root", []string{"bench-web"}, env{uid: 0, euid: 0, lookup: noService, load: off}, 1, "root"},
		{"service user", []string{"bench-web"}, env{uid: 991, euid: 991, lookup: service, load: off}, 1, "superbench"},
		{"bad activation", []string{"bench-web"}, env{uid: 1000, euid: 1000, lookup: noService, load: loaded(activation.Switches{}, errors.New("unsafe file"))}, 1, "unsafe file"},
		{"argument", []string{"bench-web", "extra"}, env{uid: 1000, euid: 1000, lookup: noService, load: off}, 2, "unexpected"},
		{"unknown flag", []string{"bench-web", "--listen", "x"}, env{uid: 1000, euid: 1000, lookup: noService, load: off}, 2, ""},
		{"relative socket", []string{"bench-web", "--socket", "benchd.sock"}, env{uid: 1000, euid: 1000, lookup: noService, load: off}, 2, "absolute"},
	} {
		var stderr bytes.Buffer
		tc.e.stderr = &stderr
		if code := run(tc.args, tc.e); code != tc.code || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%s: exit %d, %q; want %d with %q", tc.name, code, stderr.String(), tc.code, tc.want)
		}
	}
}

func TestWorkspaceMode(t *testing.T) {
	bad := func() (webfront.Config, error) {
		return webfront.Config{}, errors.New("workspace config: public_url must be https://<hostname>")
	}
	var stderr bytes.Buffer
	// A config error refuses to start with its message, and the activation
	// file is never read.
	e := env{uid: 1000, euid: 1000, lookup: noService, workspace: bad, stderr: &stderr,
		load: func() (activation.Switches, error) {
			t.Fatal("activation read in workspace mode")
			return activation.Switches{}, nil
		}}
	if code := run([]string{"bench-web"}, e); code != 1 || !strings.Contains(stderr.String(), "bench-web: workspace config: public_url must be https://<hostname>") {
		t.Fatalf("bad config: exit %d, %q", code, stderr.String())
	}
	// A valid config is served in workspace mode, not standalone: it binds
	// its loopback listen address (here one already taken, so the start
	// fails at the bind and the test ends).
	taken, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	stderr.Reset()
	e.workspace = func() (webfront.Config, error) {
		return webfront.Config{Workspace: "acme", PublicURL: "https://bench.example.com", Listen: netip.MustParseAddrPort(taken.Addr().String())}, nil
	}
	if code := run([]string{"bench-web"}, e); code != 1 || !strings.Contains(stderr.String(), "bench-web: workspace listen: ") {
		t.Fatalf("good config: exit %d, %q", code, stderr.String())
	}
	// Workspace mode never binds off loopback.
	stderr.Reset()
	e.workspace = func() (webfront.Config, error) {
		return webfront.Config{Workspace: "acme", Listen: netip.MustParseAddrPort("192.0.2.1:8080")}, nil
	}
	if code := run([]string{"bench-web"}, e); code != 1 || !strings.Contains(stderr.String(), "workspace listen must be a loopback ip:port") {
		t.Fatalf("off loopback: exit %d, %q", code, stderr.String())
	}
	// A missing file is standalone, as today.
	stderr.Reset()
	e.workspace = func() (webfront.Config, error) { return webfront.Config{}, fs.ErrNotExist }
	e.load = loaded(activation.Switches{}, nil)
	if code := run([]string{"bench-web"}, e); code != 0 || !strings.Contains(stderr.String(), "web is off") {
		t.Fatalf("missing config: exit %d, %q", code, stderr.String())
	}
	// A root or service-user start is still refused in workspace mode.
	stderr.Reset()
	e.uid, e.euid = 0, 0
	if code := run([]string{"bench-web"}, e); code != 1 || !strings.Contains(stderr.String(), "root") {
		t.Fatalf("root: exit %d, %q", code, stderr.String())
	}
}

// The stream routes are mounted in front of webserver's, behind its
// security headers; every other path still reaches webserver.
func TestStreamsMounted(t *testing.T) {
	sw := activation.Switches{FreshPayload: true, Cancellation: true, RemoteAccess: true, RemoteFleetAddress: netip.MustParseAddrPort("100.64.0.7:2222"),
		RemoteWatchers: true, RemoteKeys: true, Web: true, WebAddress: netip.MustParseAddrPort("127.0.0.1:0")}
	socket := filepath.Join(t.TempDir(), "benchd.sock")
	relay := webserver.NewRelay(socket)
	s, err := webserver.New(webserver.Config{Socket: socket, Switches: sw, Relay: relay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer s.Serve(ctx) // closes the listener
	streams := mount(s, relay)
	defer streams.Close()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/k/card/stream", nil))
	if h := rec.Header(); h.Get("Content-Type") != "text/event-stream" || h.Get("Content-Security-Policy") == "" ||
		rec.Body.String() != "retry: 3000\n\nevent: end\ndata: {\"reason\":\"signed_out\"}\n\n" {
		t.Fatalf("stream: %v %q", h, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Body.String() != "ok\n" {
		t.Fatalf("healthz: %q", rec.Body.String())
	}
}
