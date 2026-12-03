package remotestate

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/archivepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
)

func (f *fixture) watch(t *testing.T, c Caller, principal string) WatchGrant {
	t.Helper()
	w, err := f.m.WatchGrant(c, "card", principal)
	if err != nil {
		t.Fatal("watch grant", err)
	}
	return w
}

func (f *fixture) watchScopes(t *testing.T, benchID string) []remoteschema.WatchScope {
	t.Helper()
	var out []remoteschema.WatchScope
	err := f.m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		var err error
		out, err = remoteschema.WatchScopes(tx, benchID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// archive releases the lease and archives the bench through the store.
func (f *fixture) archive(t *testing.T) {
	t.Helper()
	f.change(t, func(b *model.Bench) { b.Lease = nil })
	if _, err := f.store.ArchiveWorkspaceContext(context.Background(), "card", archivepolicy.DefaultGrace, nil); err != nil {
		t.Fatal("archive", err)
	}
	if b := f.record(t); b.Workspace.Archive == nil {
		t.Fatal("not archived", b.Workspace.Phase)
	}
	t.Cleanup(func() { // an archive seals the tree read-only
		_ = filepath.WalkDir(f.store.Data, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return nil
		})
	})
}

func TestWatchGrantNeedsCoveringGrant(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	b := f.record(t)
	if _, err := f.m.WatchGrant(operator, "card", "alice"); !errors.Is(err, ErrForbidden) {
		t.Fatal("watch without a grant", err)
	}
	g := f.add(t, operator, "alice", "", "card", time.Time{})
	w := f.watch(t, operator, "alice")
	want := remoteca.Claims{BenchID: b.Workspace.ID, Mode: "read", GrantID: g.ID, Principal: "alice"}
	if w.Claims != want || w.Key != "card" || w.WorkingDirectory != b.Path || !w.GrantExpiresAt.IsZero() {
		t.Fatal("watch grant", w, want)
	}
	if _, err := f.m.WatchGrant(operator, "card", "bob"); !errors.Is(err, ErrForbidden) {
		t.Fatal("another principal", err)
	}
	if _, err := f.m.WatchGrant(operator, "other", "alice"); !errors.Is(err, bench.ErrNotFound) {
		t.Fatal("unknown key", err)
	}
	f.archive(t)
	if _, err := f.m.WatchGrant(operator, "card", "alice"); !errors.Is(err, ErrConflict) {
		t.Fatal("bench not watchable", err)
	}
	f.m.Watchers = false
	if _, err := f.m.WatchGrant(operator, "card", "alice"); !errors.Is(err, ErrUnavailable) {
		t.Fatal("watchers off", err)
	}
}

func TestWatchGrantNeedsNoLease(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	g := f.add(t, operator, "alice", "label:card=c1", "", f.hours(2))
	f.change(t, func(b *model.Bench) { b.Lease = nil })
	if w := f.watch(t, operator, "alice"); w.Claims.GrantID != g.ID || !w.GrantExpiresAt.Equal(f.hours(2)) {
		t.Fatal("released bench", w)
	}
}

func TestCoordinatorUsesOnlyOwnGrants(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=*")
	f.add(t, operator, "alice", "", "card", time.Time{})
	if _, err := f.m.WatchGrant(suite, "card", "alice"); !errors.Is(err, ErrForbidden) {
		t.Fatal("coordinator used an operator's grant", err)
	}
	own := f.add(t, suite, "alice", "label:board=a", "", f.hours(8))
	if w := f.watch(t, suite, "alice"); w.Claims.GrantID != own.ID {
		t.Fatal("coordinator's own grant", w)
	}
}

func TestAdmitWatcherIgnoresLeaseChanges(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	f.add(t, operator, "alice", "", "card", time.Time{})
	w := f.watch(t, operator, "alice")
	check := func(when string) {
		t.Helper()
		a, err := f.m.Admit(w.Claims)
		b := f.record(t)
		if err != nil || a.Key != "card" || a.BenchID != b.Workspace.ID || a.LayoutID != b.Workspace.ID || a.Root != b.Path || a.Claims != w.Claims || a.Access != "read" || a.Holder != "" || a.Execution != (execution.Execution{}) {
			t.Fatal(when, a, err)
		}
	}
	check("held")
	f.change(t, func(b *model.Bench) { b.Lease = nil })
	check("released")
	if _, err := f.store.AcquireWorkspaceContext(context.Background(), "card", "other"); err != nil {
		t.Fatal(err)
	}
	check("re-leased")
}

func TestAdmitWatcherRefusals(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=a")
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	coord := f.add(t, suite, "bob", "label:board=a", "", f.hours(2))
	byOp := f.watch(t, operator, "alice").Claims
	bySuite := f.watch(t, suite, "bob").Claims
	ready := f.record(t)
	admit := func(change func(*model.Bench), c remoteca.Claims) error {
		b := *ready
		w := *ready.Workspace
		b.Workspace = &w
		if change != nil {
			change(&b)
		}
		_, err := f.m.watched(benchstate.Database{"card": &b}, c)
		return err
	}
	for _, c := range []remoteca.Claims{byOp, bySuite} {
		if err := admit(nil, c); err != nil {
			t.Fatal("unchanged claims refused", c, err)
		}
	}
	claims := func(change func(*remoteca.Claims)) remoteca.Claims {
		c := byOp
		change(&c)
		return c
	}
	for name, tc := range map[string]struct {
		change func(*model.Bench)
		claims remoteca.Claims
	}{
		"archive":    {func(b *model.Bench) { b.Workspace.Archive = &model.WorkspaceArchive{} }, byOp},
		"reclaiming": {func(b *model.Bench) { b.Workspace.Phase = "reclaiming" }, byOp},
		"transfer":   {func(b *model.Bench) { b.Workspace.Transfer = &model.WorkspaceTransfer{} }, byOp},
		"repair":     {func(b *model.Bench) { b.Workspace.InitializationRepair = &model.WorkspaceInitializationRepair{} }, byOp},
		"incoming": {func(b *model.Bench) {
			b.Workspace.Phase, b.Workspace.TransferredFrom = "initializing", &model.WorkspaceTransferOrigin{}
		}, byOp},
		"no-workspace":     {func(b *model.Bench) { b.Workspace = nil }, byOp},
		"other-bench":      {nil, claims(func(c *remoteca.Claims) { c.BenchID = strings.Repeat("0", 32) })},
		"empty-bench":      {nil, claims(func(c *remoteca.Claims) { c.BenchID = "" })},
		"unknown-grant":    {nil, claims(func(c *remoteca.Claims) { c.GrantID = strings.Repeat("0", 32) })},
		"principal":        {nil, claims(func(c *remoteca.Claims) { c.Principal = "mallory" })},
		"grant-of-another": {nil, claims(func(c *remoteca.Claims) { c.GrantID = coord.ID })},
	} {
		if err := admit(tc.change, tc.claims); !errors.Is(err, ErrRevoked) {
			t.Errorf("%s admitted: %v", name, err)
		}
	}
	// Two records claiming one bench ID is never resolved by map order.
	twin := *ready
	twin.Key = "twin"
	if _, err := f.m.watched(benchstate.Database{"card": ready, "twin": &twin}, byOp); !errors.Is(err, ErrRevoked) {
		t.Error("duplicate bench ID admitted", err)
	}

	refused := func(name string, c remoteca.Claims) {
		t.Helper()
		if _, err := f.m.Admit(c); !errors.Is(err, ErrRevoked) {
			t.Errorf("%s admitted: %v", name, err)
		}
	}
	f.m.Policy.Store(remotepolicy.Policy{})
	refused("coordinator left the policy", bySuite)
	f.m.Policy.Store(policy(t, "board=z"))
	refused("ceiling no longer covers", bySuite)
	f.m.Policy.Store(policy(t, "board=a"))
	f.m.Watchers = false
	refused("watchers off", byOp)
	f.m.Watchers = true
	now := f.m.Now
	f.m.Now = func() time.Time { return now().Add(2 * time.Hour) }
	refused("expired", bySuite)
	f.m.Now = now
	if _, err := f.m.RemoveGrant(operator, op.ID); err != nil {
		t.Fatal(err)
	}
	refused("removed", byOp)
	if _, err := f.m.Admit(bySuite); err != nil {
		t.Fatal("live coordinator grant refused", err)
	}
	f.archive(t)
	refused("live record archived", bySuite)
}

// Review Focus 3: a reclaimed key re-created gets a new bench ID. Claims for
// the old ID never admit; a bench grant does not follow the key; an operator
// label grant covers the new bench and a coordinator's only if it labelled it.
func TestWatcherOfReclaimedBenchRefused(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "card=*")
	f.add(t, operator, "alice", "", "card", time.Time{})
	opLabel := f.add(t, operator, "bob", "label:card=c1", "", time.Time{})
	f.add(t, suite, "carol", "label:card=c1", "", f.hours(1))
	old := []remoteca.Claims{f.watch(t, operator, "alice").Claims, f.watch(t, operator, "bob").Claims, f.watch(t, suite, "carol").Claims}
	fresh, err := model.Nonce()
	if err != nil {
		t.Fatal(err)
	}
	// The state refuses a changed bench ID, so the reads see the key
	// re-created: a new ID, labelled by an operator uid.
	read := f.m.Prep.Read
	f.m.Prep.Read = func(fn func(benchstate.Database) error) error {
		return read(func(rows benchstate.Database) error {
			b := workspace.Clone(rows["card"])
			b.Workspace.ID, b.Workspace.LabelsBy = fresh, 1000
			return fn(benchstate.Database{"card": b})
		})
	}
	for _, c := range old {
		if _, err := f.m.Admit(c); !errors.Is(err, ErrRevoked) {
			t.Fatal("old bench claims admitted", c, err)
		}
	}
	if _, err := f.m.WatchGrant(operator, "card", "alice"); !errors.Is(err, ErrForbidden) {
		t.Fatal("bench grant followed the key", err)
	}
	if w := f.watch(t, operator, "bob"); w.Claims.GrantID != opLabel.ID || w.Claims.BenchID != fresh {
		t.Fatal("operator label grant on the re-created bench", w)
	}
	if _, err := f.m.WatchGrant(suite, "card", "carol"); !errors.Is(err, ErrForbidden) {
		t.Fatal("coordinator label grant covered a bench it did not label", err)
	}
}

func (f *fixture) opened(t *testing.T, principal string, serial uint64) Admission {
	t.Helper()
	a, err := f.m.Admit(f.watch(t, operator, principal).Claims)
	if err != nil {
		t.Fatal(err)
	}
	if a, err = f.m.OpenWatch(a, serial); err != nil {
		t.Fatal("open watch", err)
	}
	return a
}

func TestOpenAndCloseWatchScope(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	g := f.add(t, operator, "alice", "", "card", time.Time{})
	id := f.record(t).Workspace.ID
	a := f.opened(t, "alice", 7)
	e := a.Execution
	if e.ID == "" || e.Kind != KindWatch || e.Phase != "running" || e.Root != f.m.root() || e.BootID != "test-boot" || e.HostID != "test-host" || a.Access != "read" {
		t.Fatal("watch scope", a)
	}
	if got := f.scopes.log(); !reflect.DeepEqual(got, []string{"create:" + e.ID}) {
		t.Fatal("scope calls", got)
	}
	want := remoteschema.WatchScope{ID: e.ID, Key: "card", BenchID: id, GrantID: g.ID, Principal: "alice", Serial: 7, Root: e.Root, BootID: "test-boot", HostID: "test-host", CreatedAt: f.m.now()}
	if rows := f.watchScopes(t, id); len(rows) != 1 || rows[0] != want {
		t.Fatal("watch scope row", rows, want)
	}
	if b := f.record(t); b.Lease == nil || b.Lease.Execution != nil {
		t.Fatal("a watch scope touched the lease", b.Lease)
	}
	if err := f.m.CloseWatch(e.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.scopes.log(); !reflect.DeepEqual(got, []string{"create:" + e.ID, "fence:" + e.ID}) {
		t.Fatal("close scope calls", got)
	}
	if rows := f.watchScopes(t, ""); len(rows) != 0 {
		t.Fatal("watch scope row left", rows)
	}
	if err := f.m.CloseWatch(e.ID); err != nil || len(f.scopes.log()) != 2 {
		t.Fatal("closing an unknown scope", err, f.scopes.log())
	}

	// A writer admission never opens a watch scope.
	if _, err := f.m.OpenWatch(Admission{Key: "card", Access: "write", Claims: remoteca.Claims{BenchID: id, Mode: "write"}}, 8); !errors.Is(err, ErrConflict) {
		t.Fatal("writer admission opened a watch scope", err)
	}
	// Claims that stop qualifying between Admit and OpenWatch leave no row,
	// and the scope made for them is fenced.
	w, err := f.m.Admit(f.watch(t, operator, "alice").Claims)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.RemoveGrant(operator, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.OpenWatch(w, 9); !errors.Is(err, ErrRevoked) {
		t.Fatal("open after the grant was removed", err)
	}
	log := f.scopes.log()
	if len(log) != 4 || !strings.HasPrefix(log[2], "create:") || log[3] != "fence:"+strings.TrimPrefix(log[2], "create:") || len(f.watchScopes(t, "")) != 0 {
		t.Fatal("refused open", log)
	}
	// A failed close keeps the row, so a later fence still finds it.
	f.add(t, operator, "alice", "", "card", time.Time{})
	a = f.opened(t, "alice", 10)
	f.scopes.fail = errors.New("cgroup.kill refused")
	if err := f.m.CloseWatch(a.Execution.ID); !errors.Is(err, ErrUnavailable) || len(f.watchScopes(t, id)) != 1 {
		t.Fatal("failed close", err)
	}
}

func TestFenceWatchersKillsOnlyThatBench(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	f.add(t, operator, "alice", "", "card", time.Time{})
	id := f.record(t).Workspace.ID
	mine := []string{f.opened(t, "alice", 1).Execution.ID, f.opened(t, "alice", 2).Execution.ID}
	other := remoteschema.WatchScope{ID: strings.Repeat("e", 32), Key: "other", BenchID: strings.Repeat("f", 32), GrantID: strings.Repeat("1", 32), Principal: "bob", Serial: 3, Root: f.m.root(), BootID: "test-boot", HostID: "test-host", CreatedAt: f.m.now()}
	if err := f.m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error { return remoteschema.InsertWatchScope(tx, other) }); err != nil {
		t.Fatal(err)
	}
	fences := func() (out []string) {
		for _, c := range f.scopes.log() {
			if id, ok := strings.CutPrefix(c, "fence:"); ok {
				out = append(out, id)
			}
		}
		return out
	}
	f.scopes.fail = errors.New("cgroup.kill refused")
	if err := f.m.FenceWatchers(id); !errors.Is(err, ErrUnavailable) || len(f.watchScopes(t, id)) != 2 {
		t.Fatal("a failed fence dropped rows", err)
	}
	f.scopes.fail = nil
	before := len(fences())
	if err := f.m.FenceWatchers(id); err != nil {
		t.Fatal(err)
	}
	if got := fences()[before:]; !reflect.DeepEqual(got, mine) {
		t.Fatal("fenced", got, "want", mine)
	}
	if rows := f.watchScopes(t, ""); len(rows) != 1 || rows[0] != other {
		t.Fatal("rows after fencing one bench", rows)
	}
	if err := f.m.FenceWatchers(""); err != nil {
		t.Fatal(err)
	}
	if got := fences(); got[len(got)-1] != other.ID || len(f.watchScopes(t, "")) != 0 {
		t.Fatal("fence all", got)
	}
	// Fencing watchers never touches the writer's remote execution.
	if b := f.record(t); b.Lease == nil || b.Lease.Holder != "worker" {
		t.Fatal("lease changed", b.Lease)
	}
}

// F27: a watcher's session row is admitted against its grant, not a lease,
// and names its access, grant and principal from the claims, whatever the
// record said; a watcher whose grant is gone starts no row.
func TestWatcherSessionStartedNamesWho(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	g := f.add(t, operator, "alice", "", "card", time.Time{})
	a := f.opened(t, "alice", 7)
	id, err := f.m.SessionStarted(a, remoteschema.SessionRecord{Serial: 7, Kind: "exec", CommandName: "git", Access: "write", Principal: "mallory"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.SessionEnded(id, 1, 2, "exit"); err != nil {
		t.Fatal(err)
	}
	s, err := f.m.Status("card", 10)
	if err != nil || len(s.Sessions) != 1 {
		t.Fatal("status", s.Sessions, err)
	}
	if r := s.Sessions[0]; r.Access != "read" || r.GrantID != g.ID || r.Principal != "alice" || r.Key != "card" {
		t.Fatal("watcher row", r)
	}
	if _, err := f.m.RemoveGrant(operator, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.SessionStarted(a, remoteschema.SessionRecord{Serial: 7, Kind: "shell"}); !errors.Is(err, ErrRevoked) {
		t.Fatal("a removed grant started a session row", err)
	}
}

// A web session's content scope is a watch scope with serial 0 that names
// the session; FenceWebSession fences only that session's scopes, and a
// grant change still fences it as any watcher's.
func TestOpenWebWatchAndFenceWebSession(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	g := f.add(t, operator, "alice", "", "card", time.Time{})
	id := f.record(t).Workspace.ID
	admit := func() Admission {
		t.Helper()
		a, err := f.m.Admit(f.watch(t, operator, "alice").Claims)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if _, err := f.m.OpenWebWatch(admit(), ""); !errors.Is(err, ErrConflict) || len(f.scopes.log()) != 0 {
		t.Fatal("a web scope without a session", err, f.scopes.log())
	}
	web, err := f.m.OpenWebWatch(admit(), "session-1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.m.OpenWebWatch(admit(), "session-2")
	if err != nil {
		t.Fatal(err)
	}
	ssh := f.opened(t, "alice", 4)
	want := remoteschema.WatchScope{ID: web.Execution.ID, Key: "card", BenchID: id, GrantID: g.ID, Principal: "alice", Serial: 0, Root: f.m.root(), BootID: "test-boot", HostID: "test-host", CreatedAt: f.m.now(), WebSession: "session-1"}
	rows := f.watchScopes(t, id)
	if len(rows) != 3 || rows[0] != want && rows[1] != want && rows[2] != want || web.Execution.Kind != KindWatch || web.Access != "read" {
		t.Fatal("web scope rows", rows)
	}
	if err := f.m.FenceWebSession("session-1"); err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for _, r := range f.watchScopes(t, "") {
		left[r.ID] = true
	}
	if len(left) != 2 || !left[other.Execution.ID] || !left[ssh.Execution.ID] || !slices.Contains(f.scopes.log(), "fence:"+web.Execution.ID) {
		t.Fatal("fence one web session", left, f.scopes.log())
	}
	if err := f.m.FenceWebSession("unknown"); err != nil || len(f.watchScopes(t, "")) != 2 {
		t.Fatal("fence an unknown session", err)
	}
	// Removing the grant refuses a new web scope, as it does a watcher's.
	// RemoveGrant fences nothing; FenceWatchers (start, archive, reclaim)
	// fences web scopes with the watchers'. The web reader itself closes a
	// scope whose grant is gone (internal/webread).
	a := admit()
	if _, err := f.m.RemoveGrant(operator, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.OpenWebWatch(a, "session-3"); !errors.Is(err, ErrRevoked) {
		t.Fatal("web scope after the grant was removed", err)
	}
	if err := f.m.FenceWatchers(id); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.scopes.log(), "fence:"+other.Execution.ID) || !slices.Contains(f.scopes.log(), "fence:"+ssh.Execution.ID) || len(f.watchScopes(t, "")) != 0 {
		t.Fatal("web scope not fenced with the grant", f.scopes.log())
	}
}
