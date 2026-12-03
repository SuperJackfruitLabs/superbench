package remotestate

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"

	_ "modernc.org/sqlite"
)

const suiteUID = 990

var (
	operator = Caller{UID: 1000}
	suite    = Caller{UID: suiteUID, Coordinator: "suite"}
)

func policy(t *testing.T, ceiling ...string) remotepolicy.Policy {
	t.Helper()
	c := remotepolicy.Coordinator{Name: "suite", UID: suiteUID, MaxGrantHours: 24}
	for _, s := range ceiling {
		sel, err := benchlabels.ParseSelector(s)
		if err != nil {
			t.Fatal(err)
		}
		c.Ceiling = append(c.Ceiling, sel)
	}
	return remotepolicy.Policy{Coordinators: []remotepolicy.Coordinator{c}}
}

// watching turns watchers on with an empty grant cache, and labels the
// fixture's bench board=a, card=c1 as the suite coordinator's uid.
func watching(t *testing.T, f *fixture, ceiling ...string) {
	t.Helper()
	f.m.Grants, f.m.Policy, f.m.Watchers = remotegrant.NewCache(nil), remotepolicy.NewLive(policy(t, ceiling...)), true
	f.raw(t, map[string]any{"$.Workspace.Labels": map[string]string{"board": "a", "card": "c1"}, "$.Workspace.LabelsBy": suiteUID})
}

// raw sets record fields in the database directly. Labels and the bench ID
// never change through the state's own updates; a bench created with other
// labels, or re-created under the same key, has them.
func (f *fixture) raw(t *testing.T, fields map[string]any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.store.State, "bench.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for path, v := range fields {
		value, err := json.Marshal(v)
		if err == nil {
			_, err = db.Exec(`UPDATE benches SET record=json_set(record, ?, json(?)) WHERE key='card'`, path, string(value))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) hours(n int) time.Time { return f.m.now().Add(time.Duration(n) * time.Hour) }

func (f *fixture) add(t *testing.T, c Caller, principal, scope, key string, expires time.Time) remotegrant.Grant {
	t.Helper()
	g, err := f.m.AddGrant(c, principal, scope, key, expires)
	if err != nil {
		t.Fatal("add grant", err)
	}
	return g
}

// stored reads remote_grants through the state's own transaction.
func (f *fixture) stored(t *testing.T) []remotegrant.Grant {
	t.Helper()
	var gs []remotegrant.Grant
	err := f.m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		var err error
		gs, err = remotegrant.Recent(tx, 100)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return gs
}

func TestCallerForPrefersCoordinator(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	operators := map[uint32]bool{suiteUID: true, 1000: true}
	if c, ok := f.m.CallerFor(suiteUID, operators); !ok || c != suite {
		t.Fatal("coordinator listing did not win", c, ok)
	}
	if c, ok := f.m.CallerFor(1000, operators); !ok || c != operator {
		t.Fatal("operator", c, ok)
	}
	if c, ok := f.m.CallerFor(suiteUID, nil); !ok || c != suite {
		t.Fatal("coordinator outside the operators", c, ok)
	}
	if _, ok := f.m.CallerFor(1001, operators); ok {
		t.Fatal("an unlisted uid became a caller")
	}
}

func TestAddGrantResolvesKeyAndCreatesReadGrantsOnly(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	id := f.record(t).Workspace.ID
	g := f.add(t, operator, "alice", "", "card", time.Time{})
	if g.Scope != "bench:"+id || g.Mode != remotegrant.ModeRead || g.CreatedBy != remotegrant.OperatorCreator(1000) || !g.ExpiresAt.IsZero() {
		t.Fatal("operator key grant", g)
	}
	// M3 creates read grants only: the API takes no mode, and every row and
	// cache entry it writes is "read".
	f.add(t, operator, "bob", "label:board=a", "", f.hours(1))
	for _, s := range f.stored(t) {
		if s.Mode != remotegrant.ModeRead {
			t.Fatal("a write grant was created", s)
		}
	}
	for _, c := range f.m.Grants.All() {
		if c.Mode != remotegrant.ModeRead {
			t.Fatal("a write grant was cached", c)
		}
	}
	for name, tc := range map[string]struct {
		principal, scope, key string
		want                  error
	}{
		"both":          {"alice", "bench:" + id, "card", remotegrant.ErrGrant},
		"neither":       {"alice", "", "", remotegrant.ErrGrant},
		"unknown-key":   {"alice", "", "other", bench.ErrNotFound},
		"bad-scope":     {"alice", "label:board=*", "", remotegrant.ErrGrant},
		"bad-principal": {"-alice", "", "card", remotegrant.ErrGrant},
	} {
		if _, err := f.m.AddGrant(operator, tc.principal, tc.scope, tc.key, time.Time{}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := len(f.stored(t)); n != 2 || len(f.m.Grants.All()) != 2 {
		t.Fatal("a refused add wrote a grant", n)
	}
}

func TestCoordinatorAddGrantRules(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=a")
	id := f.record(t).Workspace.ID
	refused := map[string]struct {
		scope, key string
		expires    time.Time
	}{
		"no-expiry":        {"", "card", time.Time{}},
		"past-expiry":      {"", "card", f.hours(-1)},
		"beyond-max-hours": {"", "card", f.hours(24).Add(time.Second)},
		"label-other":      {"label:board=b", "", f.hours(1)},
		"label-other-key":  {"label:card=c1", "", f.hours(1)},
		"unknown-bench-id": {"bench:" + strings.Repeat("0", 32), "", f.hours(1)},
	}
	for name, tc := range refused {
		if _, err := f.m.AddGrant(suite, "alice", tc.scope, tc.key, tc.expires); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if g := f.add(t, suite, "alice", "", "card", f.hours(24)); g.Scope != "bench:"+id || g.CreatedBy != remotegrant.CoordinatorCreator("suite") || !g.ExpiresAt.Equal(f.hours(24)) {
		t.Fatal("coordinator bench grant at max hours", g)
	}
	f.add(t, suite, "alice", "label:board=a", "", f.hours(8))
	f.add(t, suite, "dave", "bench:"+id, "", f.hours(8))

	// A bench outside the ceiling, or labelled by another uid, is refused.
	f.raw(t, map[string]any{"$.Workspace.Labels": map[string]string{"board": "b"}})
	if _, err := f.m.AddGrant(suite, "carol", "", "card", f.hours(1)); !errors.Is(err, ErrForbidden) {
		t.Fatal("bench outside the ceiling", err)
	}
	f.raw(t, map[string]any{"$.Workspace.Labels": map[string]string{"board": "a"}, "$.Workspace.LabelsBy": 1000})
	if _, err := f.m.AddGrant(suite, "carol", "", "card", f.hours(1)); !errors.Is(err, ErrForbidden) {
		t.Fatal("bench labelled by another uid", err)
	}
	// A caller naming a coordinator the policy does not list is refused.
	if _, err := f.m.AddGrant(Caller{UID: suiteUID, Coordinator: "gone"}, "carol", "label:board=a", "", f.hours(1)); !errors.Is(err, ErrForbidden) {
		t.Fatal("unlisted coordinator", err)
	}
	if n := len(f.stored(t)); n != 3 {
		t.Fatal("refused coordinator adds wrote rows", n)
	}

	// F15: a value wildcard in the ceiling admits any value of that key only.
	f.m.Policy.Store(policy(t, "board=*"))
	f.add(t, suite, "alice", "label:board=b", "", f.hours(1))
	if _, err := f.m.AddGrant(suite, "alice", "label:card=c1", "", f.hours(1)); !errors.Is(err, ErrForbidden) {
		t.Fatal("wildcard on another key", err)
	}
}

func TestCoordinatorCannotRemoveOperatorGrant(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=*")
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	own := f.add(t, suite, "alice", "", "card", f.hours(1))
	if _, err := f.m.RemoveGrant(suite, op.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("coordinator removed an operator grant", err)
	}
	if _, ok := f.m.Grants.Get(op.ID); !ok {
		t.Fatal("refused removal dropped the cached grant")
	}
	for _, s := range f.stored(t) {
		if !s.RemovedAt.IsZero() {
			t.Fatal("refused removal changed a row", s)
		}
	}
	if g, err := f.m.RemoveGrant(suite, own.ID); err != nil || g.ID != own.ID || g.RemovedAt.IsZero() {
		t.Fatal("coordinator removing its own grant", g, err)
	}
	if g, err := f.m.RemoveGrant(operator, op.ID); err != nil || g.ID != op.ID {
		t.Fatal("operator removing its grant", g, err)
	}
	if _, err := f.m.RemoveGrant(operator, op.ID); !errors.Is(err, remotegrant.ErrNotFound) {
		t.Fatal("second removal", err)
	}
	if len(f.m.Grants.All()) != 0 {
		t.Fatal("removed grants still cached", f.m.Grants.All())
	}
}

func TestListGrantsByCaller(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=*")
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	own := f.add(t, suite, "bob", "label:board=a", "", f.hours(1))
	other := f.add(t, operator, "carol", "label:board=z", "", time.Time{})
	ids := func(gs []remotegrant.Grant) string {
		var out []string
		for _, g := range gs {
			out = append(out, g.ID)
		}
		slices.Sort(out) // one fixed clock: oldest-first ties break by ID
		return strings.Join(out, ",")
	}
	want := func(gs ...remotegrant.Grant) string { return ids(gs) }
	if gs, err := f.m.ListGrants(operator, "", ""); err != nil || ids(gs) != want(op, own, other) {
		t.Fatal("operator list", gs, err)
	}
	if gs, err := f.m.ListGrants(suite, "", ""); err != nil || ids(gs) != want(own) {
		t.Fatal("coordinator sees only its own", gs, err)
	}
	if gs, err := f.m.ListGrants(operator, "", "card"); err != nil || ids(gs) != want(op, own) {
		t.Fatal("key filters to covering grants", gs, err)
	}
	if gs, err := f.m.ListGrants(operator, "alice", ""); err != nil || ids(gs) != want(op) {
		t.Fatal("principal filter", gs, err)
	}
	if _, err := f.m.ListGrants(operator, "", "other"); !errors.Is(err, bench.ErrNotFound) {
		t.Fatal("unknown key", err)
	}
}

// failWrites makes every state update roll back after its body ran.
func failWrites(f *fixture) {
	update := f.m.Prep.Update
	f.m.Prep.Update = func(change func(benchstate.Database, *sql.Tx) error) error {
		return update(func(rows benchstate.Database, tx *sql.Tx) error {
			if err := change(rows, tx); err != nil {
				return err
			}
			return errors.New("disk full")
		})
	}
}

func TestGrantCacheChangesOnlyAfterTheDatabase(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	kept := f.add(t, operator, "alice", "", "card", time.Time{})
	good := f.m
	failWrites(f)
	if _, err := f.m.AddGrant(operator, "bob", "", "card", time.Time{}); err == nil {
		t.Fatal("add reported success over a failed write")
	}
	if all := f.m.Grants.All(); len(all) != 1 || all[0] != kept {
		t.Fatal("cache changed after a failed add", all)
	}
	// A removal whose body ran is dropped from the cache whatever the write
	// reports: the caller cannot tell a rollback from a commit whose close
	// failed, and a missing cache entry only refuses (M1).
	if _, err := f.m.RemoveGrant(operator, kept.ID); err == nil {
		t.Fatal("remove reported success over a failed write")
	}
	if all := f.m.Grants.All(); len(all) != 0 {
		t.Fatal("a failed removal left the grant admitted", all)
	}
	f.m = good
	if s := f.stored(t); len(s) != 1 || s[0].ID != kept.ID || !s[0].RemovedAt.IsZero() {
		t.Fatal("rows changed after a failed write", s)
	}
	if g, err := f.m.RemoveGrant(operator, kept.ID); err != nil || g.ID != kept.ID {
		t.Fatal("retrying the removal", g, err)
	}
}

// M1: a removal that commits and then fails (Within returns db.Close's
// error) leaves no cached grant, and a retry that finds the row already
// removed (not_found) drops any cached copy too.
func TestRemovedGrantNeverStaysCached(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	g := f.add(t, operator, "alice", "", "card", time.Time{})
	good := f.m
	update := f.m.Prep.Update
	f.m.Prep.Update = func(change func(benchstate.Database, *sql.Tx) error) error {
		if err := update(change); err != nil {
			return err
		}
		return errors.New("close failed after commit")
	}
	if _, err := f.m.RemoveGrant(operator, g.ID); err == nil {
		t.Fatal("remove reported success over a failed close")
	}
	if _, ok := f.m.Grants.Get(g.ID); ok {
		t.Fatal("a committed removal left the grant cached")
	}
	f.m = good
	if s := f.stored(t); len(s) != 1 || s[0].RemovedAt.IsZero() {
		t.Fatal("the removal did not commit", s)
	}
	// The cache holds a grant the store already removed: the retry's
	// not_found drops it.
	f.m.Grants.Put(g)
	if _, err := f.m.RemoveGrant(operator, g.ID); !errors.Is(err, remotegrant.ErrNotFound) {
		t.Fatal("retry of a committed removal", err)
	}
	if _, ok := f.m.Grants.Get(g.ID); ok {
		t.Fatal("not_found left the grant cached")
	}
}

func TestCoordinatorCannotGrantHost(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=a")
	f.record(t)
	if _, err := f.m.AddGrant(suite, "alice", "host", "", f.hours(1)); !errors.Is(err, ErrHostScope) || !errors.Is(err, ErrForbidden) {
		t.Fatal("coordinator host grant", err)
	}
	for _, c := range []Caller{{Key: "k1", Principal: "alice"}, {Issuer: "acme", Principal: "acme:alice"}} {
		if _, err := f.m.AddGrant(c, "alice", "host", "", f.hours(1)); !errors.Is(err, ErrForbidden) {
			t.Fatal("key or issuer host grant", c, err)
		}
	}
	if n := len(f.stored(t)); n != 0 {
		t.Fatal("refused host grant wrote a row", n)
	}
	g := f.add(t, Caller{UID: 1000}, "alice", "host", "", f.hours(1))
	if g.Scope != "host" || g.CreatedBy != remotegrant.OperatorCreator(1000) || g.Mode != remotegrant.ModeRead {
		t.Fatal("operator host grant", g)
	}
}
