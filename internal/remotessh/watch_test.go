package remotessh

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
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

func NewWatcher(t testing.TB, inner Launcher) *Watcher {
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
