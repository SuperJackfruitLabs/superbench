package workspaceops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacereclaim"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacerenew"
)

// remoteScopes records fences and lets a test look at the state each one saw.
type remoteScopes struct {
	mu      sync.Mutex
	fenced  []string
	onFence func()
	// fail, when set, decides each fence's outcome after it is recorded.
	fail func(id string) error
}

func (*remoteScopes) Create(string, string) (execution.Identity, error) {
	return execution.Identity{BootID: "test-boot", HostID: "test-host"}, nil
}
func (s *remoteScopes) Fence(e *execution.Execution) error {
	s.mu.Lock()
	s.fenced = append(s.fenced, e.ID)
	hook, fail := s.onFence, s.fail
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if fail != nil {
		return fail(e.ID)
	}
	return nil
}
func (*remoteScopes) Empty(*execution.Execution) error           { return nil }
func (*remoteScopes) Present(*execution.Execution) (bool, error) { return true, nil }
func (s *remoteScopes) fences() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.fenced...)
}

type remoteFixture struct {
	m      Manager
	scopes *remoteScopes
	token  string
	grant  remotestate.Grant
}

// newRemote is a ready workspace held by "worker" with a remote execution.
func newRemote(t *testing.T) *remoteFixture {
	t.Helper()
	m, r := fixture(t)
	create(t, m, r)
	s := &remoteScopes{}
	m.RemoteScopes = s
	held, err := m.Execute(context.Background(), request("lease"), 42)
	if err != nil {
		t.Fatal(err)
	}
	f := &remoteFixture{m: m, scopes: s, token: held.GrantToken}
	f.grant, err = f.remote(t).Grant(context.Background(), "card", f.token)
	if err != nil {
		t.Fatal(err)
	}
	if e := snapshot(t, m)[0].Lease.Execution; e == nil || e.Kind != execution.KindRemote {
		t.Fatal("remote execution not recorded", e)
	}
	return f
}

func (f *remoteFixture) remote(t *testing.T) remotestate.Manager {
	t.Helper()
	r, err := remotestate.ForStore(f.m.Store, f.scopes)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *remoteFixture) owned(op string) protocolv2.Request {
	if op == "run" {
		r := request(op)
		r.LeaseToken = f.token
		return r
	}
	return protocolv2.Request{Version: protocolv2.Version, Operation: op, Key: "card", LeaseToken: f.token}
}

func (f *remoteFixture) fencedOnce(t *testing.T) {
	t.Helper()
	if got := f.scopes.fences(); len(got) != 1 || got[0] != f.grant.Claims.ExecutionID {
		t.Fatal("remote scope fences", got)
	}
	if _, err := f.remote(t).Admit(f.grant.Claims); !errors.Is(err, remotestate.ErrRevoked) {
		t.Fatal("claims admitted after the lease moved", err)
	}
}

func TestRemoteExecutionFencedBeforeCheckpoint(t *testing.T) {
	f := newRemote(t)
	before := snapshot(t, f.m)[0].Workspace.Checkpoint
	f.scopes.onFence = func() {
		b := snapshot(t, f.m)[0]
		if b.Workspace.Checkpoint != nil && before != nil && b.Workspace.Checkpoint.Digest != before.Digest || b.Workspace.Pending != nil || b.Lease.Execution == nil {
			t.Error("checkpoint began before the remote scope was fenced")
		}
	}
	out, err := f.m.Execute(context.Background(), f.owned("checkpoint"), 42)
	if err != nil || out == nil {
		t.Fatal("checkpoint", err)
	}
	b := snapshot(t, f.m)[0]
	if b.Lease == nil || b.Lease.Execution != nil {
		t.Fatal("remote execution left on the lease", b.Lease)
	}
	f.fencedOnce(t)
}

func TestRemoteExecutionFencedBeforeRelease(t *testing.T) {
	f := newRemote(t)
	if _, err := f.m.Execute(context.Background(), f.owned("release"), 42); err != nil {
		t.Fatal("release", err)
	}
	if b := snapshot(t, f.m)[0]; b.Lease != nil {
		t.Fatal("lease not released", b.Lease)
	}
	f.fencedOnce(t)
}

func TestRemoteExecutionFencedByStopAndStopAdmin(t *testing.T) {
	f := newRemote(t)
	if _, err := f.m.Execute(context.Background(), f.owned("stop"), 42); err != nil {
		t.Fatal("stop", err)
	}
	if b := snapshot(t, f.m)[0]; b.Lease == nil || b.Lease.Execution != nil || !b.Lease.StopRequested {
		t.Fatal("stop left the remote execution", b.Lease)
	}
	f.fencedOnce(t)

	f = newRemote(t)
	admin := protocolv2.Request{Version: protocolv2.Version, Operation: "stop_admin", Key: "card"}
	out, err := f.m.Execute(context.Background(), admin, 42)
	if err != nil || out == nil || out.GrantToken == "" {
		t.Fatal("stop_admin", err)
	}
	if b := snapshot(t, f.m)[0]; b.Lease == nil || b.Lease.Execution != nil || !b.Lease.StopRequested {
		t.Fatal("stop_admin left the remote execution", b.Lease)
	}
	f.fencedOnce(t)
}

func TestRemoteFenceFailureRefusesTheOperation(t *testing.T) {
	f := newRemote(t)
	f.m.RemoteScopes = &failingScopes{}
	before := snapshot(t, f.m)
	for _, r := range []protocolv2.Request{f.owned("checkpoint"), f.owned("release"), f.owned("stop"), {Version: protocolv2.Version, Operation: "stop_admin", Key: "card"}} {
		out, err := f.m.Execute(context.Background(), r, 42)
		if !errors.Is(err, remotestate.ErrUnavailable) || !strings.Contains(err.Error(), "cgroup.kill refused") || out != nil {
			t.Fatal(r.Operation, "did not stop at the failed fence", err)
		}
		if after := snapshot(t, f.m); !reflect.DeepEqual(before, after) {
			t.Fatal(r.Operation, "changed the lease after a failed fence")
		}
	}
}

type failingScopes struct{ remoteScopes }

func (*failingScopes) Fence(*execution.Execution) error { return errors.New("cgroup.kill refused") }

func TestRunRefusedWhileRemoteExecution(t *testing.T) {
	f := newRemote(t)
	run := f.owned("run")
	run.Arguments = []string{"true"}
	if _, err := f.m.Execute(context.Background(), run, 42); err == nil {
		t.Fatal("run started beside a remote execution")
	}
	if e := snapshot(t, f.m)[0].Lease.Execution; e == nil || e.Kind != execution.KindRemote || e.ID != f.grant.Claims.ExecutionID || e.Phase != "running" {
		t.Fatal("run replaced the remote execution", e)
	}
}

func TestRenewAdminInvalidatesRemoteClaims(t *testing.T) {
	f := newRemote(t)
	admin := protocolv2.Request{Version: protocolv2.Version, Operation: "stop_admin", Key: "card"}
	if _, err := f.m.Execute(context.Background(), admin, 42); err != nil {
		t.Fatal(err)
	}
	repair, err := f.m.Store.WorkspaceRepair()
	if err != nil {
		t.Fatal(err)
	}
	renewed, err := workspacerenew.Manager{Prep: repair.Prep}.Renew("card", 0)
	if err != nil {
		t.Fatal(err)
	}
	old := f.grant.Claims
	if renewed.Lease.ID != old.LeaseID || renewed.Lease.Generation != old.Generation+1 {
		t.Fatal("renewal identity", renewed.Lease.ID, renewed.Lease.Generation)
	}
	r := f.remote(t)
	if _, err := r.Admit(old); !errors.Is(err, remotestate.ErrRevoked) {
		t.Fatal("old claims admitted after renew_admin", err)
	}
	g, err := r.Grant(context.Background(), "card", renewed.Lease.Token)
	if err != nil {
		t.Fatal(err)
	}
	if g.Claims.Generation != old.Generation+1 || g.Claims.LeaseID != old.LeaseID || g.Claims == old {
		t.Fatal("new grant claims", g.Claims)
	}
	sameIdentity := remoteca.Claims{BenchID: old.BenchID, Mode: "write", LeaseID: old.LeaseID, Generation: old.Generation, ExecutionID: g.Claims.ExecutionID}
	if _, err := r.Admit(sameIdentity); !errors.Is(err, remotestate.ErrRevoked) {
		t.Fatal("old generation admitted with the live execution", err)
	}
}

// countRemoteState counts every opening of the remote state manager, which
// is what takes the extra host-lock sessions, gate and Git-control recovery.
func countRemoteState(t *testing.T) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	real := remoteFor
	remoteFor = func(store bench.Store, scopes remotestate.Scopes) (remotestate.Manager, error) {
		calls.Add(1)
		return real(store, scopes)
	}
	t.Cleanup(func() { remoteFor = real })
	return &calls
}

// Without a remote execution, checkpoint, release, stop and stop_admin never
// open the remote state manager: remote access off costs them nothing.
func TestNoRemoteExecutionOpensNoRemoteState(t *testing.T) {
	m, r := fixture(t)
	create(t, m, r)
	s := &remoteScopes{}
	m.RemoteScopes = s
	calls := countRemoteState(t)
	owned := func(op, token string) protocolv2.Request {
		return protocolv2.Request{Version: protocolv2.Version, Operation: op, Key: "card", LeaseToken: token}
	}
	lease := func() string {
		held, err := m.Execute(context.Background(), request("lease"), 42)
		if err != nil {
			t.Fatal(err)
		}
		return held.GrantToken
	}
	token := lease()
	for _, op := range []string{"checkpoint", "release"} {
		if _, err := m.Execute(context.Background(), owned(op, token), 42); err != nil {
			t.Fatal(op, err)
		}
	}
	if _, err := m.Execute(context.Background(), owned("stop", lease()), 42); err != nil {
		t.Fatal("stop", err)
	}
	if _, err := m.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: "stop_admin", Key: "card"}, 42); err != nil {
		t.Fatal("stop_admin", err)
	}
	if n := calls.Load(); n != 0 || len(s.fences()) != 0 {
		t.Fatalf("remote state opened %d times, fences %v, with no remote execution", n, s.fences())
	}
}

// A remote execution is fenced whatever the activation says: one recorded
// before an operator turned remote access off is still fenced on release.
// workspaceops has no switch to consult, so this is the lease row alone.
func TestLeftoverRemoteExecutionIsStillFenced(t *testing.T) {
	f := newRemote(t)
	calls := countRemoteState(t)
	if _, err := f.m.Execute(context.Background(), f.owned("release"), 42); err != nil {
		t.Fatal("release", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("remote state opened %d times for one remote execution", n)
	}
	f.fencedOnce(t)
}

// watched turns on remote state for the fixture's bench with one open watch
// scope, as a connected watcher has. It makes <state>/remote, as the CA does.
func watched(t *testing.T, m Manager) (string, string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(m.Store.State, "remote"), 0700); err != nil {
		t.Fatal(err)
	}
	return openWatch(t, m)
}

// openWatch admits one more watcher of the fixture's bench and opens its scope.
func openWatch(t *testing.T, m Manager) (string, string) {
	t.Helper()
	r, err := remotestate.ForStore(m.Store, m.RemoteScopes)
	if err != nil {
		t.Fatal(err)
	}
	r.Grants, r.Watchers = remotegrant.NewCache(nil), true
	operator := remotestate.Caller{UID: 42}
	if _, err := r.AddGrant(operator, "alice", "", "card", time.Time{}); err != nil {
		t.Fatal(err)
	}
	w, err := r.WatchGrant(operator, "card", "alice")
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.Admit(w.Claims)
	if err == nil {
		a, err = r.OpenWatch(a, 7)
	}
	if err != nil {
		t.Fatal(err)
	}
	return a.BenchID, a.Execution.ID
}

// unseal lets the test's cleanup remove a tree an archive sealed read-only.
func unseal(t *testing.T, m Manager) {
	t.Cleanup(func() {
		_ = filepath.WalkDir(m.Store.Data, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return nil
		})
	})
}

func watcher(t *testing.T) (Manager, *remoteScopes, string, string) {
	t.Helper()
	m, r := fixture(t)
	create(t, m, r)
	unseal(t, m)
	s := &remoteScopes{}
	m.RemoteScopes = s
	id, scope := watched(t, m)
	return m, s, id, scope
}

func TestArchiveAndReclaimFenceWatchers(t *testing.T) {
	for _, op := range []string{"archive", "reclaim"} {
		t.Run(op, func(t *testing.T) {
			m, s, _, scope := watcher(t)
			before := snapshot(t, m)
			s.onFence = func() {
				if !reflect.DeepEqual(before, snapshot(t, m)) {
					t.Error(op, "changed the bench before its watchers were fenced")
				}
			}
			r := protocolv2.Request{Version: protocolv2.Version, Operation: op, Key: "card"}
			_, err := m.Execute(context.Background(), r, 42)
			if op == "archive" && err != nil {
				t.Fatal(op, err)
			}
			// The fixture is a legacy workspace, so reclaim itself is refused,
			// after the fence.
			if op == "reclaim" && !errors.Is(err, workspacereclaim.ErrLegacy) {
				t.Fatal(op, err)
			}
			if got := s.fences(); !reflect.DeepEqual(got, []string{scope}) {
				t.Fatal("watch scope fences", got)
			}
		})
		t.Run(op+"-refused", func(t *testing.T) {
			m, _, _, _ := watcher(t)
			m.RemoteScopes = &failingScopes{}
			before := snapshot(t, m)
			r := protocolv2.Request{Version: protocolv2.Version, Operation: op, Key: "card"}
			if out, err := m.Execute(context.Background(), r, 42); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "cgroup.kill refused") || out != nil {
				t.Fatal(op, "did not stop at the failed watcher fence", err)
			}
			if !reflect.DeepEqual(before, snapshot(t, m)) {
				t.Fatal(op, "changed the bench after a failed watcher fence")
			}
		})
	}
}

func TestIdleReclaimFencesWatchers(t *testing.T) {
	m, s, _, scope := watcher(t)
	before := snapshot(t, m)
	s.onFence = func() {
		if !reflect.DeepEqual(before, snapshot(t, m)) {
			t.Error("idle reclaim changed the bench before its watchers were fenced")
		}
	}
	if _, err := m.ReclaimIdle(context.Background(), "card", func(*model.Bench) error { return nil }); !errors.Is(err, workspacereclaim.ErrLegacy) {
		t.Fatal("idle reclaim", err)
	}
	if got := s.fences(); !reflect.DeepEqual(got, []string{scope}) {
		t.Fatal("watch scope fences", got)
	}
}

func TestFenceWatchersSkippedWithoutRemoteDir(t *testing.T) {
	m, r := fixture(t)
	create(t, m, r)
	unseal(t, m)
	m.RemoteScopes = &failingScopes{}
	calls := countRemoteState(t)
	if _, err := m.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: "archive", Key: "card"}, 42); err != nil {
		t.Fatal("archive", err)
	}
	if _, err := m.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: "reclaim", Key: "card"}, 42); !errors.Is(err, ErrConflict) {
		t.Fatal("reclaim", err)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("remote state opened %d times without <state>/remote", n)
	}
}

func TestReleaseDoesNotFenceWatchers(t *testing.T) {
	m, s, _, _ := watcher(t)
	held, err := m.Execute(context.Background(), request("lease"), 42)
	if err != nil {
		t.Fatal(err)
	}
	release := protocolv2.Request{Version: protocolv2.Version, Operation: "release", Key: "card", LeaseToken: held.GrantToken}
	if _, err := m.Execute(context.Background(), release, 42); err != nil {
		t.Fatal("release", err)
	}
	if got := s.fences(); len(got) != 0 {
		t.Fatal("release fenced watchers", got)
	}
}

func TestStopAndStopAdminDoNotFenceWatchers(t *testing.T) {
	for _, op := range []string{"stop", "stop_admin"} {
		m, s, _, _ := watcher(t)
		held, err := m.Execute(context.Background(), request("lease"), 42)
		if err != nil {
			t.Fatal(err)
		}
		r := protocolv2.Request{Version: protocolv2.Version, Operation: op, Key: "card", LeaseToken: held.GrantToken}
		if op == "stop_admin" {
			r.LeaseToken = ""
		}
		if _, err := m.Execute(context.Background(), r, 42); err != nil {
			t.Fatal(op, err)
		}
		if got := s.fences(); len(got) != 0 {
			t.Fatal(op, "fenced watchers", got)
		}
	}
}

// late opens a second watcher while the first watcher fence runs, as one
// admitted between that fence and the operation's mark would be, and records
// at every fence whether the bench was marked yet.
func late(t *testing.T, m Manager, s *remoteScopes, marked func(*model.Bench) bool) (*string, *[]bool) {
	t.Helper()
	var scope string
	var seen []bool
	s.onFence = func() {
		seen = append(seen, marked(&snapshot(t, m)[0]))
		if scope == "" {
			_, scope = openWatch(t, m)
		}
	}
	return &scope, &seen
}

func archived(b *model.Bench) bool  { return b.Workspace.Archive != nil }
func reclaimed(b *model.Bench) bool { return b.Workspace.Phase == "reclaimed" }

// fakeReclaim stands in for the fixed helper's reclaim, which this fixture
// (a legacy workspace, no installed helper) cannot run: it applies the idle
// condition, then commits the record reclaimed as the helper's last step does.
func fakeReclaim(t *testing.T) {
	t.Helper()
	real := reclaimWith
	reclaimWith = func(r workspacereclaim.Manager, ctx context.Context, key string) (*model.Bench, error) {
		rows, err := (bench.Store{State: r.State, Data: r.Data}).Snapshot(key)
		if err != nil {
			return nil, err
		}
		if r.Eligible != nil {
			if err := r.Eligible(&rows[0]); err != nil {
				return nil, err
			}
		}
		db, err := sql.Open("sqlite", "file:"+filepath.Join(r.State, "bench.db"))
		if err != nil {
			return nil, err
		}
		defer db.Close()
		if _, err = db.Exec(`UPDATE benches SET record=json_set(record, '$.Workspace.Phase', 'reclaimed', '$.ProjectID', 10007, '$.QuotaBytes', 1073741824, '$.QuotaInodes', 1000) WHERE key=?`, key); err != nil {
			return nil, err
		}
		rows, err = (bench.Store{State: r.State, Data: r.Data}).Snapshot(key)
		if err != nil {
			return nil, err
		}
		return &rows[0], nil
	}
	t.Cleanup(func() { reclaimWith = real })
}

// warned captures the post-commit fence log line.
func warned(t *testing.T) *[]string {
	t.Helper()
	var lines []string
	real := warn
	warn = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { warn = real })
	return &lines
}

type marking struct {
	run    func(m Manager) (*Result, error)
	marked func(*model.Bench) bool
}

func markings(t *testing.T) map[string]marking {
	op := func(name string) func(m Manager) (*Result, error) {
		return func(m Manager) (*Result, error) {
			return m.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: name, Key: "card"}, 42)
		}
	}
	return map[string]marking{
		"archive": {op("archive"), archived},
		"reclaim": {op("reclaim"), reclaimed},
		"idle": {func(m Manager) (*Result, error) {
			return m.ReclaimIdle(context.Background(), "card", func(*model.Bench) error { return nil })
		}, reclaimed},
	}
}

func fencesAgainAfterMark(t *testing.T, name string, k marking) {
	m, s, _, first := watcher(t)
	if name != "archive" {
		fakeReclaim(t)
	}
	calls := countRemoteState(t)
	second, seen := late(t, m, s, k.marked)
	out, err := k.run(m)
	if err != nil || out == nil || !k.marked(out.Workspace) || !k.marked(&snapshot(t, m)[0]) {
		t.Fatal(name, out, err)
	}
	if got := s.fences(); !reflect.DeepEqual(got, []string{first, *second}) {
		t.Fatal(name, "watch scope fences", got, "want", first, *second)
	}
	if !reflect.DeepEqual(*seen, []bool{false, true}) {
		t.Fatal(name, "marked at each fence", *seen)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("%s: FenceWatchers ran %d times", name, n)
	}
}

func TestArchiveFencesWatchersAgainAfterMark(t *testing.T) {
	fencesAgainAfterMark(t, "archive", markings(t)["archive"])
}

func TestReclaimFencesWatchersAgainAfterMark(t *testing.T) {
	for _, name := range []string{"reclaim", "idle"} {
		t.Run(name, func(t *testing.T) { fencesAgainAfterMark(t, name, markings(t)[name]) })
	}
}

// The operation has committed when the second fence runs: a failure there is
// logged, the operation's result stands, and the remote sweep is the backstop.
func TestSecondFenceFailureKeepsCompletedOp(t *testing.T) {
	for name, k := range markings(t) {
		t.Run(name, func(t *testing.T) {
			m, s, _, _ := watcher(t)
			if name != "archive" {
				fakeReclaim(t)
			}
			lines := warned(t)
			second, _ := late(t, m, s, k.marked)
			s.fail = func(id string) error {
				if id == *second {
					return errors.New("cgroup.kill refused")
				}
				return nil
			}
			out, err := k.run(m)
			if err != nil || out == nil || !k.marked(out.Workspace) || !k.marked(&snapshot(t, m)[0]) {
				t.Fatal(name, "not completed", out, err)
			}
			if len(*lines) != 1 || !strings.Contains((*lines)[0], "cgroup.kill refused") || !strings.Contains((*lines)[0], `"card"`) {
				t.Fatal(name, "fence failure not logged", *lines)
			}
		})
	}
}

func reclaiming(b *model.Bench) bool { return b.Workspace.Phase != "ready" }

// fakeFailedReclaim saves the reclaiming mark, as the reclaim does before
// it runs the fixed helper, and then fails as a failed helper would.
func fakeFailedReclaim(t *testing.T) {
	t.Helper()
	real := reclaimWith
	reclaimWith = func(r workspacereclaim.Manager, ctx context.Context, key string) (*model.Bench, error) {
		if r.Eligible != nil {
			rows, err := (bench.Store{State: r.State, Data: r.Data}).Snapshot(key)
			if err != nil {
				return nil, err
			}
			if err = r.Eligible(&rows[0]); err != nil {
				return nil, err
			}
		}
		db, err := sql.Open("sqlite", "file:"+filepath.Join(r.State, "bench.db"))
		if err != nil {
			return nil, err
		}
		defer db.Close()
		if _, err = db.Exec(`UPDATE benches SET record=json_set(record, '$.Workspace.Phase', 'reclaiming', '$.ProjectID', 10007, '$.QuotaBytes', 1073741824, '$.QuotaInodes', 1000) WHERE key=?`, key); err != nil {
			return nil, err
		}
		return nil, errors.New("fixed helper reclaim failed")
	}
	t.Cleanup(func() { reclaimWith = real })
}

// fakeFailedFreeze runs the real archive, which saves the archive mark, and
// then reports a failure as a failed freeze after that save would.
func fakeFailedFreeze(t *testing.T) {
	t.Helper()
	real := archiveWith
	archiveWith = func(s bench.Store, ctx context.Context, key string, grace time.Duration, check func(context.Context, *bench.Bench) error) (*bench.Bench, error) {
		b, err := real(s, ctx, key, grace, check)
		if err != nil {
			return b, err
		}
		return b, errors.New("applying the freeze failed")
	}
	t.Cleanup(func() { archiveWith = real })
}

// fencesAgainAfterFailure: the mark is saved and the operation then fails.
// Its error stands, and the watcher admitted in the window is still fenced.
func fencesAgainAfterFailure(t *testing.T, run func(Manager) (*Result, error), marked func(*model.Bench) bool, cause string) {
	t.Helper()
	m, s, _, first := watcher(t)
	lines := warned(t)
	second, seen := late(t, m, s, marked)
	if _, err := run(m); err == nil || !strings.Contains(err.Error(), cause) {
		t.Fatal("operation error not kept", err)
	}
	if !marked(&snapshot(t, m)[0]) {
		t.Fatal("mark not saved")
	}
	if got := s.fences(); !reflect.DeepEqual(got, []string{first, *second}) {
		t.Fatal("watch scope fences", got, "want", first, *second)
	}
	if !reflect.DeepEqual(*seen, []bool{false, true}) || len(*lines) != 0 {
		t.Fatal("marked at each fence", *seen, "log", *lines)
	}
}

func TestReclaimFencesWatchersAgainAfterFailedReclaim(t *testing.T) {
	for name, k := range markings(t) {
		if name == "archive" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			fakeFailedReclaim(t)
			fencesAgainAfterFailure(t, k.run, reclaiming, "fixed helper reclaim failed")
		})
	}
}

func TestArchiveFencesWatchersAgainAfterFailedFreeze(t *testing.T) {
	fakeFailedFreeze(t)
	fencesAgainAfterFailure(t, markings(t)["archive"].run, archived, "applying the freeze failed")
}

// A failed second fence after a failed operation is logged and never
// replaces the operation's own error.
func TestSecondFenceFailureKeepsTheOperationError(t *testing.T) {
	m, s, _, _ := watcher(t)
	fakeFailedReclaim(t)
	lines := warned(t)
	second, _ := late(t, m, s, reclaiming)
	s.fail = func(id string) error {
		if id == *second {
			return errors.New("cgroup.kill refused")
		}
		return nil
	}
	_, err := m.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: "reclaim", Key: "card"}, 42)
	if err == nil || !strings.Contains(err.Error(), "fixed helper reclaim failed") || strings.Contains(err.Error(), "cgroup.kill refused") {
		t.Fatal("operation error", err)
	}
	if len(*lines) != 1 || !strings.Contains((*lines)[0], "cgroup.kill refused") {
		t.Fatal("fence failure not logged", *lines)
	}
}
