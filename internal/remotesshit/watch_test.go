package remotesshit

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

const TestGrant = "a1b2c3d4e5f60718293a4b5c6d7e8f90"

func ReadClaims() remoteca.Claims {
	return remoteca.Claims{BenchID: TestBench, Mode: "read", GrantID: TestGrant, Principal: "agentpod:watcher"}
}

// WatchLog is a fake WatchScopes: every scope it opens and closes, in order.
type WatchLog struct {
	mu             sync.Mutex
	opened, closed []string
}

func (w *WatchLog) OpenWatch(a remotestate.Admission, serial uint64) (remotestate.Admission, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	id := fmt.Sprintf("%032x", len(w.opened)+1)
	w.opened = append(w.opened, id)
	a.Execution = execution.Execution{ID: id, Kind: remotestate.KindWatch, Phase: "running"}
	return a, nil
}

func (w *WatchLog) CloseWatch(id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = append(w.closed, id)
	return nil
}

func (w *WatchLog) Scopes() (opened, closed []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.opened), slices.Clone(w.closed)
}

// WaitClosed waits until n scopes were closed.
func (w *WatchLog) WaitClosed(t *testing.T, n int, within time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if _, closed := w.Scopes(); len(closed) >= n {
			return closed
		}
		if time.Now().After(deadline) {
			opened, closed := w.Scopes()
			t.Fatalf("scopes opened %v closed %v, want %d closed", opened, closed, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Watcher is a harness that also admits ReadClaims, through its own fake
// grant, and serves them through Watch.
type Watcher struct {
	*Harness
	Grant       *Admitter
	Watch       *WatchLog
	WatchKey    ssh.Signer
	WatchIssued remoteca.Issued
}

func NewWatcher(t testing.TB, inner remotessh.Launcher) *Watcher {
	t.Helper()
	h := NewHarness(t, inner)
	h.Auth.AllowWatchers(true)
	w := &Watcher{Harness: h, Grant: &Admitter{claims: ReadClaims(), Root: h.Lease.Root}, Watch: &WatchLog{}, WatchKey: NewKey(t)}
	h.Cfg.Admit = func(c remoteca.Claims) (remotestate.Admission, error) {
		if c.Mode == "read" {
			return w.Grant.Admit(c)
		}
		return h.Lease.Admit(c)
	}
	h.Cfg.Watch = w.Watch
	issued, err := h.Auth.IssueWatcher(string(ssh.MarshalAuthorizedKey(w.WatchKey.PublicKey())), ReadClaims(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w.WatchIssued = issued
	return w
}

func (w *Watcher) WatchAuth(t testing.TB) ssh.AuthMethod {
	return ssh.PublicKeys(CertSigner(t, w.WatchKey, w.WatchIssued))
}

func (w *Watcher) ConnectWatcher(t *testing.T) (*ssh.Client, <-chan struct{}) {
	t.Helper()
	c, done, err := w.DialPipe(t, remoteca.Principal(TestBench), w.WatchAuth(t))
	if err != nil {
		t.Fatal(err)
	}
	return c, done
}

func TestReadCertificateRefusedWithoutWatch(t *testing.T) {
	w := NewWatcher(t, nil)
	w.Cfg.Watch = nil
	if _, _, err := w.DialPipe(t, remoteca.Principal(TestBench), w.WatchAuth(t)); err == nil {
		t.Fatal("a read certificate authenticated with no watch scopes")
	}
	if n := w.Grant.Count(); n != 0 {
		t.Fatalf("a refused read certificate was admitted %d times", n)
	}
	w.Cfg.Watch = w.Watch // positive control: the same certificate, with Watch
	if _, _, err := w.DialPipe(t, remoteca.Principal(TestBench), w.WatchAuth(t)); err != nil {
		t.Fatal(err)
	}
}

// Every session of one read connection runs in one watch scope, opened at
// the first accepted channel and closed exactly once when it ends.
func TestReadConnectionOneScope(t *testing.T) {
	w := NewWatcher(t, nil)
	c, done := w.ConnectWatcher(t)
	w.WaitRegistered(t, 1, 5*time.Second)
	if opened, _ := w.Watch.Scopes(); len(opened) != 0 {
		t.Fatalf("scope opened before a channel: %v", opened)
	}
	for i := range 3 {
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(i, err)
		}
		if err := s.Start("cat"); err != nil {
			t.Fatal(i, err)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); len(w.Launches.Started()) != 3; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("started %d sessions", len(w.Launches.Started()))
		}
	}
	opened, closed := w.Watch.Scopes()
	if len(opened) != 1 || len(closed) != 0 {
		t.Fatalf("scopes opened %v closed %v with three sessions", opened, closed)
	}
	for _, a := range w.Launches.Admissions() {
		if a.Access != "read" || a.Execution.ID != opened[0] || a.Execution.Kind != remotestate.KindWatch || a.Claims != ReadClaims() {
			t.Fatalf("a watcher session launched with %+v", a)
		}
	}
	_ = c.Close()
	<-done
	if _, closed = w.Watch.Scopes(); !slices.Equal(closed, opened) {
		t.Fatalf("closed %v, want exactly %v", closed, opened)
	}
	w.Log.WaitReasons(t, 3, "closed", 5*time.Second)
}

// Watchers have their own MaxWatchSessionsPerBench slots: a bench's writer
// sessions and watcher sessions never take each other's.
func TestWatchSessionLimitSeparateFromWriter(t *testing.T) {
	w := NewWatcher(t, nil)
	writer, _ := w.Connect(t)
	watcher, _ := w.ConnectWatcher(t)
	for _, x := range []struct {
		c     *ssh.Client
		limit int
	}{{writer, remotessh.MaxSessionsPerBench}, {watcher, remotessh.MaxWatchSessionsPerBench}} {
		for i := range x.limit {
			_, reqs, err := x.c.OpenChannel("session", nil)
			if err != nil {
				t.Fatalf("session %d: %v", i+1, err)
			}
			go ssh.DiscardRequests(reqs)
		}
	}
	if _, _, err := watcher.OpenChannel("session", nil); rejection(err) != ssh.ResourceShortage {
		t.Fatalf("9th watcher session: %v", err)
	}
	if _, _, err := writer.OpenChannel("session", nil); rejection(err) != ssh.ResourceShortage {
		t.Fatalf("9th writer session: %v", err)
	}
	if opened, _ := w.Watch.Scopes(); len(opened) != 1 {
		t.Fatalf("scopes %v", opened)
	}
}

// An admission whose access differs from the certificate's mode is refused:
// a read certificate never reaches a write session, nor a write one a read.
func TestAdmissionAccessMustMatchCertificate(t *testing.T) {
	w := NewWatcher(t, nil)
	grant := w.Cfg.Admit
	for _, flip := range []string{"write", ""} {
		w.Cfg.Admit = func(c remoteca.Claims) (remotestate.Admission, error) {
			a, err := grant(c)
			if c.Mode == "read" {
				a.Access = flip
			}
			return a, err
		}
		if _, _, err := w.DialPipe(t, remoteca.Principal(TestBench), w.WatchAuth(t)); err == nil {
			t.Fatalf("a read certificate admitted with access %q", flip)
		}
	}
	w.Cfg.Admit = func(c remoteca.Claims) (remotestate.Admission, error) {
		a, err := grant(c)
		a.Access = "read"
		return a, err
	}
	if _, _, err := w.DialPipe(t, remoteca.Principal(TestBench), w.CertAuth(t)); err == nil {
		t.Fatal("a write certificate admitted with access read")
	}
}
