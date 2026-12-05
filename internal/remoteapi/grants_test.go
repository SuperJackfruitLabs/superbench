package remoteapi

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"

	_ "modernc.org/sqlite"
)

const suiteUID uint32 = 990

// watching turns watchers on (handler, state and authority) with an empty grant cache and a "suite"
// coordinator holding ceiling, wires Caller as the daemon does, and labels
// the bench board=a as the coordinator's uid.
func watching(t *testing.T, f *fixture, ceiling ...string) {
	t.Helper()
	c := remotepolicy.Coordinator{Name: "suite", UID: suiteUID, MaxGrantHours: 24}
	for _, s := range ceiling {
		sel, err := benchlabels.ParseSelector(s)
		if err != nil {
			t.Fatal(err)
		}
		c.Ceiling = append(c.Ceiling, sel)
	}
	f.m.Grants, f.m.Policy, f.m.Watchers = remotegrant.NewCache(nil), remotepolicy.NewLive(remotepolicy.Policy{Coordinators: []remotepolicy.Coordinator{c}}), true
	f.h.Watchers = true
	f.h.Authority.AllowWatchers(true) // the daemon sets it from the same switch
	f.h.Caller = func(uid uint32) (remotestate.Caller, bool) { return f.m.CallerFor(uid, f.h.Operators) }
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.state, "bench.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE benches SET record=json_set(record,'$.Workspace.Labels',json('{"board":"a"}'),'$.Workspace.LabelsBy',?) WHERE key='card'`, suiteUID); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) grants(t *testing.T, uid uint32, op string, kv ...string) (int, []byte) {
	t.Helper()
	body := map[string]string{"version": remoteproto.Version, "operation": op}
	for i := 0; i+1 < len(kv); i += 2 {
		body[kv[i]] = kv[i+1]
	}
	return f.call(t, uid, "/v2/remote/grants", body)
}

func decoded(t *testing.T, status int, body []byte, op string, v any) {
	t.Helper()
	result, err := remoteproto.ParseResponse(body, status, op)
	if err != nil {
		t.Fatal(status, string(body), err)
	}
	if err := remoteproto.Decode(result, v); err != nil {
		t.Fatal(string(result), err)
	}
}

func (f *fixture) added(t *testing.T, uid uint32, kv ...string) remoteproto.Grant {
	t.Helper()
	var g remoteproto.Grant
	status, body := f.grants(t, uid, "grant_add", kv...)
	decoded(t, status, body, "grant_add", &g)
	return g
}

func (f *fixture) listed(t *testing.T, uid uint32, kv ...string) []remoteproto.Grant {
	t.Helper()
	var l remoteproto.GrantList
	status, body := f.grants(t, uid, "grant_list", kv...)
	decoded(t, status, body, "grant_list", &l)
	return l.Grants
}

func TestGrantRoutesOffWhenWatchersOff(t *testing.T) {
	f := newFixture(t)
	f.h.Caller = func(uid uint32) (remotestate.Caller, bool) { return f.m.CallerFor(uid, f.h.Operators) }
	status, body := f.grants(t, operator, "grant_add", "principal", "alice", "key", "card")
	if status != 404 {
		t.Fatal(status, string(body))
	}
	refusal(t, body, "grant_add", "watchers_off")
	status, body = f.watch(t, operator, "card", "alice", ed25519Line(t))
	if status != 404 {
		t.Fatal(status, string(body))
	}
	refusal(t, body, "watcher_certificate", "watchers_off")
	if f.states != 0 {
		t.Fatal("state opened with watchers off")
	}
}

func TestUnknownWorkspaceIsDistinctFromOff(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	status, body := f.watch(t, operator, "other", "alice", ed25519Line(t))
	if status != 404 {
		t.Fatal(status, string(body))
	}
	refusal(t, body, "watcher_certificate", "workspace_not_found")
	status, body = f.grants(t, operator, "grant_add", "principal", "alice", "key", "other")
	if status != 404 {
		t.Fatal(status, string(body))
	}
	refusal(t, body, "grant_add", "workspace_not_found")
	status, body = f.grants(t, operator, "grant_list", "key", "other")
	if status != 404 {
		t.Fatal(status, string(body))
	}
	refusal(t, body, "grant_list", "workspace_not_found")
	status, body = f.grants(t, operator, "grant_remove", "grant_id", strings.Repeat("e", 32))
	if status != 404 {
		t.Fatal(status, string(body))
	}
	refusal(t, body, "grant_remove", "not_found")
}

func TestReaderCannotGrantOrWatch(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	for _, uid := range []uint32{reader, 4242} {
		for _, op := range []string{"grant_add", "grant_list", "grant_remove"} {
			status, body := f.grants(t, uid, op, "principal", "alice", "key", "card")
			if status != 403 {
				t.Fatal(uid, op, status, string(body))
			}
			refusal(t, body, op, "forbidden")
		}
		status, body := f.watch(t, uid, "card", "alice", ed25519Line(t))
		if status != 403 {
			t.Fatal(uid, status, string(body))
		}
		refusal(t, body, "watcher_certificate", "forbidden")
	}
	f.h.Caller = nil
	if status, _ := f.grants(t, operator, "grant_list"); status != 403 {
		t.Fatal("no Caller wired, yet an operator was served", status)
	}
	if f.states != 0 {
		t.Fatal("state opened for a refused caller", f.states)
	}
}

func TestOperatorGrantAddListRemove(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	f.now = f.now.Add(500 * time.Millisecond) // a fraction never reaches the wire
	id := f.record(t).Workspace.ID
	g := f.added(t, operator, "principal", "alice", "key", "card")
	want := remoteproto.Grant{GrantID: g.GrantID, Principal: "alice", Scope: "bench:" + id, Mode: "read", CreatedBy: "operator:1000", CreatedAt: "2026-11-24T12:00:00Z"}
	if g != want || len(g.GrantID) != 32 {
		t.Fatalf("added %+v", g)
	}
	f.now = f.now.Add(time.Minute)
	label := f.added(t, operator, "principal", "bob", "scope", "label:board=a", "expires_at", "2026-11-24T20:00:00Z")
	if label.Scope != "label:board=a" || label.ExpiresAt != "2026-11-24T20:00:00Z" || label.CreatedAt != "2026-11-24T12:01:00Z" {
		t.Fatalf("label grant %+v", label)
	}
	if got := f.listed(t, operator); len(got) != 2 || got[0] != label || got[1] != g {
		t.Fatalf("list not newest first: %+v", got)
	}
	if got := f.listed(t, operator, "principal", "alice", "key", "card"); len(got) != 1 || got[0] != g {
		t.Fatalf("filtered list %+v", got)
	}
	status, body := f.grants(t, operator, "grant_list")
	if !strings.Contains(string(body), `"removed_at":""`) || strings.Contains(string(body), ".5") {
		t.Fatal("grant times", status, string(body))
	}
	f.now = f.now.Add(time.Minute)
	var removed remoteproto.Grant
	status, body = f.grants(t, operator, "grant_remove", "grant_id", g.GrantID)
	decoded(t, status, body, "grant_remove", &removed)
	if removed.GrantID != g.GrantID || removed.RemovedAt != "2026-11-24T12:02:00Z" {
		t.Fatalf("removed %+v", removed)
	}
	if got := f.listed(t, operator, "principal", "alice"); len(got) != 0 {
		t.Fatalf("removed grant still listed %+v", got)
	}
	status, body = f.grants(t, operator, "grant_remove", "grant_id", g.GrantID)
	if status != 404 {
		t.Fatal("second removal", status, string(body))
	}
	refusal(t, body, "grant_remove", "not_found")
	status, body = f.grants(t, operator, "grant_add", "principal", "alice", "scope", "bench:nothex")
	if status != 400 {
		t.Fatal("bad scope", status, string(body))
	}
	refusal(t, body, "grant_add", "invalid_request")
}

// TestHostGrantOperatorOnly: the socket carries the host scope; an operator
// adds it (read, every bench) and a coordinator is refused even inside a
// ceiling of every board.
func TestHostGrantOperatorOnly(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=*")
	g := f.added(t, operator, "principal", "accounts:prn_1", "scope", "host")
	if g.Scope != "host" || g.Mode != "read" || g.CreatedBy != "operator:1000" {
		t.Fatalf("host grant %+v", g)
	}
	status, body := f.grants(t, suiteUID, "grant_add", "principal", "alice", "scope", "host", "expires_at", f.now.Add(time.Hour).Format(time.RFC3339))
	if status != 403 {
		t.Fatal("coordinator host grant", status, string(body))
	}
	refusal(t, body, "grant_add", "forbidden")
}

func TestGrantListCapped(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	for i := range remoteproto.MaxGrantList + 1 {
		f.m.Grants.Put(remotegrant.Grant{ID: fmt.Sprintf("%032x", i), Principal: "alice", Scope: "label:board=a", Mode: "read", CreatedBy: "operator:1000", CreatedAt: f.now.Add(time.Duration(i) * time.Second)})
	}
	got := f.listed(t, operator)
	if len(got) != remoteproto.MaxGrantList || got[0].CreatedAt != f.now.Add(remoteproto.MaxGrantList*time.Second).Format(time.RFC3339) {
		t.Fatal("list not capped to the newest", len(got), got[0])
	}
}

func TestCoordinatorGrantOutsideCeilingForbidden(t *testing.T) {
	f := newFixture(t)
	watching(t, f, "board=z")
	soon := f.now.Add(time.Hour).Format(time.RFC3339)
	for name, kv := range map[string][]string{
		"bench-outside": {"principal", "alice", "key", "card", "expires_at", soon},
		"label-outside": {"principal", "alice", "scope", "label:board=a", "expires_at", soon},
		"no-expiry":     {"principal", "alice", "scope", "label:board=z"},
		"too-long":      {"principal", "alice", "scope", "label:board=z", "expires_at", f.now.Add(25 * time.Hour).Format(time.RFC3339)},
	} {
		status, body := f.grants(t, suiteUID, "grant_add", kv...)
		if status != 403 {
			t.Fatal(name, status, string(body))
		}
		refusal(t, body, "grant_add", "forbidden")
	}
	inside := f.added(t, suiteUID, "principal", "alice", "scope", "label:board=z", "expires_at", soon)
	if inside.CreatedBy != "coordinator:suite" {
		t.Fatalf("coordinator grant %+v", inside)
	}
	other := f.added(t, operator, "principal", "alice", "key", "card")
	if got := f.listed(t, suiteUID); len(got) != 1 || got[0] != inside {
		t.Fatalf("coordinator sees grants it did not make: %+v", got)
	}
	status, body := f.grants(t, suiteUID, "grant_remove", "grant_id", other.GrantID)
	if status != 403 {
		t.Fatal("coordinator removed an operator grant", status, string(body))
	}
	refusal(t, body, "grant_remove", "forbidden")
}
