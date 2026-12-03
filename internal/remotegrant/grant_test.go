package remotegrant

import (
	"errors"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

var (
	t0     = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	benchA = strings.Repeat("a", 32)
	benchB = strings.Repeat("b", 32)
)

func policy(ceiling ...string) remotepolicy.Policy {
	c := remotepolicy.Coordinator{Name: "hub", UID: 990, MaxGrantHours: 24}
	for _, s := range ceiling {
		sel, err := benchlabels.ParseSelector(s)
		if err != nil {
			panic(err)
		}
		c.Ceiling = append(c.Ceiling, sel)
	}
	return remotepolicy.Policy{Coordinators: []remotepolicy.Coordinator{c}}
}

func TestParseScope(t *testing.T) {
	for _, s := range []string{"bench:" + benchA, "label:card=card_AB12CD"} {
		got, err := ParseScope(s)
		if err != nil || got.String() != s {
			t.Errorf("%q: %v %q", s, err, got.String())
		}
	}
	if s, _ := ParseScope("bench:" + benchA); s.BenchID != benchA || s.Label != (benchlabels.Selector{}) {
		t.Fatal("bench scope fields", s)
	}
	if s, _ := ParseScope("label:card=x1"); s.BenchID != "" || s.Label != (benchlabels.Selector{Key: "card", Value: "x1"}) {
		t.Fatal("label scope fields", s)
	}
	for _, s := range []string{"bench:XYZ", "label:card=*", "label:card", "key:x", "", "bench:" + strings.Repeat("A", 32), "bench:" + benchA + "0", "bench:", "label:", "label:Card=x"} {
		if _, err := ParseScope(s); !errors.Is(err, ErrGrant) || errors.Is(err, benchlabels.ErrScope) {
			t.Errorf("%q accepted: %v", s, err)
		}
	}
}

func TestCreators(t *testing.T) {
	if OperatorCreator(1000) != "operator:1000" || CoordinatorCreator("hub") != "coordinator:hub" {
		t.Fatal(OperatorCreator(1000), CoordinatorCreator("hub"))
	}
}

func TestCoversBench(t *testing.T) {
	g := Grant{ID: "g", Principal: "agentpod:usr_1", Scope: "bench:" + benchA, Mode: ModeRead, CreatedBy: OperatorCreator(0), CreatedAt: t0}
	a := Bench{ID: benchA, Labels: map[string]string{"card": "c1"}, LabelsBy: 997}
	p := remotepolicy.Policy{}
	if !g.Covers(a, "agentpod:usr_1", ModeRead, t0, p) {
		t.Fatal("bench grant does not cover its bench")
	}
	if g.Covers(Bench{ID: benchB, Labels: a.Labels, LabelsBy: 997}, "agentpod:usr_1", ModeRead, t0, p) {
		t.Fatal("bench grant covers another bench")
	}
	if g.Covers(a, "agentpod:usr_2", ModeRead, t0, p) {
		t.Fatal("principal mismatch covered")
	}
	if g.Covers(a, "agentpod:usr_1", ModeWrite, t0, p) {
		t.Fatal("read grant covers write")
	}
	expired := g
	expired.ExpiresAt = t0.Add(time.Hour)
	if !expired.Covers(a, "agentpod:usr_1", ModeRead, t0.Add(time.Hour-time.Second), p) || expired.Covers(a, "agentpod:usr_1", ModeRead, t0.Add(time.Hour), p) {
		t.Fatal("expiry boundary")
	}
	removed := g
	removed.RemovedAt = t0
	if removed.Covers(a, "agentpod:usr_1", ModeRead, t0, p) {
		t.Fatal("removed grant covers")
	}
	bad := g
	bad.Scope = "bench:XYZ"
	if bad.Covers(Bench{ID: "XYZ"}, "agentpod:usr_1", ModeRead, t0, p) {
		t.Fatal("malformed scope covers")
	}
}

func TestLabelGrantCoversOnlySameCreator(t *testing.T) {
	p := policy("card=*")
	g := Grant{ID: "g", Principal: "alice", Scope: "label:card=c1", Mode: ModeRead, CreatedBy: CoordinatorCreator("hub"), CreatedAt: t0}
	own := Bench{ID: benchA, Labels: map[string]string{"card": "c1"}, LabelsBy: 990}
	other := Bench{ID: benchB, Labels: map[string]string{"card": "c1"}, LabelsBy: 998}
	if !g.Covers(own, "alice", ModeRead, t0, p) {
		t.Fatal("coordinator label grant does not cover its own bench")
	}
	if g.Covers(other, "alice", ModeRead, t0, p) {
		t.Fatal("coordinator label grant covers a bench another uid labelled")
	}
	if g.Covers(Bench{ID: benchA, Labels: map[string]string{"card": "c2"}, LabelsBy: 990}, "alice", ModeRead, t0, p) {
		t.Fatal("label grant covers another label value")
	}
}

func TestOperatorLabelGrantCoversRecreatedBench(t *testing.T) {
	g := Grant{ID: "g", Principal: "alice", Scope: "label:card=X", Mode: ModeRead, CreatedBy: OperatorCreator(1000), CreatedAt: t0}
	a := Bench{ID: benchA, Labels: map[string]string{"card": "X"}, LabelsBy: 997}
	successor := Bench{ID: benchB, Labels: map[string]string{"card": "X"}, LabelsBy: 998}
	p := policy("card=*")
	if !g.Covers(a, "alice", ModeRead, t0, p) || !g.Covers(successor, "alice", ModeRead, t0, p) {
		t.Fatal("operator label grant does not follow the label")
	}
	if g.Covers(Bench{ID: benchB, Labels: map[string]string{"card": "Y"}, LabelsBy: 998}, "alice", ModeRead, t0, p) {
		t.Fatal("operator label grant covers another label")
	}
}

func TestCeilingIntersectsCoordinatorGrants(t *testing.T) {
	g := Grant{ID: "g", Principal: "alice", Scope: "bench:" + benchA, Mode: ModeRead, CreatedBy: CoordinatorCreator("hub"), CreatedAt: t0}
	b := Bench{ID: benchA, Labels: map[string]string{"board": "a"}, LabelsBy: 990}
	if !g.Covers(b, "alice", ModeRead, t0, policy("board=a")) {
		t.Fatal("in ceiling refused")
	}
	if g.Covers(b, "alice", ModeRead, t0, policy("board=b")) {
		t.Fatal("outside ceiling covered")
	}
	if g.Covers(b, "alice", ModeRead, t0, remotepolicy.Policy{}) {
		t.Fatal("coordinator removed from policy still covered")
	}
	if g.Covers(Bench{ID: benchA, Labels: b.Labels, LabelsBy: 991}, "alice", ModeRead, t0, policy("board=a")) {
		t.Fatal("bench another uid labelled covered")
	}
}

func TestCache(t *testing.T) {
	c := NewCache([]Grant{{ID: "b", CreatedAt: t0.Add(time.Second)}, {ID: "a", CreatedAt: t0}})
	if g, ok := c.Get("a"); !ok || g.ID != "a" {
		t.Fatal("get")
	}
	c.Put(Grant{ID: "c", CreatedAt: t0.Add(2 * time.Second)})
	c.Drop("b")
	all := c.All()
	if len(all) != 2 || all[0].ID != "a" || all[1].ID != "c" {
		t.Fatal("all", all)
	}
	if _, ok := c.Get("b"); ok {
		t.Fatal("dropped grant still cached")
	}
}

func TestHostScopeParseAndCovers(t *testing.T) {
	if s, err := ParseScope("host"); err != nil || !s.Host {
		t.Fatal(s, err)
	}
	a := Bench{ID: benchA, Labels: map[string]string{"card": "c1"}, LabelsBy: 997}
	b := Bench{ID: benchB}
	p := policy("card=*")
	host := Grant{ID: "h", Principal: "agentpod:usr_1", Scope: "host", Mode: ModeRead, CreatedBy: OperatorCreator(0), CreatedAt: t0}
	for _, bench := range []Bench{a, b, {}} {
		if !host.Covers(bench, "agentpod:usr_1", ModeRead, t0, p) {
			t.Fatal("operator host grant does not cover", bench)
		}
	}
	if host.Covers(a, "agentpod:usr_1", ModeWrite, t0, p) {
		t.Fatal("host grant covers write")
	}
	write := host
	write.Mode = ModeWrite
	if write.Covers(a, "agentpod:usr_1", ModeWrite, t0, p) || write.Covers(a, "agentpod:usr_1", ModeRead, t0, p) {
		t.Fatal("a write host grant covers")
	}
	if host.Covers(a, "agentpod:usr_2", ModeRead, t0, p) {
		t.Fatal("principal mismatch covered")
	}
	for _, by := range []string{CoordinatorCreator("hub"), KeyListCreator("k1"), "issuer:acme/0123456789abcdef"} {
		g := host
		g.CreatedBy = by
		if g.Covers(a, "agentpod:usr_1", ModeRead, t0, p) {
			t.Errorf("host grant by %s covers", by)
		}
	}
}
