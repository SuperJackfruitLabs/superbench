package webfront_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoterelay"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webfront"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// The end-to-end test runs the front as cmd/bench-web does (Config.Server:
// the real webdoor pool over pinned SSH) against each host's real door
// (remotessh with the remoterelay path), whose relay handler is the fake
// host of these tests.

// relayTo is a door's relay handler: it answers as the fake host name.
type relayTo struct {
	door  *hosts
	name  string
	calls atomic.Int32
}

func (r *relayTo) ServeRelay(ctx context.Context, _ string, req webproto.RelayRequest) webproto.RelayReply {
	r.calls.Add(1)
	reply, err := r.door.Do(ctx, r.name, req)
	if err != nil {
		return webproto.RelayReply{Status: http.StatusBadGateway}
	}
	return reply
}

// credentialDoor lists no key: the credential path never answers here.
type credentialDoor struct{}

func (credentialDoor) Lookup(string) (remotestate.Caller, bool) { return remotestate.Caller{}, false }
func (credentialDoor) Answer(context.Context, remotestate.Caller, string, string) ([]byte, uint32) {
	return []byte(`{"ok":false}`), 1
}
func (credentialDoor) OIDC() bool { return false }
func (credentialDoor) AnswerOIDC(context.Context, string, remoteproto.DoorCommand, []byte) ([]byte, uint32) {
	return []byte(`{"ok":false}`), 1
}

type relayAudit struct {
	mu sync.Mutex
	n  int64
}

func (a *relayAudit) RelayStarted(remoteschema.RelayConn) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	return a.n, nil
}
func (*relayAudit) RelayEnded(int64, string, int64) error { return nil }

type noSessions struct{}

func (noSessions) Start(context.Context, remotestate.Admission, remotessh.SessionSpec, []*os.File) (remotessh.Process, error) {
	return nil, errors.New("no sessions here")
}
func (noSessions) SessionStarted(remotestate.Admission, remoteschema.SessionRecord) (int64, error) {
	return 0, errors.New("no sessions here")
}
func (noSessions) SessionEnded(int64, uint64, uint64, string) error { return nil }

// hostDoor is one host's real door that lists the front's relay key.
type hostDoor struct {
	addr, pin string
	relay     *relayTo
}

func startDoor(t *testing.T, front ssh.PublicKey, workspace string, relay *relayTo) hostDoor {
	t.Helper()
	auth, err := remoteca.Open(filepath.Join(t.TempDir(), "remote"))
	if err != nil {
		t.Fatal(err)
	}
	listed := remotepolicy.Relay{Name: workspace, PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(front))), Fingerprint: ssh.FingerprintSHA256(front)}
	policy := remotepolicy.NewLive(remotepolicy.Policy{Relays: []remotepolicy.Relay{listed}})
	server := &remoterelay.Server{Policy: policy.Load, Handler: relay, Audit: &relayAudit{}}
	admit := func(remoteca.Claims) (remotestate.Admission, error) {
		return remotestate.Admission{}, remotestate.ErrRevoked
	}
	cfg := remotessh.Config{Authority: auth, Admit: admit, Launcher: noSessions{}, Audit: noSessions{}, Registry: remotessh.NewRegistry(), Credential: credentialDoor{}, Relay: server}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- remotessh.Serve(ctx, l, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("door: %v", err)
		}
	})
	return hostDoor{addr: l.Addr().String(), pin: ssh.FingerprintSHA256(auth.HostSigner().PublicKey()), relay: relay}
}

// TestWorkspaceEndToEnd: bench-web in workspace mode, as cmd/bench-web
// starts it, over the hosts' real doors. Hosts a and b answer; c's door
// is closed and d presents a key other than its pin: both are listed
// unreachable, d is never sent anything, and the rest of the front works.
func TestWorkspaceEndToEnd(t *testing.T) {
	needFileRoots(t)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	door := newHosts()
	door.fakeDoor.mu.Lock()
	door.issuers["d"] = "accounts"
	door.replay["d"], door.sessions["d"] = map[string]bool{}, map[string]string{}
	door.fakeDoor.mu.Unlock()
	iss := newIssuer(t)
	cfg := workspaceConfig(iss)
	doors := map[string]hostDoor{}
	for _, name := range []string{"a", "b", "d"} {
		doors[name] = startDoor(t, signer.PublicKey(), cfg.Workspace, &relayTo{door: door, name: name})
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	host := func(name, addr, pin string) webfront.Host {
		return webfront.Host{Host: webdoor.Host{Name: name, Door: addr, HostKey: pin}, IssuerName: "accounts"}
	}
	cfg.Signer = signer
	cfg.Hosts = []webfront.Host{host("a", doors["a"].addr, doors["a"].pin), host("b", doors["b"].addr, doors["b"].pin),
		host("c", closed.Addr().String(), doors["a"].pin), host("d", doors["d"].addr, doors["a"].pin)}
	s := startSite(t, cfg.Server(), door, door.mint, iss)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1"}, "b": {"b1", "shared", "xsecret"}, "d": {"d1"}})
	start := time.Now()
	rows, down, _ := s.merged(t)
	if !slices.Equal(rows, []string{"a/a1", "b/b1", "b/shared"}) || !slices.Equal(down, []string{"c", "d"}) {
		t.Fatalf("merged: %v %v", rows, down)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("merged list took %v", took)
	}
	if n := doors["d"].relay.calls.Load(); n != 0 {
		t.Fatalf("host d (wrong key) was sent %d requests", n)
	}
	if !strings.Contains(s.logs.String(), "webdoor: host d: host key does not match the pinned key") {
		t.Fatalf("log: %q", s.logs.String())
	}
	if got := s.reply(t, "/k/shared"); got.status != 302 || got.location != "/h/b/k/shared" {
		t.Fatalf("/k/shared: %+v", got)
	}
	if resp, body := s.get(t, "/api/h/b/k/shared/now"); resp.StatusCode != 200 || body != string(door.lastReply("b", "now")) {
		t.Fatalf("b's bench: %d %s", resp.StatusCode, body)
	}
	missing := s.reply(t, "/k/nowhere")
	if got := s.reply(t, "/k/xsecret"); missing.status != 404 || got != missing {
		t.Fatalf("not granted %+v vs missing %+v", got, missing)
	}
	// An unknown host costs no request on any door.
	calls := func() (n int32) {
		for _, d := range doors {
			n += d.relay.calls.Load()
		}
		return n
	}
	before := calls()
	if got := s.reply(t, "/h/zz/k/a1"); got.status != 404 {
		t.Fatalf("/h/zz: %+v", got)
	}
	if got := s.reply(t, "/api/h/zz/benches"); got.status != 404 {
		t.Fatalf("/api/h/zz: %+v", got)
	}
	if calls() != before {
		t.Fatal("an unknown host reached a door")
	}
	// Signing out ends the session on each host it was opened on.
	req, _ := http.NewRequest("POST", s.base+"/signout", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.AddCookie(&http.Cookie{Name: "__Host-sb_session", Value: s.cookie})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign-out: %d", resp.StatusCode)
	}
	door.fakeDoor.mu.Lock()
	defer door.fakeDoor.mu.Unlock()
	if len(door.sessions["a"]) != 0 || len(door.sessions["b"]) != 0 {
		t.Fatalf("host sessions left: a %d, b %d", len(door.sessions["a"]), len(door.sessions["b"]))
	}
}
