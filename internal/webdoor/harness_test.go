package webdoor_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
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
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// The tests drive the host's real door (remotessh with the remoterelay
// path) on a loopback listener, with a fake relay handler.

// handler is a fake RelayHandler. While gate is set, each request waits
// for a value on gate or its context's end.
type handler struct {
	mu      sync.Mutex
	relays  []string
	gate    chan struct{}
	entered chan struct{}
	active  atomic.Int32
	peak    atomic.Int32
}

func (h *handler) ServeRelay(ctx context.Context, relay string, req webproto.RelayRequest) webproto.RelayReply {
	h.mu.Lock()
	h.relays = append(h.relays, relay)
	gate := h.gate
	h.mu.Unlock()
	n := h.active.Add(1)
	defer h.active.Add(-1)
	for p := h.peak.Load(); n > p && !h.peak.CompareAndSwap(p, n); p = h.peak.Load() {
	}
	h.entered <- struct{}{}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return webproto.RelayReply{Status: 499}
		}
	}
	return webproto.RelayReply{Status: 200, Body: append([]byte("from "+relay+": "), req.Body...)}
}

func (h *handler) calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.relays...)
}

// credential is the credential door: it lists no key and must never answer.
type credential struct{ answers atomic.Int32 }

func (*credential) Lookup(string) (remotestate.Caller, bool) { return remotestate.Caller{}, false }
func (c *credential) Answer(context.Context, remotestate.Caller, string, string) ([]byte, uint32) {
	c.answers.Add(1)
	return []byte(`{"ok":false}`), 1
}
func (*credential) OIDC() bool { return false }
func (c *credential) AnswerOIDC(context.Context, string, remoteproto.DoorCommand, []byte) ([]byte, uint32) {
	c.answers.Add(1)
	return []byte(`{"ok":false}`), 1
}

// audit is an in-memory relay audit: one row per relay connection.
type audit struct {
	mu   sync.Mutex
	rows []remoteschema.RelayConn
}

func (a *audit) RelayStarted(c remoteschema.RelayConn) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, c)
	return int64(len(a.rows)), nil
}

func (a *audit) RelayEnded(id int64, reason string, channels int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := &a.rows[id-1]
	if r.EndReason == "" {
		r.EndReason, r.EndedAt = reason, time.Now()
	}
	r.Channels = max(r.Channels, channels)
	return nil
}

func (a *audit) snapshot() []remoteschema.RelayConn {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]remoteschema.RelayConn(nil), a.rows...)
}

type noLaunch struct{}

func (noLaunch) Start(context.Context, remotestate.Admission, remotessh.SessionSpec, []*os.File) (remotessh.Process, error) {
	return nil, errors.New("no sessions here")
}

type noAudit struct{}

func (noAudit) SessionStarted(remotestate.Admission, remoteschema.SessionRecord) (int64, error) {
	return 0, errors.New("no sessions here")
}
func (noAudit) SessionEnded(int64, uint64, uint64, string) error { return nil }

// key is the front's relay key.
type key struct {
	signer ssh.Signer
	fp     string
}

func newKey(t *testing.T) key {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return key{signer: s, fp: ssh.FingerprintSHA256(s.PublicKey())}
}

func (k key) relay(name string) remotepolicy.Relay {
	return remotepolicy.Relay{Name: name, PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.signer.PublicKey()))), Fingerprint: k.fp}
}

// counting counts the connections a listener accepted.
type counting struct {
	net.Listener
	n atomic.Int32
}

func (c *counting) Accept() (net.Conn, error) {
	conn, err := c.Listener.Accept()
	if err == nil {
		c.n.Add(1)
	}
	return conn, err
}

// rig is a host's door with the relay path on.
type rig struct {
	auth       *remoteca.Authority
	policy     *remotepolicy.Live
	handler    *handler
	credential *credential
	audit      *audit
	relay      *remoterelay.Server
	listener   *counting
	addr       string
}

func newRig(t *testing.T, relays ...remotepolicy.Relay) *rig {
	t.Helper()
	auth, err := remoteca.Open(filepath.Join(t.TempDir(), "remote"))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{auth: auth, policy: remotepolicy.NewLive(remotepolicy.Policy{Relays: relays}), handler: &handler{entered: make(chan struct{}, 64)}, credential: &credential{}, audit: &audit{}}
	r.relay = &remoterelay.Server{Policy: r.policy.Load, Handler: r.handler, Audit: r.audit}
	admit := func(remoteca.Claims) (remotestate.Admission, error) {
		return remotestate.Admission{}, remotestate.ErrRevoked
	}
	cfg := remotessh.Config{Authority: auth, Admit: admit, Launcher: noLaunch{}, Audit: noAudit{}, Registry: remotessh.NewRegistry(), Credential: r.credential, Relay: r.relay}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.listener = &counting{Listener: l}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- remotessh.Serve(ctx, r.listener, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	r.addr = l.Addr().String()
	return r
}

// host is the rig as the front's config names it, pinned to its real key.
func (r *rig) host(name string) webdoor.Host {
	return webdoor.Host{Name: name, Door: r.addr, HostKey: ssh.FingerprintSHA256(r.auth.HostSigner().PublicKey())}
}

func (r *rig) waitLen(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for r.relay.Len() != want {
		if time.Now().After(deadline) {
			t.Fatalf("%d relay connections, want %d", r.relay.Len(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func request(body string) webproto.RelayRequest {
	return webproto.RelayRequest{Method: "POST", Path: "/v2/web/observe", Session: strings.Repeat("h", 43), Source: "192.0.2.7", Body: []byte(body)}
}

func mustDo(t *testing.T, p *webdoor.Pool, host, body, relay string) {
	t.Helper()
	reply, err := p.Do(context.Background(), host, request(body))
	if err != nil || reply.Status != 200 || string(reply.Body) != "from "+relay+": "+body {
		t.Fatalf("Do: %d %q %v", reply.Status, reply.Body, err)
	}
}

// clock is a settable clock for the reconnect backoff.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}
