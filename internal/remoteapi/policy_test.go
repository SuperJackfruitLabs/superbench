package remoteapi

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// policyFile is a policy file with the suite coordinator under ceiling and one
// key entry per name, each with a fresh ed25519 key and a read grant on
// label:board=a.
func policyFile(t *testing.T, ceiling string, names ...string) remotepolicy.Policy {
	t.Helper()
	var keys []string
	for _, n := range names {
		keys = append(keys, `{"name":"`+n+`","principal":"`+n+`","public_key":"`+ed25519Line(t)+`","grants":[{"mode":"read","scope":"label:board=a"}]}`)
	}
	p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[{"name":"suite","uid":990,"ceiling":["` + ceiling + `"],"max_grant_hours":24}],"keys":[` + strings.Join(keys, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// keyed turns watchers and keys on, serves p and caches its key-list grants.
func keyed(t *testing.T, f *fixture, p remotepolicy.Policy) {
	t.Helper()
	watching(t, f)
	f.m.Policy.Store(p)
	f.m.Keys, f.h.Keys = true, true
	f.m.Grants.ReplaceKeyList(remotegrant.KeyListGrants(p, f.now))
}

func (f *fixture) policy(t *testing.T, uid uint32, op string) (int, []byte) {
	t.Helper()
	return f.call(t, uid, "/v2/remote/policy", remoteproto.PolicyRequest{Version: remoteproto.Version, Operation: op})
}

func (f *fixture) summary(t *testing.T, op string) remoteproto.PolicySummary {
	t.Helper()
	var s remoteproto.PolicySummary
	status, body := f.policy(t, operator, op)
	decoded(t, status, body, op, &s)
	return s
}

func TestPolicyRouteOff(t *testing.T) {
	f := newFixture(t)
	f.h.Caller = func(uid uint32) (remotestate.Caller, bool) { return f.m.CallerFor(uid, f.h.Operators) }
	f.h.Reload = func() (remotepolicy.Policy, error) { t.Fatal("reloaded while off"); return remotepolicy.Policy{}, nil }
	for _, op := range []string{"policy_show", "policy_reload"} {
		status, body := f.policy(t, operator, op)
		if status != 404 {
			t.Fatal(op, status, string(body))
		}
		refusal(t, body, op, "policy_off")
	}
	if f.states != 0 {
		t.Fatal("state opened with the policy route off")
	}
}

func TestPolicyRouteOperatorsOnly(t *testing.T) {
	f := newFixture(t)
	keyed(t, f, policyFile(t, "board=*", "alice"))
	f.h.Operators[suiteUID] = true // a listed coordinator uid stays a coordinator
	f.h.Reload = func() (remotepolicy.Policy, error) {
		t.Fatal("reloaded for a refused uid")
		return remotepolicy.Policy{}, nil
	}
	for _, uid := range []uint32{reader, suiteUID, 4242} {
		for _, op := range []string{"policy_show", "policy_reload"} {
			status, body := f.policy(t, uid, op)
			if status != 403 {
				t.Fatal(uid, op, status, string(body))
			}
			refusal(t, body, op, "forbidden")
		}
	}
	if f.states != 0 {
		t.Fatal("state opened for a refused uid")
	}
	if status, body := f.policy(t, operator, "policy_show"); status != 200 {
		t.Fatal(status, string(body))
	}
	f.h.Caller = nil
	if status, _ := f.policy(t, operator, "policy_show"); status != 403 {
		t.Fatal("no Caller wired, yet an operator was served", status)
	}
}

func TestPolicyShowListsKeysWithoutKeyLines(t *testing.T) {
	f := newFixture(t)
	p := policyFile(t, "board=*", "alice", "bob")
	keyed(t, f, p)
	status, body := f.policy(t, operator, "policy_show")
	if status != 200 || bytes.Contains(body, []byte("ssh-ed25519")) || bytes.Contains(body, []byte(strings.Fields(p.Keys[0].PublicKey)[1])) {
		t.Fatal(status, string(body))
	}
	var s remoteproto.PolicySummary
	decoded(t, status, body, "policy_show", &s)
	gs := remotegrant.KeyListGrants(p, f.now)
	want := remoteproto.PolicySummary{KeysEnabled: true, WatchersEnabled: true,
		Coordinators: []remoteproto.PolicyCoordinator{{Name: "suite", UID: suiteUID, Ceiling: []string{"board=*"}, MaxGrantHours: 24}},
		Keys: []remoteproto.PolicyKey{
			{Name: "alice", Principal: "alice", Fingerprint: p.Keys[0].Fingerprint, Grants: []remoteproto.PolicyKeyGrant{{GrantID: gs[0].ID, Mode: "read", Scope: "label:board=a"}}},
			{Name: "bob", Principal: "bob", Fingerprint: p.Keys[1].Fingerprint, Grants: []remoteproto.PolicyKeyGrant{{GrantID: gs[1].ID, Mode: "read", Scope: "label:board=a"}}},
		}, Relays: []remoteproto.PolicyRelay{}, Issuers: []remoteproto.IssuerSummary{}}
	got, _ := json.Marshal(s)
	if w, _ := json.Marshal(want); string(got) != string(w) {
		t.Fatalf("summary %s\nwant %s", got, w)
	}

	f.m.Policy.Store(remotepolicy.Policy{})
	f.h.Keys = false
	if s := f.summary(t, "policy_show"); s.KeysEnabled || !s.WatchersEnabled || s.Keys == nil || len(s.Keys) != 0 || s.Relays == nil || len(s.Relays) != 0 || s.Coordinators == nil {
		t.Fatalf("empty policy %+v", s)
	}
}

// Relay entries are shown apart from the keys, in file order, by name and
// fingerprint, never the key; a reload's log line counts them.
func TestPolicyShowListsRelaysWithoutKeyLines(t *testing.T) {
	f := newFixture(t)
	front, back := ed25519Line(t), ed25519Line(t)
	p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[` +
		`{"kind":"relay","name":"front-2","public_key":"` + front + `"},` +
		`{"name":"alice","principal":"alice","public_key":"` + ed25519Line(t) + `","grants":[{"mode":"read","scope":"label:board=a"}]},` +
		`{"kind":"relay","name":"front-1","public_key":"` + back + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	keyed(t, f, remotepolicy.Policy{})
	f.h.Reload = func() (remotepolicy.Policy, error) { return p, nil }
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, op := range []string{"policy_reload", "policy_show"} {
		status, body := f.policy(t, operator, op)
		for _, line := range []string{front, back} {
			if bytes.Contains(body, []byte(strings.Fields(line)[1])) {
				t.Fatal(op, "shows a relay key", string(body))
			}
		}
		var s remoteproto.PolicySummary
		decoded(t, status, body, op, &s)
		want := []remoteproto.PolicyRelay{{Name: "front-2", Fingerprint: p.Relays[0].Fingerprint}, {Name: "front-1", Fingerprint: p.Relays[1].Fingerprint}}
		if !slices.Equal(s.Relays, want) || len(s.Keys) != 1 || s.Keys[0].Name != "alice" {
			t.Fatalf("%s summary %+v", op, s)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(logged.String()), "remote policy reloaded: 0 coordinators, 1 keys, 2 relays") {
		t.Fatalf("log %q", logged.String())
	}
}

func TestReloadAppliesNewKeys(t *testing.T) {
	f := newFixture(t)
	old := policyFile(t, "board=*", "alice")
	keyed(t, f, old)
	op := f.added(t, operator, "principal", "alice", "key", "card")
	next := policyFile(t, "board=*", "bob")
	f.h.Reload = func() (remotepolicy.Policy, error) { return next, nil }
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s := f.summary(t, "policy_reload")
	if len(s.Keys) != 1 || s.Keys[0].Name != "bob" || s.Keys[0].Fingerprint != next.Keys[0].Fingerprint {
		t.Fatalf("reload summary %+v", s)
	}
	if lines := strings.Split(strings.TrimSpace(logged.String()), "\n"); len(lines) != 1 || !strings.HasSuffix(lines[0], "remote policy reloaded: 1 coordinators, 1 keys, 0 relays") {
		t.Fatalf("log %q", logged.String())
	}
	if c, ok := f.m.Lookup(next.Keys[0].Fingerprint); !ok || c != (remotestate.Caller{Key: "bob", Principal: "bob"}) {
		t.Fatal("new key not listed", c, ok)
	}
	if _, ok := f.m.Lookup(old.Keys[0].Fingerprint); ok {
		t.Fatal("removed key still listed")
	}
	var ids []string
	for _, g := range f.m.Grants.All() {
		ids = append(ids, g.ID)
	}
	want := []string{op.GrantID, remotegrant.KeyListGrants(next, f.now)[0].ID}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatal("cache after reload", ids, want)
	}
}

func TestReloadRefusalKeepsPolicy(t *testing.T) {
	f := newFixture(t)
	p := policyFile(t, "board=*", "alice")
	keyed(t, f, p)
	before := f.m.Grants.All()
	for name, raw := range map[string]string{
		"malformed": `{`,
		"issuers":   `{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[{"name":"acme"}]}`,
	} {
		f.h.Reload = func() (remotepolicy.Policy, error) { return remotepolicy.Parse([]byte(raw)) }
		status, body := f.policy(t, operator, "policy_reload")
		if status != 400 {
			t.Fatal(name, status, string(body))
		}
		refusal(t, body, "policy_reload", "invalid_policy")
		var r remoteproto.Response
		if json.Unmarshal(body, &r) != nil || !strings.HasPrefix(r.Error.Message, "remote policy refused: ") || len(r.Error.Message) <= len("remote policy refused: ") {
			t.Fatal(name, string(body))
		}
		if c, ok := f.m.Lookup(p.Keys[0].Fingerprint); !ok || c.Key != "alice" {
			t.Fatal(name, "running policy changed", c, ok)
		}
		if after := f.m.Grants.All(); !slices.Equal(after, before) {
			t.Fatal(name, "cache changed", after, before)
		}
	}
}

func TestReloadAppliesCoordinatorCeiling(t *testing.T) {
	f := newFixture(t)
	keyed(t, f, policyFile(t, "board=*"))
	suite := remotestate.Caller{UID: suiteUID, Coordinator: "suite"}
	f.added(t, suiteUID, "principal", "alice", "scope", "label:board=a", "expires_at", f.now.Add(time.Hour).Format(time.RFC3339))
	w, err := f.m.WatchGrant(suite, "card", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Admit(w.Claims); err != nil {
		t.Fatal("admit before reload", err)
	}
	f.h.Reload = func() (remotepolicy.Policy, error) { return policyFile(t, "board=z"), nil }
	if s := f.summary(t, "policy_reload"); s.Coordinators[0].Ceiling[0] != "board=z" {
		t.Fatalf("reload summary %+v", s)
	}
	if _, err := f.m.Admit(w.Claims); err == nil {
		t.Fatal("watcher admitted outside the narrowed ceiling")
	}
}

// TestStatusAdvertisesKeys also covers oidc, advertised while remote_oidc is on.
func TestStatusAdvertisesKeys(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct {
		watchers, keys, oidc bool
		want                 string
	}{{false, false, false, "labels"}, {true, false, false, "labels,watchers"}, {true, true, false, "keys,labels,watchers"}, {false, true, false, "keys,labels"},
		{false, false, true, "labels,oidc"}, {true, true, true, "keys,labels,oidc,watchers"}} {
		f.h.Watchers, f.h.Keys, f.h.OIDCOn = c.watchers, c.keys, c.oidc
		status, body := f.status(t, "")
		var st remoteproto.Status
		decoded(t, status, body, "remote_status", &st)
		if strings.Join(st.Features, ",") != c.want {
			t.Fatalf("%+v: %v", c, st.Features)
		}
	}
}
