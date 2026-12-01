package remotegrant

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

func keyPolicy(t *testing.T, mode, scope string) remotepolicy.Policy {
	t.Helper()
	s, err := benchlabels.ParseScope(scope)
	if err != nil {
		t.Fatal(err)
	}
	return remotepolicy.Policy{Keys: []remotepolicy.Key{{Name: "alice", Principal: "alice", PublicKey: "ssh-ed25519 AAAA", Fingerprint: "SHA256:one", Grants: []remotepolicy.KeyGrant{{Mode: mode, Scope: s}}}}}
}

func TestKeyListGrantsDeterministic(t *testing.T) {
	p := keyPolicy(t, ModeRead, "label:board=b1")
	now := t0.Add(500 * time.Millisecond)
	a, b := KeyListGrants(p, now), KeyListGrants(p, now.Add(time.Hour))
	if len(a) != 1 || len(b) != 1 || a[0].ID != b[0].ID || !hexID.MatchString(a[0].ID) {
		t.Fatal("ids", a, b)
	}
	g := a[0]
	if g.CreatedBy != "keylist:alice" || g.CreatedBy != KeyListCreator("alice") || !g.ExpiresAt.IsZero() || !g.RemovedAt.IsZero() ||
		g.Mode != ModeRead || g.Scope != "label:board=b1" || g.Principal != "alice" || !g.FromKeyList() || !g.CreatedAt.Equal(t0) {
		t.Fatalf("grant %+v", g)
	}
}

func TestKeyListGrantIDChangesWithFingerprint(t *testing.T) {
	base := keyPolicy(t, ModeRead, "label:board=b1")
	id := KeyListGrants(base, t0)[0].ID
	for name, mut := range map[string]func(*remotepolicy.Key){
		"public key": func(k *remotepolicy.Key) { k.Fingerprint = "SHA256:two" },
		"principal":  func(k *remotepolicy.Key) { k.Principal = "alicia" },
		"mode":       func(k *remotepolicy.Key) { k.Grants[0].Mode = ModeWrite },
		"scope":      func(k *remotepolicy.Key) { k.Grants[0].Scope, _ = benchlabels.ParseScope("label:board=b2") },
		"name":       func(k *remotepolicy.Key) { k.Name = "alice2" },
	} {
		p := keyPolicy(t, ModeRead, "label:board=b1")
		mut(&p.Keys[0])
		if got := KeyListGrants(p, t0)[0].ID; got == id {
			t.Errorf("%s change kept the ID", name)
		}
	}
}

func TestKeyListGrantCoversWithoutCeiling(t *testing.T) {
	labelled := Bench{ID: benchA, Labels: map[string]string{"board": "b1"}, LabelsBy: 4242}
	read := KeyListGrants(keyPolicy(t, ModeRead, "label:board=b1"), t0)[0]
	p := remotepolicy.Policy{}
	if !read.Covers(labelled, "alice", ModeRead, t0, p) || read.Covers(labelled, "alice", ModeWrite, t0, p) || read.Covers(labelled, "bob", ModeRead, t0, p) {
		t.Fatal("read grant")
	}
	if read.Covers(Bench{ID: benchB, Labels: map[string]string{"board": "b2"}}, "alice", ModeRead, t0, p) {
		t.Fatal("covers another label")
	}
	write := KeyListGrants(keyPolicy(t, ModeWrite, "label:board=b1"), t0)[0]
	if !write.Covers(labelled, "alice", ModeWrite, t0, p) || write.Covers(labelled, "alice", ModeRead, t0, p) {
		t.Fatal("write grant")
	}
	if (Grant{ID: "x", Principal: "alice", Scope: "label:board=b1", Mode: ModeRead, CreatedBy: "keylist:", CreatedAt: t0}).Covers(labelled, "alice", ModeRead, t0, p) {
		t.Fatal("nameless keylist creator covers")
	}
}

func TestReplaceKeyListKeepsOtherGrants(t *testing.T) {
	op := Grant{ID: "op", Principal: "alice", Scope: "bench:" + benchA, Mode: ModeRead, CreatedBy: OperatorCreator(1000), CreatedAt: t0}
	co := Grant{ID: "co", Principal: "alice", Scope: "bench:" + benchA, Mode: ModeRead, CreatedBy: CoordinatorCreator("hub"), CreatedAt: t0}
	old := KeyListGrants(keyPolicy(t, ModeRead, "label:board=b1"), t0)[0]
	c := NewCache([]Grant{op, co, old})
	next := KeyListGrants(keyPolicy(t, ModeRead, "label:board=b2"), t0)
	c.ReplaceKeyList(next)
	if _, ok := c.Get(old.ID); ok {
		t.Fatal("old key grant stayed")
	}
	if g, ok := c.Get(next[0].ID); !ok || g != next[0] {
		t.Fatal("new key grant missing")
	}
	if g, _ := c.Get("op"); g != op {
		t.Fatal("operator grant changed")
	}
	if g, _ := c.Get("co"); g != co {
		t.Fatal("coordinator grant changed")
	}
	c.ReplaceKeyList(nil)
	if len(c.All()) != 2 {
		t.Fatal("empty replace", c.All())
	}
}

func TestByOperator(t *testing.T) {
	for creator, want := range map[string]bool{OperatorCreator(1000): true, "operator:01000": false, "operator:": false, "coordinator:hub": false, "keylist:alice": false} {
		if got := ByOperator(Grant{CreatedBy: creator}); got != want {
			t.Errorf("%q: %v", creator, got)
		}
	}
}

func TestInsertRefusesKeyListCreator(t *testing.T) {
	db := state(t)
	err := in(db, func(tx *sql.Tx) error {
		_, err := Insert(tx, read("alice", "bench:"+benchA, KeyListCreator("alice"), time.Time{}), t0)
		return err
	})
	if !errors.Is(err, ErrGrant) {
		t.Fatal("keylist creator inserted", err)
	}
}
