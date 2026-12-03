package remotestate

import (
	"errors"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

var (
	alice = Caller{Key: "alice", Principal: "alice"}
	bob   = Caller{Key: "bob", Principal: "bob"}
)

// withKeys lists alice (read board=a) and bob (no grants) beside the suite
// coordinator, turns the key list on and caches the key-list grants.
func withKeys(t *testing.T, f *fixture) []remotegrant.Grant {
	t.Helper()
	watching(t, f, "board=*")
	scope, err := benchlabels.ParseScope("label:board=a")
	if err != nil {
		t.Fatal(err)
	}
	p := f.m.policy()
	p.Keys = []remotepolicy.Key{
		{Name: "alice", Principal: "alice", Fingerprint: "SHA256:alice", Grants: []remotepolicy.KeyGrant{{Mode: "read", Scope: scope}}},
		{Name: "bob", Principal: "bob", Fingerprint: "SHA256:bob"},
	}
	f.m.Policy.Store(p)
	f.m.Keys = true
	gs := remotegrant.KeyListGrants(p, f.m.now())
	f.m.Grants.ReplaceKeyList(gs)
	return gs
}

func TestKeyCallerOwns(t *testing.T) {
	f := newFixture(t)
	gs := withKeys(t, f)
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	co := f.add(t, suite, "alice", "label:board=a", "", f.hours(1))
	if !alice.owns(gs[0]) || !alice.owns(op) {
		t.Fatal("key does not own its own or an operator grant for its principal")
	}
	if alice.owns(co) {
		t.Fatal("key owns a coordinator grant")
	}
	if bob.owns(gs[0]) {
		t.Fatal("key owns another key's grant")
	}
	if bob.owns(op) {
		t.Fatal("key owns an operator grant of another principal")
	}
	if operator.owns(gs[0]) || !operator.owns(op) || !operator.owns(co) {
		t.Fatal("operator owns a key-list grant (P28) or lost a socket grant")
	}
}

func TestWatchGrantForKeyCaller(t *testing.T) {
	f := newFixture(t)
	gs := withKeys(t, f)
	b := f.record(t)
	w := f.watch(t, alice, "alice")
	if want := (remoteca.Claims{BenchID: b.Workspace.ID, Mode: "read", GrantID: gs[0].ID, Principal: "alice"}); w.Claims != want || !w.GrantExpiresAt.IsZero() {
		t.Fatal("key-list watch grant", w, want)
	}
	if _, err := f.m.WatchGrant(alice, "card", "bob"); !errors.Is(err, ErrForbidden) {
		t.Fatal("key watched as another principal", err)
	}
	if _, err := f.m.WatchGrant(operator, "card", "alice"); !errors.Is(err, ErrForbidden) {
		t.Fatal("operator watch used a key-list grant (P28)", err)
	}
	if _, err := f.m.WatchGrant(bob, "card", "bob"); !errors.Is(err, ErrForbidden) {
		t.Fatal("key with no grants", err)
	}
	op := f.add(t, operator, "bob", "", "card", time.Time{})
	if w := f.watch(t, bob, "bob"); w.Claims.GrantID != op.ID {
		t.Fatal("operator socket grant not used", w)
	}
	f.m.Grants.ReplaceKeyList(nil)
	f.add(t, suite, "alice", "label:board=a", "", f.hours(1))
	if _, err := f.m.WatchGrant(alice, "card", "alice"); !errors.Is(err, ErrForbidden) {
		t.Fatal("coordinator grant used by a key", err)
	}
}

func TestKeyCallerCannotAddOrRemove(t *testing.T) {
	f := newFixture(t)
	gs := withKeys(t, f)
	if _, err := f.m.AddGrant(alice, "alice", "label:board=a", "", f.hours(1)); !errors.Is(err, ErrForbidden) {
		t.Fatal("key added a grant", err)
	}
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	if _, err := f.m.RemoveGrant(alice, op.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("key removed a grant", err)
	}
	before := len(f.stored(t))
	for _, c := range []Caller{operator, suite, alice} {
		if _, err := f.m.RemoveGrant(c, gs[0].ID); !errors.Is(err, ErrForbidden) {
			t.Fatal("key-list grant removed", c, err)
		}
	}
	if _, ok := f.m.Grants.Get(gs[0].ID); !ok || len(f.stored(t)) != before {
		t.Fatal("refusals touched state")
	}
	if _, ok := f.m.Grants.Get(op.ID); !ok || len(f.m.Grants.All()) != 2 {
		t.Fatal("the key's refused removal dropped a cache entry")
	}
}

func TestListGrantsHidesKeyList(t *testing.T) {
	f := newFixture(t)
	withKeys(t, f)
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	got, err := f.m.ListGrants(operator, "", "")
	if err != nil || len(got) != 1 || got[0].ID != op.ID {
		t.Fatal("operator list", got, err)
	}
	if got, _ = f.m.ListGrants(operator, "alice", "card"); len(got) != 1 {
		t.Fatal("key-list grant listed by key", got)
	}
}

func TestLookup(t *testing.T) {
	f := newFixture(t)
	withKeys(t, f)
	if c, ok := f.m.Lookup("SHA256:alice"); !ok || c != alice {
		t.Fatal("listed", c, ok)
	}
	if _, ok := f.m.Lookup("SHA256:nobody"); ok {
		t.Fatal("unknown fingerprint")
	}
	f.m.Keys = false
	if _, ok := f.m.Lookup("SHA256:alice"); ok {
		t.Fatal("lookup with the switch off")
	}
}

func TestPolicyReadThroughLive(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=a")
	g := f.add(t, suite, "alice", "label:board=a", "", f.hours(1))
	w := f.watch(t, suite, "alice")
	if _, err := f.m.Admit(w.Claims); err != nil {
		t.Fatal("admit", err)
	}
	f.m.Policy.Store(remotepolicy.Policy{})
	if _, err := f.m.WatchGrant(suite, "card", "alice"); !errors.Is(err, ErrForbidden) {
		t.Fatal("watch grant after coordinator left", err)
	}
	if _, err := f.m.Admit(w.Claims); !errors.Is(err, ErrRevoked) {
		t.Fatal("admit after coordinator left", err, g.ID)
	}
}

func TestReloadPolicyReplacesKeyListGrants(t *testing.T) {
	f := newFixture(t)
	old := withKeys(t, f)
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	next := remotepolicy.Policy{Coordinators: f.m.policy().Coordinators, Keys: []remotepolicy.Key{{Name: "bob", Principal: "bob", Fingerprint: "SHA256:bob", Grants: f.m.policy().Keys[0].Grants}}}
	if err := f.m.ReloadPolicy(next); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.m.Lookup("SHA256:alice"); ok {
		t.Fatal("removed key still listed")
	}
	if c, ok := f.m.Lookup("SHA256:bob"); !ok || c != bob {
		t.Fatal("new key not listed", c, ok)
	}
	want := remotegrant.KeyListGrants(next, f.m.now())
	if _, ok := f.m.Grants.Get(old[0].ID); ok {
		t.Fatal("old key-list grant still cached")
	}
	if g, ok := f.m.Grants.Get(want[0].ID); !ok || g != want[0] {
		t.Fatal("new key-list grant not cached", g, ok)
	}
	if _, ok := f.m.Grants.Get(op.ID); !ok {
		t.Fatal("operator grant dropped by a reload")
	}
	f.m.Keys = false
	if err := f.m.ReloadPolicy(next); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.m.Grants.Get(want[0].ID); ok || len(f.m.Grants.All()) != 1 {
		t.Fatal("key-list grants cached with the switch off", f.m.Grants.All())
	}
}

func TestReloadPolicyUnavailable(t *testing.T) {
	f := newFixture(t)
	withKeys(t, f)
	before := f.m.policy()
	m := f.m
	m.Grants = nil
	if err := m.ReloadPolicy(remotepolicy.Policy{}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("reload without a cache", err)
	}
	if got := f.m.policy(); len(got.Keys) != len(before.Keys) {
		t.Fatal("refused reload changed the policy", got)
	}
	m = f.m
	m.Policy = nil
	if err := m.ReloadPolicy(remotepolicy.Policy{}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("reload without a live policy", err)
	}
}

func TestReadGrantsAreTheKeysWatchGrants(t *testing.T) {
	f := newFixture(t)
	gs := withKeys(t, f)
	op := f.add(t, operator, "alice", "", "card", time.Time{})
	// A coordinator's grant for alice and an operator's for bob are not alice's key's.
	f.add(t, suite, "alice", "label:board=a", "", f.hours(1))
	f.add(t, operator, "bob", "", "card", time.Time{})
	got, err := f.m.ReadGrants(alice)
	ids := map[string]bool{}
	for _, g := range got {
		ids[g.ID] = alice.owns(g) && g.Mode == remotegrant.ModeRead
	}
	if err != nil || len(got) != 2 || !ids[gs[0].ID] || !ids[op.ID] {
		t.Fatal("alice's read grants", got, err)
	}
	f.m.Grants = nil
	if _, err := f.m.ReadGrants(alice); err == nil {
		t.Fatal("read grants without a cache")
	}
}
