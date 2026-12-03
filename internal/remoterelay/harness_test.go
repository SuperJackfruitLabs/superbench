package remoterelay_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// door is a fake credential door: listed names the keys it lists; every
// answer is counted, so a test can require that none was given.
type door struct {
	mu      sync.Mutex
	listed  map[string]bool
	oidc    bool
	answers int
}

func (d *door) Lookup(fp string) (remotestate.Caller, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.listed[fp] {
		return remotestate.Caller{}, false
	}
	return remotestate.Caller{Key: "alice", Principal: "alice"}, true
}
func (d *door) Answer(context.Context, remotestate.Caller, string, string) ([]byte, uint32) {
	d.mu.Lock()
	d.answers++
	d.mu.Unlock()
	return []byte(`{"ok":false}`), 1
}
func (d *door) OIDC() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.oidc }
func (d *door) AnswerOIDC(context.Context, string, remoteproto.DoorCommand, []byte) ([]byte, uint32) {
	d.mu.Lock()
	d.answers++
	d.mu.Unlock()
	return []byte(`{"ok":false}`), 1
}
func (d *door) answered() int { d.mu.Lock(); defer d.mu.Unlock(); return d.answers }

// handler is a fake RelayHandler. With block set it waits for the
// connection's context to end, and records that it did.
type handler struct {
	mu      sync.Mutex
	calls   []string // relay names
	reqs    []webproto.RelayRequest
	block   bool
	entered chan struct{}
	ended   chan struct{}
}

func (h *handler) ServeRelay(ctx context.Context, relay string, req webproto.RelayRequest) webproto.RelayReply {
	h.mu.Lock()
	h.calls, h.reqs = append(h.calls, relay), append(h.reqs, req)
	block := h.block
	h.mu.Unlock()
	if block {
		h.entered <- struct{}{}
		<-ctx.Done()
		close(h.ended)
	}
	return webproto.RelayReply{Status: 200, Body: append([]byte("from "+relay+": "), req.Body...)}
}

func (h *handler) seen() []string { h.mu.Lock(); defer h.mu.Unlock(); return slices.Clone(h.calls) }

// audit is an in-memory relay audit with EndRelayConn's first-reason rule.
type audit struct {
	mu      sync.Mutex
	rows    []remoteschema.RelayConn
	fail    bool
	failEnd bool
}

func (a *audit) RelayStarted(c remoteschema.RelayConn) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return 0, errors.New("audit refused")
	}
	a.rows = append(a.rows, c)
	return int64(len(a.rows)), nil
}

func (a *audit) RelayEnded(id int64, reason string, channels int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failEnd {
		return errors.New("audit refused")
	}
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
	return slices.Clone(a.rows)
}

// waitRow waits until row id (1-based) ended with reason.
func (a *audit) waitRow(t *testing.T, id int, reason string) remoteschema.RelayConn {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows := a.snapshot()
		if len(rows) >= id && rows[id-1].EndReason != "" {
			if rows[id-1].EndReason != reason {
				t.Fatalf("row %d ended %q, want %q", id, rows[id-1].EndReason, reason)
			}
			return rows[id-1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("rows %+v: row %d not ended %q", rows, id, reason)
		}
		time.Sleep(5 * time.Millisecond)
	}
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

// key is a client key and, as the policy would list it, its relay entry.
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

type rig struct {
	auth    *remoteca.Authority
	policy  *remotepolicy.Live
	door    *door
	handler *handler
	audit   *audit
	relay   *remoterelay.Server
	cfg     remotessh.Config
	addr    string
}

// newRig is the door with the relay path on, its policy listing relays.
// serve starts it on a loopback listener with the sweep running.
func newRig(t *testing.T, relays ...remotepolicy.Relay) *rig {
	t.Helper()
	auth, err := remoteca.Open(filepath.Join(t.TempDir(), "remote"))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{auth: auth, policy: remotepolicy.NewLive(remotepolicy.Policy{Relays: relays}), door: &door{listed: map[string]bool{}}, handler: &handler{entered: make(chan struct{}, 1), ended: make(chan struct{})}, audit: &audit{}}
	r.relay = &remoterelay.Server{Policy: r.policy.Load, Handler: r.handler, Audit: r.audit}
	admit := func(remoteca.Claims) (remotestate.Admission, error) {
		return remotestate.Admission{}, remotestate.ErrRevoked
	}
	r.cfg = remotessh.Config{Authority: auth, Admit: admit, Launcher: noLaunch{}, Audit: noAudit{}, Registry: remotessh.NewRegistry(), Credential: r.door, Relay: r.relay}
	return r
}

// lockedBuffer is a log destination a test reads while the server writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func (r *rig) serve(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- remotessh.Serve(ctx, l, r.cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	r.addr = l.Addr().String()
}

func (r *rig) dialAs(user string, k key) (*ssh.Client, error) {
	return ssh.Dial("tcp", r.addr, &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(k.signer)}, HostKeyCallback: ssh.FixedHostKey(r.auth.HostSigner().PublicKey()), Timeout: 5 * time.Second})
}

// dial connects k as the credential user and waits until the relay path
// holds want connections.
func (r *rig) dial(t *testing.T, k key, want int) *ssh.Client {
	t.Helper()
	c, err := r.dialAs(remoteproto.DoorUser, k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	r.waitLen(t, want)
	return c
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

var subsystem = ssh.Marshal(struct{ Name string }{webproto.RelaySubsystem})

// ask sends one request on its own channel, as a workspace front does.
func ask(c *ssh.Client, body string) (webproto.RelayReply, error) {
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		return webproto.RelayReply{}, err
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	if ok, err := ch.SendRequest("subsystem", true, subsystem); err != nil || !ok {
		return webproto.RelayReply{}, errors.Join(errors.New("subsystem refused"), err)
	}
	req := webproto.RelayRequest{Method: "POST", Path: "/v2/web/observe", Session: strings.Repeat("h", 43), Source: "192.0.2.7", Body: []byte(body)}
	if err := webproto.WriteRelayRequest(ch, req); err != nil {
		return webproto.RelayReply{}, err
	}
	_ = ch.CloseWrite()
	return webproto.ReadRelayReply(ch)
}

func mustAsk(t *testing.T, c *ssh.Client, body, relay string) {
	t.Helper()
	reply, err := ask(c, body)
	if err != nil || reply.Status != 200 || string(reply.Body) != "from "+relay+": "+body {
		t.Fatalf("ask: %+v %q %v", reply, reply.Body, err)
	}
}

// closedWithin reports whether the client's connection ended in time.
func closedWithin(c *ssh.Client, d time.Duration) bool {
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func rejection(err error) ssh.RejectionReason {
	var open *ssh.OpenChannelError
	if errors.As(err, &open) {
		return open.Reason
	}
	return 0
}
