package remotestate

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
)

// keyList lists alice and bob with the given "mode scope" grants ("bench" is
// the fixture's bench), turns the key list on and caches the key-list grants
// by "name mode scope".
func keyList(t *testing.T, f *fixture, grants map[string][]string) map[string]remotegrant.Grant {
	t.Helper()
	watching(t, f, "board=*")
	p := f.m.policy()
	for _, name := range []string{"alice", "bob"} {
		k := remotepolicy.Key{Name: name, Principal: name, Fingerprint: "SHA256:" + name}
		for _, g := range grants[name] {
			mode, scope, _ := strings.Cut(g, " ")
			if scope == "bench" {
				scope = "bench:" + f.record(t).Workspace.ID
			}
			s, err := benchlabels.ParseScope(scope)
			if err != nil {
				t.Fatal(err)
			}
			k.Grants = append(k.Grants, remotepolicy.KeyGrant{Mode: mode, Scope: s})
		}
		p.Keys = append(p.Keys, k)
	}
	f.m.Policy.Store(p)
	f.m.Keys = true
	gs := remotegrant.KeyListGrants(p, f.m.now())
	f.m.Grants.ReplaceKeyList(gs)
	out := map[string]remotegrant.Grant{}
	for _, g := range gs {
		scope := strings.Replace(g.Scope, f.record(t).Workspace.ID, "", 1)
		out[strings.TrimPrefix(g.CreatedBy, "keylist:")+" "+g.Mode+" "+strings.TrimSuffix(scope, ":")] = g
	}
	return out
}

// hold gives the lease to holder in place, as a release and an acquisition
// by holder would, keeping its ID so only the holder differs.
func (f *fixture) hold(t *testing.T, holder string) {
	t.Helper()
	f.raw(t, map[string]any{"$.Lease.Holder": holder})
}

func (f *fixture) keyWriter(t *testing.T, c Caller) Grant {
	t.Helper()
	g, err := f.m.KeyWriterGrant(context.Background(), c, "card")
	if err != nil {
		t.Fatal("key writer grant", err)
	}
	return g
}

// Review Focus 4: the lease must be held for the key's principal.
func TestKeyWriterGrantNeedsHolder(t *testing.T) {
	for name, tc := range map[string]struct {
		c      Caller
		key    string
		change func(*fixture)
		want   error
	}{
		"other-holder":  {c: alice, change: func(f *fixture) { f.hold(t, "bob") }, want: ErrNotHolder},
		"released":      {c: alice, change: func(f *fixture) { f.change(t, func(b *model.Bench) { b.Lease = nil }) }, want: ErrNotHolder},
		"unknown-bench": {c: alice, key: "nope", want: bench.ErrNotFound},
		"no-key":        {c: Caller{Principal: "alice"}, want: ErrForbidden},
		"keys-off":      {c: alice, change: func(f *fixture) { f.m.Keys = false }, want: ErrForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			keyList(t, f, map[string][]string{"alice": {"write bench"}})
			f.hold(t, "alice")
			if tc.change != nil {
				tc.change(f)
			}
			key := "card"
			if tc.key != "" {
				key = tc.key
			}
			before := f.record(t)
			if g, err := f.m.KeyWriterGrant(context.Background(), tc.c, key); !errors.Is(err, tc.want) || g != (Grant{}) {
				t.Fatal("not refused", g, err)
			}
			if len(f.scopes.log()) != 0 || !reflect.DeepEqual(before, f.record(t)) {
				t.Fatal("refusal had effects", f.scopes.log())
			}
		})
	}
	f := newFixture(t)
	gs := keyList(t, f, map[string][]string{"alice": {"write bench"}})
	f.hold(t, "alice")
	g := f.keyWriter(t, alice)
	b := f.record(t)
	want := remoteca.Claims{BenchID: b.Workspace.ID, Mode: "write", LeaseID: b.Lease.ID, Generation: b.Lease.Generation, ExecutionID: b.Lease.Execution.ID, GrantID: gs["alice write bench"].ID, Principal: "alice"}
	if g.Claims != want || g.Holder != "alice" || g.Key != "card" || g.WorkingDirectory != b.Path || want.GrantID == "" {
		t.Fatal("key writer claims", g, want)
	}
	if strings.Contains(g.Claims.GrantID+g.Claims.LeaseID+g.Claims.ExecutionID, f.token) {
		t.Fatal("token in claims")
	}
}

func TestKeyWriterGrantNeedsWriteGrant(t *testing.T) {
	f := newFixture(t)
	keyList(t, f, map[string][]string{"alice": {"read bench", "read label:board=a"}, "bob": {"write bench"}})
	f.add(t, operator, "alice", "", "card", time.Time{}) // socket grants are read-only
	f.hold(t, "alice")
	if _, err := f.m.KeyWriterGrant(context.Background(), alice, "card"); !errors.Is(err, ErrForbidden) {
		t.Fatal("read grants gave write", err)
	}
	if len(f.scopes.log()) != 0 || f.record(t).Lease.Execution != nil {
		t.Fatal("refusal had effects", f.scopes.log())
	}
	// Lowest ID wins among the owned write grants that cover the bench.
	gs := keyList(t, f, map[string][]string{"alice": {"write bench", "write label:board=a", "write label:board=b"}})
	low := gs["alice write bench"].ID
	if other := gs["alice write label:board=a"].ID; other < low {
		low = other
	}
	if g := f.keyWriter(t, alice); g.Claims.GrantID != low {
		t.Fatal("grant choice", g.Claims.GrantID, gs)
	}
}

func TestKeyWriterGrantSharesExecution(t *testing.T) {
	f := newFixture(t)
	keyList(t, f, map[string][]string{"alice": {"write bench"}})
	f.hold(t, "alice")
	socket := f.grant(t)
	key := f.keyWriter(t, alice)
	if key.Claims.ExecutionID != socket.Claims.ExecutionID || key.Claims.LeaseID != socket.Claims.LeaseID || f.scopes.creates() != 1 {
		t.Fatal("execution not shared", socket, key, f.scopes.log())
	}
	for _, c := range []remoteca.Claims{socket.Claims, key.Claims} {
		if _, err := f.m.Admit(c); err != nil {
			t.Fatal("admit", c, err)
		}
	}
}

// Fences run whatever the outcome: a refusal after the scope was created
// fences that scope and records nothing.
func TestKeyWriterGrantFencesOnLateFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		late func(*fixture)
		want error
	}{
		"grant-removed":  {late: func(f *fixture) { f.m.Grants.ReplaceKeyList(nil) }, want: ErrForbidden},
		"holder-changed": {late: func(f *fixture) { f.hold(t, "bob") }, want: ErrNotHolder},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			keyList(t, f, map[string][]string{"alice": {"write bench"}})
			f.hold(t, "alice")
			f.scopes.onCreate = func() { tc.late(f) }
			if g, err := f.m.KeyWriterGrant(context.Background(), alice, "card"); !errors.Is(err, tc.want) || g != (Grant{}) {
				t.Fatal("late failure not returned", g, err)
			}
			calls := f.scopes.log()
			if len(calls) != 2 || calls[1] != "fence:"+strings.TrimPrefix(calls[0], "create:") {
				t.Fatal("created scope not fenced", calls)
			}
			if e := f.record(t).Lease.Execution; e != nil {
				t.Fatal("execution recorded", e)
			}
		})
	}
}

// Review Focus 4: a key writer's claims die with the lease they name. A
// release fences the remote execution, then drops the lease (workspaceops
// tests the real operations end to end).
func TestKeyWriterClaimsRefusedAfterRelease(t *testing.T) {
	for name, change := range map[string]func(*model.Bench){
		"release":     nil,
		"renew_admin": func(b *model.Bench) { b.Lease.Generation++ },
		"stop":        func(b *model.Bench) { b.Lease.StopRequested = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			keyList(t, f, map[string][]string{"alice": {"write bench"}})
			f.hold(t, "alice")
			g := f.keyWriter(t, alice)
			a, err := f.m.Admit(g.Claims)
			if err != nil {
				t.Fatal("admit", err)
			}
			if change == nil {
				if err := f.m.Fence(context.Background(), "card", f.token, false); err != nil {
					t.Fatal(err)
				}
				change = func(b *model.Bench) { b.Lease = nil }
			}
			f.change(t, change)
			if _, err := f.m.Admit(g.Claims); !errors.Is(err, ErrRevoked) {
				t.Fatal("admitted after", name, err)
			}
			if _, err := f.m.SessionStarted(a, remoteschema.SessionRecord{Serial: 1, Kind: "shell"}); !errors.Is(err, ErrRevoked) {
				t.Fatal("session started after", name, err)
			}
		})
	}
}

// Ruling P1: Admit and SessionStarted share the key-writer re-check, and a
// key writer's session row keeps its grant and principal.
func TestKeyWriterAdmissionRechecksGrant(t *testing.T) {
	f := newFixture(t)
	gs := keyList(t, f, map[string][]string{"alice": {"write bench"}})
	f.hold(t, "alice")
	g := f.keyWriter(t, alice)
	a, err := f.m.Admit(g.Claims)
	if err != nil || a.Claims != g.Claims || a.Holder != "alice" || a.Access != "write" {
		t.Fatal("admit", a, err)
	}
	id, err := f.m.SessionStarted(a, remoteschema.SessionRecord{Serial: 3, Kind: "exec", CommandName: "git", Principal: "mallory"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.SessionEnded(id, 1, 2, "exit"); err != nil {
		t.Fatal(err)
	}
	s, err := f.m.Status("card", 10)
	if err != nil || len(s.Sessions) != 1 {
		t.Fatal("status", s, err)
	}
	if r := s.Sessions[0]; r.Access != "write" || r.GrantID != g.Claims.GrantID || r.Principal != "alice" {
		t.Fatal("key writer row", r)
	}
	refused := func(why string, c remoteca.Claims) {
		t.Helper()
		if _, err := f.m.Admit(c); !errors.Is(err, ErrRevoked) {
			t.Errorf("%s: Admit %v", why, err)
		}
		x := a
		x.Claims = c
		if _, err := f.m.SessionStarted(x, remoteschema.SessionRecord{Serial: 3, Kind: "shell"}); !errors.Is(err, ErrRevoked) {
			t.Errorf("%s: SessionStarted %v", why, err)
		}
	}
	half := g.Claims
	half.GrantID = ""
	refused("principal without grant", half)
	other := g.Claims
	other.Principal = "bob"
	refused("another principal", other)

	f.m.Grants.ReplaceKeyList(nil)
	refused("grant removed", g.Claims)
	f.m.Grants.ReplaceKeyList([]remotegrant.Grant{gs["alice write bench"]})
	f.m.Keys = false
	refused("keys off", g.Claims)
	f.m.Keys = true
	f.m.Policy.Store(remotepolicy.Policy{})
	f.m.Grants.ReplaceKeyList(remotegrant.KeyListGrants(f.m.policy(), f.m.now()))
	refused("key removed and reloaded", g.Claims)
	f.m.Grants.ReplaceKeyList([]remotegrant.Grant{gs["alice write bench"]})
	if _, err := f.m.Admit(g.Claims); err != nil {
		t.Fatal("restored", err)
	}
	f.hold(t, "bob")
	refused("holder changed", g.Claims)
	f.hold(t, "alice")
	if _, err := f.m.Admit(g.Claims); err != nil {
		t.Fatal("holder restored", err)
	}
	f.raw(t, map[string]any{"$.Lease.ID": strings.Repeat("e", 32)})
	refused("lease re-acquired by the same holder", g.Claims)
}

func TestSocketWriterAdmissionIgnoresGrants(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	for name, setup := range map[string]func(){
		"no cache":    func() {},
		"empty cache": func() { f.m.Grants, f.m.Keys = remotegrant.NewCache(nil), false },
	} {
		setup()
		a, err := f.m.Admit(g.Claims)
		if err != nil || a.Claims != g.Claims {
			t.Fatal(name, "admit", err)
		}
		if _, err := f.m.SessionStarted(a, remoteschema.SessionRecord{Serial: 1, Kind: "shell", GrantID: "x", Principal: "mallory"}); err != nil {
			t.Fatal(name, "session", err)
		}
	}
	s, err := f.m.Status("card", 10)
	if err != nil || len(s.Sessions) != 2 {
		t.Fatal("status", s, err)
	}
	for _, r := range s.Sessions {
		if r.Access != "write" || r.GrantID != "" || r.Principal != "" {
			t.Fatal("socket writer row", r)
		}
	}
}
