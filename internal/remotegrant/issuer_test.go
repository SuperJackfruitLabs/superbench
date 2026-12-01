package remotegrant

import (
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

const acmeRule = "issuer:acme/0123456789abcdef"

// issued is IssuerGrant on a label:board=<board> scope.
func issued(creator, principal, mode, board string, expires time.Time) Grant {
	return IssuerGrant(creator, principal, mode, benchlabels.Scope{Label: benchlabels.Selector{Key: "board", Value: board}}, expires)
}

// remoteoidc builds this string for RuleGrant.CreatedBy; the two must match.
func TestIssuerCreatorFormat(t *testing.T) {
	if got := IssuerCreator("acme", "0123456789abcdef"); got != acmeRule {
		t.Fatal(got)
	}
	for creator, want := range map[string]bool{acmeRule: true, "issuer:acme/": false, "issuer:/0123": false, "issuer:acme": false,
		"issuer:acme/a/b": false, "keylist:acme/x": false, "operator:0": false, "": false} {
		if got := (Grant{CreatedBy: creator}).FromIssuer(); got != want {
			t.Fatal(creator, got)
		}
	}
	if name, ok := (Grant{CreatedBy: acmeRule}).IssuerName(); !ok || name != "acme" {
		t.Fatal(name, ok)
	}
}

func TestIssuerGrantIDStable(t *testing.T) {
	end := t0.Add(15 * time.Minute)
	g := issued(acmeRule, "acme:alice", ModeRead, "b1", end.Add(400*time.Millisecond))
	if !hexID.MatchString(g.ID) || g.Principal != "acme:alice" || g.Mode != ModeRead || g.Scope != "label:board=b1" || g.CreatedBy != acmeRule ||
		!g.ExpiresAt.Equal(end) || g.ExpiresAt.Location() != time.UTC || !g.FromIssuer() || g.FromKeyList() || ByOperator(g) {
		t.Fatalf("grant %+v", g)
	}
	if issued(acmeRule, "acme:alice", ModeRead, "b1", end.Add(time.Hour)).ID != g.ID {
		t.Fatal("expiry changed the ID")
	}
	for name, other := range map[string]Grant{
		"rule": issued("issuer:acme/fedcba9876543210", "acme:alice", ModeRead, "b1", end), "issuer": issued("issuer:other/0123456789abcdef", "acme:alice", ModeRead, "b1", end),
		"principal": issued(acmeRule, "acme:bob", ModeRead, "b1", end), "mode": issued(acmeRule, "acme:alice", ModeWrite, "b1", end), "scope": issued(acmeRule, "acme:alice", ModeRead, "b2", end),
	} {
		if other.ID == g.ID {
			t.Fatal(name, "did not change the ID")
		}
	}
}

func TestPutIssuerExtends(t *testing.T) {
	op := Grant{ID: "op", Principal: "acme:alice", Scope: "label:board=b1", Mode: ModeRead, CreatedBy: "operator:0", ExpiresAt: t0.Add(time.Minute)}
	c := NewCache([]Grant{op})
	g := issued(acmeRule, "acme:alice", ModeRead, "b1", t0.Add(30*time.Minute))
	c.PutIssuer(g, t0)
	c.PutIssuer(issued(acmeRule, "acme:alice", ModeRead, "b1", t0.Add(15*time.Minute)), t0)
	if got, ok := c.Get(g.ID); !ok || !got.ExpiresAt.Equal(t0.Add(30*time.Minute)) {
		t.Fatal("an earlier expiry shortened the grant", got)
	}
	c.PutIssuer(issued(acmeRule, "acme:alice", ModeRead, "b1", t0.Add(45*time.Minute)), t0.Add(20*time.Minute))
	if got, _ := c.Get(g.ID); !got.ExpiresAt.Equal(t0.Add(45 * time.Minute)) {
		t.Fatal("a later expiry did not extend the grant", got)
	}
	// Not an issuer grant, no expiry, or already expired: never cached.
	late := issued(acmeRule, "acme:bob", ModeRead, "b1", t0.Add(time.Minute))
	c.PutIssuer(Grant{ID: "k", CreatedBy: "keylist:a", ExpiresAt: t0.Add(time.Hour)}, t0)
	c.PutIssuer(Grant{ID: "z", CreatedBy: acmeRule}, t0)
	c.PutIssuer(late, t0.Add(time.Minute))
	for _, id := range []string{"k", "z", late.ID} {
		if _, ok := c.Get(id); ok {
			t.Fatal("cached", id)
		}
	}
	// A put drops the issuer grants expired by then, and nothing else.
	c.PutIssuer(issued(acmeRule, "acme:bob", ModeRead, "b1", t0.Add(2*time.Hour)), t0.Add(time.Hour))
	if _, ok := c.Get(g.ID); ok {
		t.Fatal("an expired issuer grant stayed cached")
	}
	if _, ok := c.Get("op"); !ok {
		t.Fatal("PutIssuer dropped an operator grant")
	}
	c.PruneIssuers(func(createdBy string) bool { return createdBy != acmeRule })
	if all := c.All(); len(all) != 1 || all[0].ID != "op" {
		t.Fatal("prune", all)
	}
}

func TestIssuerGrantExpires(t *testing.T) {
	p, b := remotepolicy.Policy{}, Bench{ID: benchA, Labels: map[string]string{"board": "b1"}}
	g := issued(acmeRule, "acme:alice", ModeRead, "b1", t0.Add(15*time.Minute))
	if !g.Covers(b, "acme:alice", ModeRead, t0, p) || !g.Covers(b, "acme:alice", ModeRead, t0.Add(15*time.Minute-time.Second), p) {
		t.Fatal("an active issuer grant does not cover")
	}
	if g.Covers(b, "acme:alice", ModeRead, t0.Add(15*time.Minute), p) || g.Covers(b, "acme:bob", ModeRead, t0, p) || g.Covers(b, "acme:alice", ModeWrite, t0, p) {
		t.Fatal("covers after ExpiresAt, or another principal or mode")
	}
	g.CreatedBy = "issuer:acme/"
	if g.Covers(b, "acme:alice", ModeRead, t0, p) {
		t.Fatal("a malformed issuer creator covers")
	}
}
