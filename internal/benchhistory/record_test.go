package benchhistory

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

// fixture drives Record the way benchstate.Update will: snapshot, change, record.
type fixture struct {
	t     *testing.T
	db    *sql.DB
	state map[string]*model.Bench
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, db: upgraded(t), state: map[string]*model.Bench{}}
}

func (f *fixture) step(now string, change func(map[string]*model.Bench)) {
	f.t.Helper()
	before := Take(f.state)
	change(f.state)
	inTx(f.t, f.db, func(tx *sql.Tx) error { return Record(tx, before, f.state, now) })
}

// events returns every row of key, oldest first.
func (f *fixture) events(key string) []Event {
	f.t.Helper()
	rows, err := f.db.Query(`SELECT id,key,generation,at,kind,lease_id,lease_generation,holder,detail,count,last_at FROM bench_events WHERE key=? ORDER BY id`, key)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var detail string
		if err := rows.Scan(&e.ID, &e.Key, &e.Generation, &e.At, &e.Kind, &e.LeaseID, &e.LeaseGeneration, &e.Holder, &detail, &e.Count, &e.LastAt); err != nil {
			f.t.Fatal(err)
		}
		e.Detail = json.RawMessage(detail)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func kinds(events []Event) string {
	var k []string
	for _, e := range events {
		k = append(k, e.Kind)
	}
	return strings.Join(k, ",")
}

func workspace(id, phase string, generation uint32) *model.Bench {
	return &model.Bench{Key: "k", Workspace: &model.Workspace{ID: id, Phase: phase, Generation: generation}}
}

func TestCreatedThenSetupThenReady(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) {
		s["k"] = workspace("w1", "initializing", 2)
		s["k"].Workspace.Previous = "w0"
	})
	f.step("t2", func(s map[string]*model.Bench) { s["k"].Workspace.Phase = "prepared" })
	f.step("t3", func(s map[string]*model.Bench) { s["k"].Workspace.Phase = "ready" })
	f.step("t4", func(s map[string]*model.Bench) {}) // Nothing changed, nothing recorded.
	ev := f.events("k")
	if kinds(ev) != "created,setup_completed,ready" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	for i, e := range ev {
		if e.Generation != 2 || e.At != fmt.Sprintf("t%d", i+1) || e.Count != 1 {
			t.Fatalf("event %d: %+v", i, e)
		}
	}
	if string(ev[0].Detail) != `{"workspace_id":"w1","generation":2,"previous":"w0"}` {
		t.Fatalf("created detail %s", ev[0].Detail)
	}
}

func TestRecoveredInsteadOfCreated(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) {
		s["k"] = workspace("w1", "initializing", 0)
		s["k"].Workspace.RecoveredFrom = &model.WorkspaceRecovery{Repository: "r", BenchID: "old", Commit: "abc", ManifestSHA256: "m"}
	})
	ev := f.events("k")
	if kinds(ev) != "recovered" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	if string(ev[0].Detail) != `{"workspace_id":"w1","generation":0,"from_bench_id":"old","commit":"abc"}` {
		t.Fatalf("detail %s", ev[0].Detail)
	}
}

func TestLegacyBenchEvents(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) { s["l"] = &model.Bench{Key: "l", Repo: "r", Checkpoint: "c1"} })
	f.step("t2", func(s map[string]*model.Bench) { s["l"].Checkpoint = "c2" })
	f.step("t3", func(s map[string]*model.Bench) { s["l"].ArchivedAt = "t3" })
	f.step("t4", func(s map[string]*model.Bench) { s["l"].ReapedAt = "t4" })
	ev := f.events("l")
	if kinds(ev) != "created,checkpoint_confirmed,checkpoint_confirmed,archived,reaped" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	if string(ev[0].Detail) != `{"workspace_id":"","generation":0,"previous":""}` || string(ev[2].Detail) != `{"commit":"c2"}` {
		t.Fatalf("details %s %s", ev[0].Detail, ev[2].Detail)
	}
}

func TestNewGenerationIsCreatedAgainstEmptyPrior(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) {
		s["k"] = workspace("w1", "reclaimed", 0)
		s["k"].Lease = &model.Lease{ID: "L1", Generation: 1, Holder: "a"}
	})
	f.step("t2", func(s map[string]*model.Bench) {
		s["k"] = workspace("w2", "initializing", 2)
		s["k"].Lease = &model.Lease{ID: "L2", Generation: 1, Holder: "b"}
	})
	ev := f.events("k")
	if kinds(ev) != "created,leased,created,leased" || ev[2].Generation != 2 || ev[3].Holder != "b" {
		t.Fatalf("events %+v", ev)
	}
}

func TestLeaseKinds(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) { s["k"] = workspace("w1", "ready", 0) })
	f.step("t2", func(s map[string]*model.Bench) {
		s["k"].Lease = &model.Lease{ID: "L1", Generation: 1, Token: "tok", Holder: "alice"}
	})
	f.step("t3", func(s map[string]*model.Bench) { s["k"].Lease.Generation = 2; s["k"].Lease.Token = "tok2" })
	f.step("t4", func(s map[string]*model.Bench) { s["k"].Lease.StopRequested = true })
	f.step("t5", func(s map[string]*model.Bench) { s["k"].Lease = nil })
	ev := f.events("k")
	if kinds(ev) != "created,leased,lease_renewed,stop_requested,released" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	want := []struct {
		id  string
		gen uint64
	}{{"L1", 1}, {"L1", 2}, {"L1", 2}, {"L1", 2}}
	for i, w := range want {
		e := ev[i+1]
		if e.LeaseID != w.id || e.LeaseGeneration != w.gen || e.Holder != "alice" {
			t.Fatalf("event %s: %+v", e.Kind, e)
		}
	}
}

func TestLeaseReplacedRecordsReleaseThenLease(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) {
		s["k"] = workspace("w1", "ready", 0)
		s["k"].Lease = &model.Lease{ID: "L1", Generation: 3, Holder: "alice"}
	})
	f.step("t2", func(s map[string]*model.Bench) {
		s["k"].Lease = &model.Lease{ID: "L2", Generation: 1, Holder: "bob"}
	})
	ev := f.events("k")
	if kinds(ev) != "created,leased,released,leased" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	r, l := ev[2], ev[3]
	if r.LeaseID != "L1" || r.LeaseGeneration != 3 || r.Holder != "alice" || r.At != "t2" {
		t.Fatalf("released %+v", r)
	}
	if l.LeaseID != "L2" || l.LeaseGeneration != 1 || l.Holder != "bob" || l.ID <= r.ID {
		t.Fatalf("leased %+v", l)
	}
}

func TestCheckpointRecordedThenConfirmed(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) { s["k"] = workspace("w1", "ready", 0) })
	cp := &model.WorkspaceCheckpoint{GenerationID: "g1", Members: []model.WorkspaceCommit{{Name: "a", Commit: "c1"}, {Name: "b", Commit: "c2"}}}
	f.step("t2", func(s map[string]*model.Bench) { s["k"].Workspace.Pending = cp })
	f.step("t3", func(s map[string]*model.Bench) {
		done := *cp
		done.Seal = "seal"
		s["k"].Workspace.Pending = nil
		s["k"].Workspace.Checkpoint = &done
	})
	// The snapshot is a deep copy: changing a member in place is a new value.
	f.step("t4", func(s map[string]*model.Bench) { s["k"].Workspace.Checkpoint.Seal = "seal2" })
	ev := f.events("k")
	if kinds(ev) != "created,checkpoint_recorded,checkpoint_confirmed,checkpoint_confirmed" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	want := `{"generation_id":"g1","members":[{"name":"a","commit":"c1"},{"name":"b","commit":"c2"}]}`
	if string(ev[1].Detail) != want || string(ev[2].Detail) != want {
		t.Fatalf("details %s %s", ev[1].Detail, ev[2].Detail)
	}
}

func TestUnknownPhasePairIsPhaseChanged(t *testing.T) {
	f := newFixture(t)
	f.step("t1", func(s map[string]*model.Bench) { s["k"] = workspace("w1", "ready", 0) })
	f.step("t2", func(s map[string]*model.Bench) { s["k"].Workspace.Phase = "reclaiming" })
	f.step("t3", func(s map[string]*model.Bench) { s["k"].Workspace.Phase = "reclaimed" })
	ev := f.events("k")
	if kinds(ev) != "created,phase_changed,reclaimed" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	if string(ev[1].Detail) != `{"from":"ready","to":"reclaiming"}` {
		t.Fatalf("detail %s", ev[1].Detail)
	}
}

func TestNoTokenInAnyColumn(t *testing.T) {
	f := newFixture(t)
	rng := rand.New(rand.NewSource(33))
	f.step("t0", func(s map[string]*model.Bench) {
		s["a"] = workspace("w1", "ready", 0)
		s["b"] = &model.Bench{Key: "b"}
	})
	for n := 0; n < 500; n++ {
		key := []string{"a", "b"}[rng.Intn(2)]
		f.step(fmt.Sprintf("t%d", n+1), func(s map[string]*model.Bench) {
			b := s[key]
			token := fmt.Sprintf("tok-SECRET-%d", n)
			switch op := rng.Intn(5); {
			case op == 0 || b.Lease == nil:
				b.Lease = &model.Lease{ID: fmt.Sprintf("L%d", n), Generation: 1, Token: token, Holder: fmt.Sprintf("h%d", n%7)}
			case op == 1:
				b.Lease.Generation++
				b.Lease.Token = token
			case op == 2:
				b.Lease.StopRequested = true
				b.Lease.Token = token
			case op == 3:
				b.Lease = nil
			default:
				b.Lease.Token = token
			}
		})
	}
	for _, table := range []string{"bench_events", "bench_event_trims"} {
		rows, err := f.db.Query("SELECT * FROM " + table)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		seen := 0
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				s := fmt.Sprint(v)
				if b, ok := v.([]byte); ok {
					s = string(b)
				}
				if strings.Contains(s, "SECRET") {
					t.Fatalf("%s.%s holds a token: %v", table, cols[i], v)
				}
			}
			seen++
		}
		rows.Close()
		if table == "bench_events" && seen < 250 {
			t.Fatalf("only %d events from 500 transitions; the property is vacuous", seen)
		}
	}
}

func refuse(t *testing.T, f *fixture, key string, gen uint32, reason, now string) {
	t.Helper()
	inTx(t, f.db, func(tx *sql.Tx) error { return RecordRefusal(tx, key, gen, reason, now) })
}

func TestRefusalFolds(t *testing.T) {
	f := newFixture(t)
	f.step("t0", func(s map[string]*model.Bench) { s["k"] = workspace("w1", "ready", 2) })
	refuse(t, f, "k", 2, "unmerged work", "t1")
	refuse(t, f, "k", 2, "unmerged work", "t2")
	refuse(t, f, "k", 2, "unmerged work", "t3")
	refuse(t, f, "k", 2, "dirty tree", "t4")
	f.step("t5", func(s map[string]*model.Bench) { s["k"].Workspace.Phase = "archived" })
	refuse(t, f, "k", 2, "dirty tree", "t6")
	ev := f.events("k")
	if kinds(ev) != "created,archive_refused,archive_refused,archived,archive_refused" {
		t.Fatalf("kinds %s", kinds(ev))
	}
	first := ev[1]
	if first.Count != 3 || first.At != "t1" || first.LastAt != "t3" || first.Generation != 2 || string(first.Detail) != `{"reason":"unmerged work"}` {
		t.Fatalf("folded %+v", first)
	}
	if ev[2].Count != 1 || ev[2].At != "t4" || ev[2].LastAt != "t4" || ev[4].Count != 1 || ev[4].At != "t6" {
		t.Fatalf("separate rows %+v %+v", ev[2], ev[4])
	}
	refuse(t, f, "k", 3, "dirty tree", "t7") // Another generation never folds.
	if ev = f.events("k"); len(ev) != 6 {
		t.Fatalf("generation folded: %s", kinds(ev))
	}
}

func TestRefusalReasonCut(t *testing.T) {
	f := newFixture(t)
	// "é" is two bytes; 511 ASCII bytes put it across byte 512.
	reason := strings.Repeat("a", 511) + "é" + strings.Repeat("b", 1486) + "\xff"
	if len(reason) != 2000 {
		t.Fatalf("fixture length %d", len(reason))
	}
	refuse(t, f, "k", 0, reason, "t1")
	refuse(t, f, "k", 0, reason, "t2")
	ev := f.events("k")
	if len(ev) != 1 || ev[0].Count != 2 {
		t.Fatalf("events %s", kinds(ev))
	}
	var d struct{ Reason string }
	if err := json.Unmarshal(ev[0].Detail, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Reason) > MaxReasonBytes || !utf8.ValidString(d.Reason) || d.Reason != strings.Repeat("a", 511) {
		t.Fatalf("reason %d bytes, valid %v", len(d.Reason), utf8.ValidString(d.Reason))
	}
	refuse(t, f, "k", 0, "x\xffy", "t3")
	if ev = f.events("k"); string(ev[1].Detail) != `{"reason":"x�y"}` {
		t.Fatalf("invalid UTF-8 kept: %s", ev[1].Detail)
	}
}

func TestCapKeepsNewest(t *testing.T) {
	f := newFixture(t)
	f.step("t0", func(s map[string]*model.Bench) { s["k"] = workspace("w1", "ready", 0) })
	insertRaw(t, f.db, "k", MaxEventsPerBench-1)
	insertRaw(t, f.db, "other", 5)
	if n := len(f.events("k")); n != MaxEventsPerBench {
		t.Fatalf("fixture has %d rows", n)
	}
	f.step("t1", func(s map[string]*model.Bench) { s["k"].Lease = &model.Lease{ID: "L1", Generation: 1, Holder: "a"} })
	f.step("t2", func(s map[string]*model.Bench) { s["k"].Lease.Generation = 2 })
	refuse(t, f, "k", 0, "busy", "t3")
	ev := f.events("k")
	if len(ev) != MaxEventsPerBench {
		t.Fatalf("%d rows kept", len(ev))
	}
	if kinds(ev[len(ev)-3:]) != "leased,lease_renewed,archive_refused" || ev[0].At != "t00002" {
		t.Fatalf("kept wrong rows: first %+v, last %s", ev[0], kinds(ev[len(ev)-3:]))
	}
	p, err := List(f.db, "k", 0, 1)
	if err != nil || p.Dropped != 3 {
		t.Fatalf("dropped %d, %v", p.Dropped, err)
	}
	if n := len(f.events("other")); n != 5 {
		t.Fatalf("other key trimmed to %d", n)
	}
	if p, _ = List(f.db, "other", 0, 1); p.Dropped != 0 {
		t.Fatalf("other key dropped %d", p.Dropped)
	}
}
