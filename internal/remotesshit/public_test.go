package remotesshit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

var loopback = netip.MustParseAddr("127.0.0.1")

// fromListener's accepted connections report a chosen remote address: from,
// then with step the next address for each later accept.
type fromListener struct {
	net.Listener
	mu   sync.Mutex
	from netip.Addr
	step bool
}

type fromConn struct {
	net.Conn
	addr net.Addr
}

func (c fromConn) RemoteAddr() net.Addr { return c.addr }

func (l *fromListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	a := l.from
	if l.step {
		l.from = a.Next()
	}
	l.mu.Unlock()
	return fromConn{c, net.TCPAddrFromAddrPort(netip.AddrPortFrom(a, 40000))}, nil
}

func (l *fromListener) Set(a netip.Addr) { l.mu.Lock(); l.from = a; l.mu.Unlock() }

// Public makes the harness config the public listener's, with a fresh table.
func (h *Harness) Public() *remotelimit.Sources {
	h.Cfg.Public, h.Cfg.Sources = true, remotelimit.New(nil)
	return h.Cfg.Sources
}

// serve runs Serve with cfg on a loopback listener until the test ends;
// from, when set, names each accepted connection's source.
func serve(t *testing.T, cfg remotessh.Config, from *fromListener) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var served net.Listener = l
	if from != nil {
		from.Listener, served = l, from
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- remotessh.Serve(ctx, served, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return l.Addr().String()
}

// banner dials addr and reports whether the server sent its version line
// (false: closed with no byte). The connection stays open until the test ends.
func banner(t *testing.T, addr string) bool {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	switch {
	case err == nil && line == remotessh.ServerVersion+"\r\n":
		return true
	case line == "" && err != nil && !errors.Is(err, os.ErrDeadlineExceeded):
		return false
	}
	t.Fatalf("banner %q: %v", line, err)
	return false
}

// failAuth makes connections with a mismatched certificate until n were
// refused at authentication. One closed before its handshake (the server
// closes a refused connection before it releases its count) is retried.
func (h *Harness) failAuth(t *testing.T, addr string, n int) {
	t.Helper()
	for failed, tries := 0, 0; failed < n; tries++ {
		if tries > 2*n+10 {
			t.Fatalf("%d of %d connections reached authentication", failed, tries)
		}
		nc, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		counted := &countingConn{Conn: nc}
		c, _, _, err := ssh.NewClientConn(counted, addr, h.ClientConfig(remoteca.Principal(TestBench), ssh.PublicKeys(foreignKeySigner(t, h.Issued))))
		if err == nil {
			_ = c.Close()
			t.Fatal("a mismatched certificate authenticated")
		}
		_ = nc.Close()
		if counted.read.Load() > 0 { // the server sent its version: it was not gated
			failed++
		}
	}
}

// countingConn counts the bytes the client read.
type countingConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

// keptOpen ignores the SSH client's Close, so the caller can wait for the
// server to close the connection; the caller closes it itself.
type keptOpen struct{ countingConn }

func (*keptOpen) Close() error { return nil }

// waitBlocked waits until the table refuses a.
func waitBlocked(t *testing.T, s *remotelimit.Sources, a netip.Addr) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); s.Allow(a); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the source was never blocked")
		}
	}
}

func TestPublicBlockedSourceClosedBeforeHandshake(t *testing.T) {
	h := NewHarness(t, nil)
	sources := h.Public()
	for range remotelimit.MaxFailures {
		sources.Fail(loopback)
	}
	if banner(t, serve(t, h.Cfg, nil)) {
		t.Fatal("a blocked source got the server's version line")
	}
}

func TestPublicRefusesNonIPAddress(t *testing.T) {
	h := NewHarness(t, nil)
	h.Public()
	c, done := h.Pipe(t) // a socket pair: a unix address
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := c.Read(make([]byte, 1)); n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a unix-address connection read %d bytes: %v", n, err)
	}
	<-done
}

func TestPublicFailuresCount(t *testing.T) {
	for _, public := range []bool{true, false} {
		h := NewHarness(t, nil)
		var sources *remotelimit.Sources
		if public {
			sources = h.Public()
		}
		addr := serve(t, h.Cfg, nil)
		h.failAuth(t, addr, remotelimit.MaxFailures)
		if public {
			waitBlocked(t, sources, loopback)
		}
		if banner(t, addr) == public {
			t.Fatalf("public %v: the 11th connection after %d refused authentications", public, remotelimit.MaxFailures)
		}
		if !public {
			h.DialTCP(t, addr, CertSigner(t, h.Key, h.Issued)) // and still authenticates
		}
	}
}

// door is a fake key list naming one key, whose every answer is reply.
type door struct {
	fingerprint string
	reply       []byte
	oidc        bool
}

func (d door) Lookup(fingerprint string) (remotestate.Caller, bool) {
	return remotestate.Caller{Key: "alice-laptop", Principal: "alice"}, fingerprint == d.fingerprint
}

func (d door) Answer(context.Context, remotestate.Caller, string, string) ([]byte, uint32) {
	return d.reply, 1
}
func (d door) OIDC() bool { return d.oidc }
func (d door) AnswerOIDC(context.Context, string, remoteproto.DoorCommand, []byte) ([]byte, uint32) {
	return d.reply, 1
}

func refusal(code string) []byte {
	return []byte(`{"version":"1","operation":"key_credential","ok":false,"error":{"code":"` + code + `","message":"refused"}}` + "\n")
}

// withDoor serves the credential user from a door that lists the harness key.
func (h *Harness) withDoor(reply []byte) {
	h.Cfg.Credential = door{fingerprint: ssh.FingerprintSHA256(h.Key.PublicKey()), reply: reply}
}

func (h *Harness) dialDoor(t *testing.T, addr string) (*ssh.Client, error) {
	t.Helper()
	c, err := ssh.Dial("tcp", addr, h.ClientConfig(remotessh.CredentialUser, ssh.PublicKeys(h.Key)))
	if err == nil {
		t.Cleanup(func() { _ = c.Close() })
	}
	return c, err
}

// doorAnswer runs "read card" on a new door connection and returns its
// stdout; false when the connection was closed unanswered, which for a listed
// key never counts (the previous connection may still hold its source's
// door slot: the server closes before it releases).
func (h *Harness) doorAnswer(t *testing.T, addr string) ([]byte, bool) {
	t.Helper()
	c, err := h.dialDoor(t, addr)
	if err != nil {
		return nil, false
	}
	defer c.Close()
	s, err := c.NewSession()
	if err != nil {
		return nil, false
	}
	var exit *ssh.ExitError
	out, err := s.Output("read card")
	if !errors.As(err, &exit) {
		t.Fatalf("door exec: %q %v", out, err)
	}
	return out, true
}

func TestPublicDoorRefusalsCount(t *testing.T) {
	for code, counts := range map[string]bool{"invalid_request": true, "oidc_off": true, "invalid_token": true, "forbidden": false, "conflict": false, "unavailable": false} {
		h := NewHarness(t, nil)
		sources := h.Public()
		h.withDoor(refusal(code))
		addr := serve(t, h.Cfg, nil)
		for answered, tries := 0, 0; answered < remotelimit.MaxFailures; tries++ {
			if tries > 3*remotelimit.MaxFailures {
				t.Fatalf("%s: %d of %d connections answered", code, answered, tries)
			}
			if out, ok := h.doorAnswer(t, addr); ok {
				if !bytes.Equal(out, refusal(code)) {
					t.Fatalf("%s: %q", code, out)
				}
				answered++
			}
		}
		// The failure is recorded before the reply is written.
		if sources.Allow(loopback) == counts || banner(t, addr) == counts {
			t.Fatalf("%s: blocked %v, want %v", code, !sources.Allow(loopback), counts)
		}
	}
}

// Holders of a valid certificate cannot fill the host from the public side:
// authenticated or not, public connections stop at PublicMaxConnections, and
// a fleet connection is still admitted.
func TestPublicCannotFillFleet(t *testing.T) {
	h := NewHarness(t, nil)
	fleet := h.Cfg
	h.Public()
	public := serve(t, h.Cfg, &fromListener{from: netip.MustParseAddr("192.0.2.1"), step: true})
	other := serve(t, fleet, nil)
	signer := CertSigner(t, h.Key, h.Issued)
	held := 2 // unauthenticated, below
	for range remotessh.PublicMaxConnections - held {
		h.DialTCP(t, public, signer) // authenticated, no channel
	}
	for i := range held {
		if !banner(t, public) {
			t.Fatalf("unauthenticated public connection %d refused", i)
		}
	}
	if banner(t, public) {
		t.Fatal("a public connection past PublicMaxConnections got a version line")
	}
	h.DialTCP(t, other, signer)
	if !banner(t, other) {
		t.Fatal("an unauthenticated fleet connection was refused")
	}
}

func TestPublicFloodLeavesFleetSlots(t *testing.T) {
	h := NewHarness(t, nil)
	fleet := h.Cfg
	h.Public()
	public := serve(t, h.Cfg, &fromListener{from: netip.MustParseAddr("192.0.2.1"), step: true})
	other := serve(t, fleet, nil) // the same Registry
	for i := range remotessh.PublicMaxUnauthenticated {
		if !banner(t, public) {
			t.Fatalf("public connection %d refused", i)
		}
	}
	if banner(t, public) {
		t.Fatal("a public connection past PublicMaxUnauthenticated got a version line")
	}
	for i := range remotessh.MaxUnauthenticated - remotessh.PublicMaxUnauthenticated {
		if !banner(t, other) {
			t.Fatalf("fleet connection %d refused during a public flood", i)
		}
	}
	if banner(t, other) {
		t.Fatal("a fleet connection past MaxUnauthenticated got a version line")
	}
}

func TestPublicPerSourceUnauthenticated(t *testing.T) {
	h := NewHarness(t, nil)
	h.Public()
	one, two := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")
	from := &fromListener{from: one}
	addr := serve(t, h.Cfg, from)
	var held []net.Conn
	for range remotessh.PublicMaxUnauthenticatedPerSource {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
		if _, err := bufio.NewReader(c).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	if banner(t, addr) {
		t.Fatal("a third unauthenticated connection from one source got a version line")
	}
	from.Set(netip.MustParseAddr("192.0.2.2"))
	if !banner(t, addr) {
		t.Fatal("another source was refused")
	}
	from.Set(two)
	if !banner(t, addr) || !banner(t, addr) || banner(t, addr) { // an IPv6 /64 counts as one source
		t.Fatal("IPv6 per-source cap")
	}
	from.Set(netip.MustParseAddr("2001:db8::2"))
	if banner(t, addr) {
		t.Fatal("another address in the same /64 was not the same source")
	}
	// Closing one frees its slot (an early disconnect).
	_ = held[0].Close()
	from.Set(one)
	for deadline := time.Now().Add(5 * time.Second); !banner(t, addr); {
		if time.Now().After(deadline) {
			t.Fatal("a closed connection's per-source slot was never freed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// holdDoor opens a door connection and holds it: its session channel opens
// only once the connection took a credential slot.
func (h *Harness) holdDoor(t *testing.T, addr string) (*ssh.Client, bool) {
	t.Helper()
	c, err := h.dialDoor(t, addr)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.NewSession()
	return c, err == nil
}

func TestPublicDoorPerSource(t *testing.T) {
	h := NewHarness(t, nil)
	h.withDoor(refusal("forbidden"))
	h.Public()
	from := &fromListener{from: netip.MustParseAddr("192.0.2.1")}
	addr := serve(t, h.Cfg, from)
	if _, ok := h.holdDoor(t, addr); !ok {
		t.Fatal("the first door connection refused")
	}
	if _, ok := h.holdDoor(t, addr); ok {
		t.Fatal("a second concurrent door connection from one source was served")
	}
	from.Set(netip.MustParseAddr("192.0.2.2"))
	if _, ok := h.holdDoor(t, addr); !ok {
		t.Fatal("a door connection from another source refused")
	}
}

// An unlisted key with OIDC on proved nothing: each of its door connections
// counts, whether refused (forbidden, key not listed) or closed for want of
// its source's door slot. Each is recorded before the client sees the end.
func TestPublicUnlistedRefusalsCount(t *testing.T) {
	h := NewHarness(t, nil)
	sources := h.Public()
	h.Cfg.Credential = door{reply: refusal("forbidden"), oidc: true}
	addr := serve(t, h.Cfg, nil)
	for authed, tries := 0, 0; authed < remotelimit.MaxFailures; tries++ {
		if tries > 3*remotelimit.MaxFailures {
			t.Fatalf("%d of %d connections authenticated", authed, tries)
		}
		c, err := h.dialDoor(t, addr)
		if err != nil { // closed before its handshake: not counted
			continue
		}
		authed++
		if s, err := c.NewSession(); err == nil {
			if out, _ := s.Output("read card"); !bytes.Equal(out, refusal("forbidden")) {
				t.Fatalf("answer %q", out)
			}
		}
		_ = c.Close()
	}
	if sources.Allow(loopback) || banner(t, addr) {
		t.Fatal("an unlisted key's refusals did not block its source")
	}
}

func TestPublicDoorSlots(t *testing.T) {
	h := NewHarness(t, nil)
	h.withDoor(refusal("forbidden"))
	fleet := h.Cfg
	h.Public()
	// Each public connection from its own source: one source holds one slot.
	public := serve(t, h.Cfg, &fromListener{from: netip.MustParseAddr("192.0.2.1"), step: true})
	other := serve(t, fleet, nil)
	open := func(addr string) (*ssh.Client, bool) { return h.holdDoor(t, addr) }
	var first *ssh.Client
	for i := range remotessh.PublicMaxCredentialConns {
		c, ok := open(public)
		if !ok {
			t.Fatalf("public door connection %d refused", i)
		}
		first = c
	}
	if _, ok := open(public); ok {
		t.Fatal("a public door connection past PublicMaxCredentialConns was served")
	}
	for i := range remotessh.MaxCredentialConns - remotessh.PublicMaxCredentialConns {
		if _, ok := open(other); !ok {
			t.Fatalf("fleet door connection %d refused", i)
		}
	}
	if _, ok := open(other); ok {
		t.Fatal("a door connection past MaxCredentialConns was served")
	}
	_ = first.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := open(public); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a closed public door connection's slot was never freed")
		}
	}
}

// syncBuffer is a log destination the test may read while servers write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestBlockLoggedOnce(t *testing.T) {
	var logged syncBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h := NewHarness(t, nil)
	sources := h.Public()
	addr := serve(t, h.Cfg, nil)
	h.failAuth(t, addr, remotelimit.MaxFailures)
	waitBlocked(t, sources, loopback)
	for range 2 { // closed before the handshake: neither counts nor logs again
		if c, err := ssh.Dial("tcp", addr, h.ClientConfig(remoteca.Principal(TestBench), ssh.PublicKeys(h.Key))); err == nil {
			_ = c.Close()
			t.Fatal("a blocked source authenticated")
		}
	}
	const want = "remote public: blocked 127.0.0.1/32 for 10m after 10 failed authentications"
	out := logged.String()
	if strings.Count(out, "remote public:") != 1 || strings.Count(out, want+"\n") != 1 || strings.Contains(out, "127.0.0.1:") {
		t.Fatalf("log:\n%s", out)
	}
}

// A client that waits for its refused connection to close finds the failure
// already counted: the server records it before closing.
func TestPublicFailureCountedBeforeClose(t *testing.T) {
	h := NewHarness(t, nil)
	h.Public()
	addr := serve(t, h.Cfg, nil)
	for i := range remotelimit.MaxFailures {
		nc, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		// The client closes its connection when its handshake fails; keep
		// it open so the read below waits for the server's own close, which
		// comes only after the server counted the failure.
		counted := &keptOpen{countingConn{Conn: nc}}
		if c, _, _, err := ssh.NewClientConn(counted, addr, h.ClientConfig(remoteca.Principal(TestBench), ssh.PublicKeys(foreignKeySigner(t, h.Issued)))); err == nil {
			_ = c.Close()
			t.Fatal("a mismatched certificate authenticated")
		}
		if counted.read.Load() == 0 {
			t.Fatalf("connection %d was gated before %d failures", i+1, remotelimit.MaxFailures)
		}
		_ = nc.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.Copy(io.Discard, nc); errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, net.ErrClosed) {
			t.Fatalf("the server never closed refused connection %d: %v", i+1, err)
		}
		_ = nc.Close()
	}
	if banner(t, addr) {
		t.Fatalf("the connection after %d closed refusals got the server's version line", remotelimit.MaxFailures)
	}
}

// NoSweep leaves the lease sweep to another Serve on the same Registry.
func TestNoSweepLeavesSweepToOther(t *testing.T) {
	h := NewHarness(t, nil)
	cfg := h.Cfg
	cfg.NoSweep = true
	c := h.DialTCP(t, serve(t, cfg, nil), CertSigner(t, h.Key, h.Issued))
	h.Lease.Set(remotestate.ErrRevoked)
	if ClosedWithin(c, 3*remotessh.SweepInterval) {
		t.Fatal("a NoSweep Serve swept its connection")
	}
	serve(t, h.Cfg, nil) // sweeps the shared Registry
	if !ClosedWithin(c, 3*remotessh.SweepInterval) {
		t.Fatal("the other Serve did not sweep the connection")
	}
}
