package remotestate

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

const (
	acmeRule  = "issuer:acme/0123456789abcdef"
	acmeRule2 = "issuer:acme/fedcba9876543210"
	otherRule = "issuer:other/0123456789abcdef"
)

var acmeAlice = Caller{Issuer: "acme", Principal: "acme:alice"}

// issuers lists acme (two rules) and other (one) beside the suite
// coordinator and turns remote_oidc on.
func issuers(t *testing.T, f *fixture) {
	t.Helper()
	watching(t, f, "board=*")
	p := f.m.policy()
	p.Issuers = []remotepolicy.Issuer{
		{Name: "acme", Rules: []remotepolicy.Rule{{ID: "0123456789abcdef"}, {ID: "fedcba9876543210"}}},
		{Name: "other", Rules: []remotepolicy.Rule{{ID: "0123456789abcdef"}}},
	}
	f.m.Policy.Store(p)
	f.m.OIDC = true
}

// earned is the grant a token earns under creator: "mode scope" ("bench" is
// the fixture's bench), expiring after minutes.
func (f *fixture) earned(t *testing.T, creator, principal, grant string, minutes int) remotegrant.Grant {
	t.Helper()
	mode, s, _ := strings.Cut(grant, " ")
	if s == "bench" {
		s = "bench:" + f.record(t).Workspace.ID
	}
	scope, err := remotegrant.ParseScope(s)
	if err != nil {
		t.Fatal(err)
	}
	return remotegrant.IssuerGrant(creator, principal, mode, scope, f.m.now().Add(time.Duration(minutes)*time.Minute))
}

func TestOIDCCallerOwnsOnlyItsIssuer(t *testing.T) {
	f := newFixture(t)
	gs := keyList(t, f, map[string][]string{"alice": {"read bench"}})
	own := f.earned(t, acmeRule, "acme:alice", "read bench", 15)
	op := f.add(t, operator, "acme:alice", "", "card", time.Time{})
	opBob := f.add(t, operator, "acme:bob", "", "card", time.Time{})
	co := f.add(t, suite, "acme:alice", "label:board=a", "", f.hours(1))
	keyed := gs["alice read bench"]
	keyed.Principal = "acme:alice"
	if !acmeAlice.owns(own) || !acmeAlice.owns(f.earned(t, acmeRule2, "acme:alice", "read bench", 15)) || !acmeAlice.owns(op) {
		t.Fatal("issuer caller lost its own or an operator grant for its principal")
	}
	for name, g := range map[string]remotegrant.Grant{
		"other issuer": f.earned(t, otherRule, "acme:alice", "read bench", 15), "other principal": f.earned(t, acmeRule, "acme:bob", "read bench", 15),
		"malformed": {CreatedBy: "issuer:acme/", Principal: "acme:alice"}, "operator other principal": opBob, "coordinator": co, "key list": keyed,
	} {
		if acmeAlice.owns(g) {
			t.Fatal("issuer caller owns", name)
		}
	}
	if (Caller{Issuer: "acme"}).owns(f.earned(t, acmeRule, "", "read bench", 15)) {
		t.Fatal("an issuer caller with no principal owns a grant")
	}
	for name, c := range map[string]Caller{"operator": operator, "coordinator": suite, "key": {Key: "alice", Principal: "acme:alice"}} {
		if c.owns(own) {
			t.Fatal(name, "owns an issuer grant")
		}
	}
	if _, err := f.m.AddGrant(acmeAlice, "acme:alice", "label:board=a", "", time.Time{}); !errors.Is(err, ErrForbidden) {
		t.Fatal("issuer caller added a grant", err)
	}
}

// P28 analogue: an operator's socket watch never uses an issuer grant, nor
// lists or removes one.
func TestOperatorWatchIgnoresIssuerGrant(t *testing.T) {
	f := newFixture(t)
	issuers(t, f)
	g := f.earned(t, acmeRule, "acme:alice", "read bench", 15)
	w, err := f.m.OIDCWatchGrant(OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: []remotegrant.Grant{g}}, "card")
	if want := (remoteca.Claims{BenchID: f.record(t).Workspace.ID, Mode: "read", GrantID: g.ID, Principal: "acme:alice"}); err != nil || w.Claims != want || !w.GrantExpiresAt.Equal(g.ExpiresAt) {
		t.Fatal("oidc watch grant", w, err)
	}
	if _, err := f.m.WatchGrant(operator, "card", "acme:alice"); !errors.Is(err, ErrForbidden) {
		t.Fatal("operator watch used an issuer grant", err)
	}
	if ls, err := f.m.ListGrants(operator, "", ""); err != nil || len(ls) != 0 {
		t.Fatal("operator lists an issuer grant", ls, err)
	}
	for _, c := range []Caller{operator, acmeAlice} {
		if _, err := f.m.RemoveGrant(c, g.ID); !errors.Is(err, ErrForbidden) {
			t.Fatal("issuer grant removed", c, err)
		}
	}
	if _, ok := f.m.Grants.Get(g.ID); !ok {
		t.Fatal("issuer grant dropped by a refused removal")
	}
	if s := f.stored(t); len(s) != 0 {
		t.Fatal("issuer grant stored", s)
	}
}

func TestOIDCIdentityRefusals(t *testing.T) {
	f := newFixture(t)
	issuers(t, f)
	tampered := f.earned(t, acmeRule, "acme:alice", "read bench", 15)
	tampered.Scope = "label:board=a"
	alice := func(gs ...remotegrant.Grant) OIDCIdentity {
		return OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: gs}
	}
	for name, id := range map[string]OIDCIdentity{
		"other issuer":       alice(f.earned(t, otherRule, "acme:alice", "read bench", 15)),
		"other principal":    alice(f.earned(t, acmeRule, "acme:bob", "read bench", 15)),
		"tampered":           alice(tampered),
		"expired":            alice(f.earned(t, acmeRule, "acme:alice", "read bench", 0)),
		"operator":           alice(remotegrant.Grant{ID: "x", Principal: "acme:alice", Scope: "label:board=a", Mode: "read", CreatedBy: "operator:0"}),
		"read too long":      alice(f.earned(t, acmeRule, "acme:alice", "read bench", 16)),
		"write too long":     alice(f.earned(t, acmeRule, "acme:alice", "write bench", 31)),
		"mode":               alice(f.earned(t, acmeRule, "acme:alice", "admin bench", 15)),
		"unprefixed":         {Issuer: "acme", Principal: "alice"},
		"other prefix":       {Issuer: "acme", Principal: "other:alice"},
		"empty subject":      {Issuer: "acme", Principal: "acme:"},
		"issuer is a prefix": {Issuer: "acm", Principal: "acme:alice"},
	} {
		if _, err := f.m.OIDCWatchGrant(id, "card"); !errors.Is(err, ErrForbidden) {
			t.Fatal(name, err)
		}
		if n := len(f.m.Grants.All()); n != 0 {
			t.Fatal(name, "cached", n)
		}
	}
	gone := f.earned(t, "issuer:acme/aaaaaaaaaaaaaaaa", "acme:alice", "read bench", 15)
	if _, err := f.m.OIDCWatchGrant(OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: []remotegrant.Grant{gone}}, "card"); !errors.Is(err, ErrForbidden) || len(f.m.Grants.All()) != 0 {
		t.Fatal("a grant of a rule not in the policy was cached", err)
	}
	f.m.OIDC = false
	if _, err := f.m.OIDCWatchGrant(OIDCIdentity{Issuer: "acme", Principal: "acme:alice"}, "card"); !errors.Is(err, ErrForbidden) {
		t.Fatal("oidc off", err)
	}
}

func TestOIDCWriterNeedsHolder(t *testing.T) {
	write := func(f *fixture, principal, grant string) (Grant, error) {
		id := OIDCIdentity{Issuer: "acme", Principal: principal, Grants: []remotegrant.Grant{f.earned(t, acmeRule, principal, grant, 15)}}
		return f.m.OIDCWriterGrant(context.Background(), id, "card")
	}
	for name, tc := range map[string]struct {
		holder, principal, grant string
		oidcOff                  bool
		want                     error
	}{
		"other-holder":   {"acme:bob", "acme:alice", "write bench", false, ErrNotHolder},
		"not-a-holder":   {"acme:alice", "acme:al ice", "write bench", false, ErrForbidden},
		"oidc-off":       {"acme:alice", "acme:alice", "write bench", true, ErrForbidden},
		"no-write-grant": {"acme:alice", "acme:alice", "read bench", false, ErrForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			issuers(t, f)
			f.hold(t, tc.holder)
			f.m.OIDC = !tc.oidcOff
			before := f.record(t)
			if g, err := write(f, tc.principal, tc.grant); !errors.Is(err, tc.want) || g != (Grant{}) {
				t.Fatal("not refused", g, err)
			}
			if len(f.scopes.log()) != 0 || !reflect.DeepEqual(before, f.record(t)) {
				t.Fatal("refusal had effects", f.scopes.log())
			}
		})
	}
	f := newFixture(t)
	issuers(t, f)
	f.hold(t, "acme:alice")
	g, err := write(f, "acme:alice", "write bench")
	b := f.record(t)
	want := remoteca.Claims{BenchID: b.Workspace.ID, Mode: "write", LeaseID: b.Lease.ID, Generation: b.Lease.Generation, ExecutionID: b.Lease.Execution.ID,
		GrantID: f.earned(t, acmeRule, "acme:alice", "write bench", 30).ID, Principal: "acme:alice"}
	if err != nil || g.Claims != want || g.Holder != "acme:alice" {
		t.Fatal("oidc writer claims", g, err)
	}
}

// Review Focus 4: a removed rule's grants go at reload, the rest stay, and
// certificates issued under them stop admitting; remote_oidc off drops all.
func TestReloadDropsIssuerGrants(t *testing.T) {
	f := newFixture(t)
	issuers(t, f)
	f.hold(t, "acme:alice")
	read := f.earned(t, acmeRule, "acme:alice", "read bench", 15)
	write := f.earned(t, acmeRule, "acme:alice", "write bench", 30)
	// kept ends first, so the watch names read: equal lifetimes tie on the
	// grant ID, which hashes the fixture's random bench ID.
	kept := f.earned(t, acmeRule2, "acme:alice", "read bench", 10)
	w, err := f.m.OIDCWatchGrant(OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: []remotegrant.Grant{read, write, kept}}, "card")
	if err != nil || w.Claims.GrantID != read.ID {
		t.Fatal("watch did not name the removed rule's grant", w, err)
	}
	wr, err := f.m.OIDCWriterGrant(context.Background(), OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: []remotegrant.Grant{write}}, "card")
	if err != nil {
		t.Fatal(err)
	}
	keptW := w.Claims
	keptW.GrantID = kept.ID
	for _, c := range []remoteca.Claims{w.Claims, wr.Claims, keptW} {
		if _, err := f.m.Admit(c); err != nil {
			t.Fatal("issuer certificate refused while its grant is cached", c, err)
		}
	}
	op := f.add(t, operator, "acme:alice", "", "card", time.Time{})
	p := f.m.policy()
	p.Issuers = []remotepolicy.Issuer{{Name: "acme", Rules: p.Issuers[0].Rules[1:]}}
	if err := f.m.ReloadPolicy(p); err != nil {
		t.Fatal(err)
	}
	for _, c := range []remoteca.Claims{w.Claims, wr.Claims} {
		if _, err := f.m.Admit(c); !errors.Is(err, ErrRevoked) {
			t.Fatal("removed rule's certificate still admits", c, err)
		}
	}
	if _, err := f.m.Admit(keptW); err != nil {
		t.Fatal("a kept rule's certificate refused", err)
	}
	if _, ok := f.m.Grants.Get(op.ID); !ok {
		t.Fatal("reload dropped an operator grant")
	}
	expired := f.m
	expired.Now = func() time.Time { return kept.ExpiresAt }
	if _, err := expired.Admit(keptW); !errors.Is(err, ErrRevoked) {
		t.Fatal("expired issuer grant admits", err)
	}
	f.m.OIDC = false
	if _, err := f.m.Admit(keptW); !errors.Is(err, ErrRevoked) {
		t.Fatal("issuer certificate admits with remote_oidc off", err)
	}
	if err := f.m.ReloadPolicy(p); err != nil {
		t.Fatal(err)
	}
	if all := f.m.Grants.All(); len(all) != 1 || all[0].ID != op.ID {
		t.Fatal("issuer grants cached with remote_oidc off", all)
	}
}

// A web sign-in caches only grants of rules the policy has when it caches: a
// reload that dropped a rule after the token was verified is not undone.
func TestCacheWebGrantsFollowsThePolicy(t *testing.T) {
	f := newFixture(t)
	issuers(t, f)
	gone := f.earned(t, acmeRule, "acme:alice", "read bench", 15)
	kept := f.earned(t, acmeRule2, "acme:alice", "read bench", 15)
	p := f.m.policy()
	p.Issuers = []remotepolicy.Issuer{{Name: "acme", Rules: p.Issuers[0].Rules[1:]}}
	if err := f.m.ReloadPolicy(p); err != nil {
		t.Fatal(err)
	}
	got, err := f.m.CacheWebGrants([]remotegrant.Grant{gone, kept})
	if _, cached := f.m.Grants.Get(gone.ID); err != nil || cached || len(got) != 1 || got[0].ID != kept.ID {
		t.Fatal("a dropped rule's grant cached", got, err, cached)
	}
	if _, cached := f.m.Grants.Get(kept.ID); !cached {
		t.Fatal("a kept rule's grant not cached")
	}
	f.m.OIDC = false
	if got, _ := f.m.CacheWebGrants([]remotegrant.Grant{kept}); len(got) != 0 {
		t.Fatal("cached with remote_oidc off", got)
	}
}

// Issuance chooses only this token's grants and the operator's: a grant cached
// from an earlier token, whose claims may no longer match, is never chosen.
// Its certificate still admits on its own grant ID.
func TestOIDCIssuanceUsesOnlyThisToken(t *testing.T) {
	f := newFixture(t)
	issuers(t, f)
	f.hold(t, "acme:alice")
	none := OIDCIdentity{Issuer: "acme", Principal: "acme:alice"}
	read, write := f.earned(t, acmeRule, "acme:alice", "read bench", 15), f.earned(t, acmeRule, "acme:alice", "write bench", 30)
	w, err := f.m.OIDCWatchGrant(OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: []remotegrant.Grant{read, write}}, "card")
	if err != nil || w.Claims.GrantID != read.ID {
		t.Fatal("token 1", w, err)
	}
	if _, err := f.m.OIDCWatchGrant(none, "card"); !errors.Is(err, ErrForbidden) {
		t.Fatal("token 2 watched with token 1's grant", err)
	}
	if _, err := f.m.OIDCWriterGrant(context.Background(), none, "card"); !errors.Is(err, ErrForbidden) {
		t.Fatal("token 2 wrote with token 1's grant", err)
	}
	if _, err := f.m.Admit(w.Claims); err != nil {
		t.Fatal("token 1's certificate refused", err)
	}
	op := f.add(t, operator, "acme:alice", "", "card", time.Time{})
	if w, err := f.m.OIDCWatchGrant(none, "card"); err != nil || w.Claims.GrantID != op.ID {
		t.Fatal("token 2 with an operator grant", w, err)
	}
}

// M2: an identity holding no grant of the mode, its own or the operator's for
// its principal, is forbidden before any workspace or lease is looked up.
func TestOIDCNoGrantLearnsNothing(t *testing.T) {
	f := newFixture(t)
	issuers(t, f)
	f.hold(t, "acme:bob")
	ctx := context.Background()
	none := OIDCIdentity{Issuer: "acme", Principal: "acme:alice"}
	readOnly := OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: []remotegrant.Grant{f.earned(t, acmeRule, "acme:alice", "read bench", 15)}}
	for _, key := range []string{"nosuch", "card"} {
		if _, err := f.m.OIDCWatchGrant(none, key); !errors.Is(err, ErrForbidden) {
			t.Fatal("watch", key, err)
		}
		for name, id := range map[string]OIDCIdentity{"none": none, "read only": readOnly} {
			if _, err := f.m.OIDCWriterGrant(ctx, id, key); !errors.Is(err, ErrForbidden) {
				t.Fatal("write", name, key, err)
			}
		}
	}
	// With a grant of the mode the answer is the workspace's own.
	if _, err := f.m.OIDCWatchGrant(readOnly, "nosuch"); !errors.Is(err, bench.ErrNotFound) {
		t.Fatal("own read grant", err)
	}
	f.add(t, operator, "acme:alice", "label:board=zz", "", time.Time{})
	if _, err := f.m.OIDCWatchGrant(none, "nosuch"); !errors.Is(err, bench.ErrNotFound) {
		t.Fatal("operator read grant", err)
	}
	if _, err := f.m.OIDCWriterGrant(ctx, none, "nosuch"); !errors.Is(err, ErrForbidden) {
		t.Fatal("an operator read grant is no write grant", err)
	}
	writer := OIDCIdentity{Issuer: "acme", Principal: "acme:alice", Grants: []remotegrant.Grant{f.earned(t, acmeRule, "acme:alice", "write bench", 15)}}
	if _, err := f.m.OIDCWriterGrant(ctx, writer, "card"); !errors.Is(err, ErrNotHolder) {
		t.Fatal("own write grant", err)
	}
}

// M6: an issuer caller has no creator, and no grant can be added under it.
func TestIssuerCallerCreatesNothing(t *testing.T) {
	f := newFixture(t)
	issuers(t, f)
	if c := acmeAlice.creator(); c != "" {
		t.Fatalf("issuer creator %q", c)
	}
	if _, err := f.m.AddGrant(acmeAlice, "acme:alice", "label:board=a", "", time.Time{}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := f.m.AddGrant(Caller{Issuer: "acme"}, "acme:alice", "label:board=a", "", time.Time{}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if acmeAlice.owns(remotegrant.Grant{Principal: "acme:alice", Mode: "read", Scope: "label:board=a"}) {
		t.Fatal("an issuer caller owns a grant with no creator")
	}
}
