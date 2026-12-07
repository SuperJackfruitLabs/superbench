package webread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/history"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// The fixture's records are projections, not lifecycle-valid workspaces, so
// the tests decode them without benchstate's lifecycle validation. Everything
// else (the state lock, schema check, history, runs and receipts) is real.
func init() {
	loadRecords = func(r benchstate.Reader) (benchstate.Database, error) {
		rows, err := r.Query("SELECT key,record FROM benches")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := benchstate.Database{}
		for rows.Next() {
			var key, raw string
			if err = rows.Scan(&key, &raw); err != nil {
				return nil, err
			}
			var b *model.Bench
			if err = json.Unmarshal([]byte(raw), &b); err != nil {
				return nil, err
			}
			out[key] = b
		}
		return out, rows.Err()
	}
}

type fixture struct {
	t     *testing.T
	state string
	db    *sql.DB
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	state := t.TempDir()
	db, err := statestore.Open(filepath.Join(state, "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fixture{t: t, state: state, db: db, now: t0.Add(time.Hour)}
	f.tx(func(tx *sql.Tx) error { return benchstate.Migrate(tx, state, nil) })
	return f
}

func (f *fixture) tx(fn func(*sql.Tx) error) {
	f.t.Helper()
	tx, err := f.db.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		f.t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error { _, err := tx.Exec(q, args...); return err })
}

func benchID(c string) string { return strings.Repeat(c, 32) }

// workspace is a ready workspace bench of two members with a confirmed
// checkpoint, labelled team=<team> by uid 1000.
func (f *fixture) workspace(key, id, team string, lease *model.Lease) *model.Bench {
	f.t.Helper()
	b := &model.Bench{Key: key, QuotaBytes: 4096, Lease: lease, Workspace: &model.Workspace{
		ID: id, CheckpointRepository: "api", Phase: "ready", Labels: map[string]string{"team": team}, LabelsBy: 1000,
		Members: []model.WorkspaceMember{
			{Name: "web", Repository: "/srv/web.git", Branch: "bench/" + key, Base: "main", Path: "/srv/data/" + key + "/web", ObjectFormat: "sha1"},
			{Name: "api", Repository: "/srv/api.git", Branch: "bench/" + key, Base: "main", Path: "/srv/data/" + key + "/api", ObjectFormat: "sha1"},
		},
		Checkpoint: &model.WorkspaceCheckpoint{GenerationID: strings.Repeat("e", 32), Seal: strings.Repeat("5", 40), Digest: strings.Repeat("d", 64),
			Members: []model.WorkspaceCommit{{Name: "web", Commit: strings.Repeat("1", 40)}, {Name: "api", Commit: strings.Repeat("2", 40)}}},
	}}
	raw, err := json.Marshal(b)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec("INSERT INTO benches(key,record) VALUES(?,?)", key, string(raw))
	return b
}

func (f *fixture) event(key, kind string, at time.Time, leaseID, holder, detail string) {
	f.t.Helper()
	if detail == "" {
		detail = "{}"
	}
	lg := 0
	if leaseID != "" {
		lg = 1
	}
	f.exec(`INSERT INTO bench_events(key,generation,at,kind,lease_id,lease_generation,holder,detail,count,last_at) VALUES(?,0,?,?,?,?,?,?,1,'')`,
		key, at.Format(time.RFC3339Nano), kind, leaseID, lg, holder, detail)
}

func (f *fixture) run(key, id string, started time.Time, exit *int) {
	f.t.Helper()
	r := history.Record{ID: id, Key: key, Holder: "worker", StartedAt: started}
	if exit != nil {
		r.SealedAt, r.ExitCode = started.Add(time.Minute), exit
	}
	f.tx(func(tx *sql.Tx) error { return history.Start(tx, r) })
}

func (f *fixture) reader() Reader {
	return Reader{Store: bench.Store{State: f.state}, Policy: func() remotepolicy.Policy { return remotepolicy.Policy{} }, Now: func() time.Time { return f.now }}
}

func grant(principal, scope string) remotegrant.Grant {
	return remotegrant.Grant{ID: "g-" + scope, Principal: principal, Scope: scope, Mode: remotegrant.ModeRead, CreatedBy: remotegrant.OperatorCreator(0), CreatedAt: t0}
}

func viewer(scopes ...string) Viewer {
	v := Viewer{Principal: "ana"}
	for _, s := range scopes {
		v.Grants = append(v.Grants, grant("ana", s))
	}
	return v
}

// observe runs one observation and holds its reply to the contract.
func observe(t *testing.T, r Reader, v Viewer, o webproto.Observation) (any, error) {
	t.Helper()
	got, err := r.Observe(context.Background(), v, o)
	if err != nil {
		return nil, err
	}
	raw, err := webproto.EncodeObservation(o, 200, got)
	if err != nil {
		t.Fatalf("reply breaks the contract: %v", err)
	}
	if _, err = webproto.ParseReply(raw, 200, o); err != nil {
		t.Fatal(err)
	}
	return got.(webproto.Observed).Result, nil
}

func TestInventoryOnlyCoveredBenches(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", nil)
	f.workspace("beta", benchID("b"), "y", &model.Lease{ID: "lease-b", Generation: 1, Token: "secret-token", Holder: "worker"})
	f.workspace("gamma", benchID("c"), "x", nil)
	r := f.reader()

	got, err := observe(t, r, viewer("label:team=x"), webproto.Observation{Operation: webproto.OpInventory})
	if err != nil {
		t.Fatal(err)
	}
	inv := got.(*webproto.InventoryResult)
	if len(inv.Items) != 2 || inv.Items[0].Key != "alpha" || inv.Items[1].Key != "gamma" || !inv.Complete {
		t.Fatalf("label grant inventory %+v", inv)
	}
	item := inv.Items[0]
	if item.Kind != "workspace" || item.Availability != "unleased" || item.HeldSince != nil || item.NeedsPerson == nil || len(*item.NeedsPerson) != 0 ||
		strings.Join(item.MemberNames, ",") != "api,web" || item.Checkpoint == nil || item.Checkpoint.Members[0].Name != "api" {
		t.Fatalf("item %+v", item)
	}
	if st := item.Storage; st.Used.Available || !st.Quota.Available || st.Quota.Bytes != 4096 || !st.Allocated.Available || st.Allocated.Bytes != 4096 {
		t.Fatalf("storage %+v", st)
	}
	// A first page naming a snapshot it does not have is refused.
	if _, err = r.Observe(context.Background(), viewer("label:team=x"), webproto.Observation{Operation: webproto.OpInventory, Snapshot: strings.Repeat("0", 64)}); !errors.Is(err, ErrStale) {
		t.Fatalf("first page, other snapshot: %v", err)
	}

	got, err = observe(t, r, viewer("bench:"+benchID("b")), webproto.Observation{Operation: webproto.OpInventory})
	if err != nil {
		t.Fatal(err)
	}
	inv = got.(*webproto.InventoryResult)
	if len(inv.Items) != 1 || inv.Items[0].Key != "beta" || inv.Items[0].Availability != "held" || inv.Items[0].Holder == nil ||
		inv.Items[0].HeldSince == nil || inv.Items[0].HeldSince.Known {
		t.Fatalf("bench grant inventory %+v", inv)
	}

	got, err = observe(t, r, viewer(), webproto.Observation{Operation: webproto.OpInventory})
	if err != nil || len(got.(*webproto.InventoryResult).Items) != 0 {
		t.Fatalf("no grants: %v %+v", err, got)
	}

	// Pages: one item each, the continuation bound to the first snapshot.
	o := webproto.Observation{Operation: webproto.OpInventory, Limit: 1}
	first, err := r.Observe(context.Background(), viewer("label:team=x"), o)
	if err != nil {
		t.Fatal(err)
	}
	page := first.(webproto.Observed)
	p1 := page.Result.(*webproto.InventoryResult)
	if len(p1.Items) != 1 || p1.Complete || p1.NextCursor == "" {
		t.Fatalf("first page %+v", p1)
	}
	next := webproto.Observation{Operation: webproto.OpInventory, Limit: 1, Snapshot: page.Snapshot, Cursor: p1.NextCursor}
	got, err = observe(t, r, viewer("label:team=x"), next)
	if err != nil {
		t.Fatal(err)
	}
	if p2 := got.(*webproto.InventoryResult); len(p2.Items) != 1 || p2.Items[0].Key != "gamma" || !p2.Complete {
		t.Fatalf("second page %+v", p2)
	}
	// The covered set changed: the continuation is stale, not restarted.
	if _, err = r.Observe(context.Background(), viewer("label:team=x", "label:team=y"), next); !errors.Is(err, ErrStale) {
		t.Fatalf("changed set: %v", err)
	}
	// A cursor not made for this snapshot is refused.
	bad := next
	bad.Cursor = "0000000000000000_alpha"
	if _, err = r.Observe(context.Background(), viewer("label:team=x"), bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("forged cursor: %v", err)
	}
}

func TestHostNeedsHostScope(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", &model.Lease{ID: "l1", Generation: 1, Holder: "worker"})
	f.workspace("beta", benchID("b"), "y", nil)
	r := f.reader()
	host := webproto.Observation{Operation: webproto.OpHost}
	unknown := webproto.Observation{Operation: webproto.OpNow, Key: "nope", BenchID: benchID("f")}

	_, missing := r.Observe(context.Background(), viewer("label:team=x"), unknown)
	if !errors.Is(missing, ErrNotFound) {
		t.Fatalf("unknown key: %v", missing)
	}
	keyList := viewer()
	keyList.HostWide = true
	keyList.Grants = []remotegrant.Grant{{ID: "k", Principal: "ana", Scope: "host", Mode: remotegrant.ModeRead, CreatedBy: remotegrant.KeyListCreator("ana"), CreatedAt: t0}}
	notWide := viewer("host")
	for name, v := range map[string]Viewer{"label grant": viewer("label:team=x"), "key list host grant": keyList, "host grant, not host-wide": notWide, "none": viewer()} {
		_, err := r.Observe(context.Background(), v, host)
		if err != missing {
			t.Fatalf("%s: %v, want the unknown key's %v", name, err, missing)
		}
	}
	operator := viewer("host")
	operator.HostWide = true
	got, err := observe(t, r, operator, host)
	if err != nil {
		t.Fatal(err)
	}
	h := got.(*webproto.HostResult)
	if h.Benches != 2 || h.BenchesHeld != 1 || h.Host.ID == "" {
		t.Fatalf("host %+v", h)
	}
	// The host grant reads every bench, but a missing key stays missing.
	if _, err = r.Observe(context.Background(), operator, unknown); err != missing {
		t.Fatalf("host grant, unknown key: %v", err)
	}
	if _, err = observe(t, r, operator, webproto.Observation{Operation: webproto.OpNow, Key: "beta", BenchID: benchID("b")}); err != nil {
		t.Fatal(err)
	}
}

func TestNotFoundIsOneReply(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", nil)
	f.workspace("beta", benchID("b"), "y", nil)
	r := f.reader()
	v := viewer("label:team=x")
	var errs []error
	for _, o := range []webproto.Observation{
		{Operation: webproto.OpNow, Key: "beta", BenchID: benchID("b")},            // out of scope
		{Operation: webproto.OpNow, Key: "nope", BenchID: benchID("b")},            // no such key
		{Operation: webproto.OpNow, Key: "alpha", BenchID: benchID("f")},           // a different bench ID
		{Operation: webproto.OpTimeline, Key: "beta", BenchID: benchID("b")},       // out of scope
		{Operation: webproto.OpTree, Key: "beta", BenchID: benchID("b")},           // out of scope, content
		{Operation: webproto.OpTree, Key: "nope", BenchID: benchID("b"), Path: ""}, // missing, content
	} {
		_, err := r.Observe(context.Background(), v, o)
		errs = append(errs, err)
	}
	for i, err := range errs {
		if err != ErrNotFound || Code(err) != webproto.CodeNotFound {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	// In scope, with no content reader: content_unavailable, after the grant check.
	_, err := r.Observe(context.Background(), v, webproto.Observation{Operation: webproto.OpTree, Key: "alpha", BenchID: benchID("a"), Snapshot: benchSnapshot("ana", "alpha", benchID("a"))})
	if !errors.Is(err, ErrContentUnavailable) || Code(err) != webproto.CodeContentUnavailable {
		t.Fatalf("content: %v", err)
	}
}

func TestNowHeldSinceFromHistory(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", &model.Lease{ID: "lease-new", Generation: 2, Token: "secret-token", Holder: "worker"})
	f.workspace("beta", benchID("b"), "x", &model.Lease{ID: "lease-old", Generation: 1, Holder: "worker"})
	f.workspace("gamma", benchID("c"), "x", nil)
	f.event("alpha", "history_started", t0, "", "", "")
	f.event("alpha", "leased", t0.Add(time.Minute), "lease-prev", "other", "")
	f.event("alpha", "released", t0.Add(2*time.Minute), "lease-prev", "other", "")
	f.event("alpha", "leased", t0.Add(3*time.Minute), "lease-new", "worker", "")
	f.event("alpha", "checkpoint_confirmed", t0.Add(4*time.Minute), "lease-new", "worker", `{"generation_id":"`+strings.Repeat("e", 32)+`","members":[]}`)
	f.event("alpha", "checkpoint_confirmed", t0.Add(4*time.Minute+30*time.Second), "lease-new", "worker", `{"generation_id":"`+strings.Repeat("f", 32)+`","members":[]}`)
	f.event("alpha", "lease_renewed", t0.Add(5*time.Minute), "lease-new", "worker", "")
	// beta's current lease has no leased event; an earlier lease's does not count.
	f.event("beta", "leased", t0, "lease-ancient", "other", "")
	f.event("beta", "released", t0.Add(time.Minute), "lease-ancient", "other", "")
	r := f.reader()
	v := viewer("label:team=x")

	got, err := observe(t, r, v, webproto.Observation{Operation: webproto.OpNow, Key: "alpha", BenchID: benchID("a")})
	if err != nil {
		t.Fatal(err)
	}
	now := got.(*webproto.NowResult)
	if !now.HeldSince.Known || !now.HeldSince.At.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("held since %+v", now.HeldSince)
	}
	// No terminal mirror (r.Terminal nil), as after a restart: last write
	// unknown, terminal not live.
	if now.LastWrite.Known || now.TerminalLive || now.NeedsPerson == nil || len(now.NeedsPerson) != 0 || now.Holder == nil || now.Holder.Display != "worker" {
		t.Fatalf("now %+v", now)
	}
	if c := now.CheckpointConfirmedAt; c == nil || !c.Known || !c.At.Equal(t0.Add(4*time.Minute)) {
		t.Fatalf("confirmed at %+v", c)
	}

	got, err = observe(t, r, v, webproto.Observation{Operation: webproto.OpNow, Key: "beta", BenchID: benchID("b")})
	if err != nil {
		t.Fatal(err)
	}
	if b := got.(*webproto.NowResult); b.HeldSince.Known || b.Availability != "held" || b.CheckpointConfirmedAt == nil || b.CheckpointConfirmedAt.Known {
		t.Fatalf("lease before history: %+v", b)
	}
	got, err = observe(t, r, v, webproto.Observation{Operation: webproto.OpNow, Key: "gamma", BenchID: benchID("c")})
	if err != nil {
		t.Fatal(err)
	}
	if g := got.(*webproto.NowResult); g.HeldSince.Known || g.Holder != nil || g.Availability != "unleased" {
		t.Fatalf("unleased: %+v", g)
	}
	// A named snapshot must be this bench's.
	if _, err = r.Observe(context.Background(), v, webproto.Observation{Operation: webproto.OpNow, Key: "alpha", BenchID: benchID("a"), Snapshot: strings.Repeat("0", 64)}); !errors.Is(err, ErrStale) {
		t.Fatalf("other snapshot: %v", err)
	}
	raw, _ := json.Marshal(now)
	if strings.Contains(string(raw), "secret-token") || strings.Contains(string(raw), "lease-new") {
		t.Fatalf("lease token or ID leaked: %s", raw)
	}
}

func TestTimelineMergesHistoryRunsAndReceipts(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", nil)
	f.event("alpha", "created", t0, "", "", `{"workspace_id":"`+benchID("a")+`","generation":0,"previous":""}`)
	f.event("alpha", "leased", t0.Add(2*time.Minute), "lease-1", "worker", "")
	f.event("alpha", "phase_changed", t0.Add(2*time.Minute), "", "", `{"from":"initializing","to":"materializing"}`)
	f.exec(`INSERT INTO bench_events(key,generation,at,kind,detail,count,last_at) VALUES('alpha',0,?,'archive_refused',?,3,?)`,
		t0.Add(4*time.Minute).Format(time.RFC3339Nano), `{"reason":"fetch from mirror /srv/data/mirrors/api.git: exit status 128"}`, t0.Add(9*time.Minute).Format(time.RFC3339Nano))
	f.event("beta", "leased", t0.Add(5*time.Minute), "lease-x", "someone", "")
	// A phase outside the contract's list leaves out its row, not the page.
	f.event("alpha", "phase_changed", t0.Add(5*time.Minute), "", "", `{"from":"ready","to":"someday"}`)
	// Another generation of the key is another bench.
	f.exec(`INSERT INTO bench_events(key,generation,at,kind) VALUES('alpha',1,?,'ready')`, t0.Add(5*time.Minute).Format(time.RFC3339Nano))
	f.exec(`INSERT INTO bench_event_trims(key,dropped) VALUES('alpha',7)`)
	zero, killed := 0, -9
	f.run("alpha", benchID("1"), t0.Add(time.Minute), &zero)
	f.run("alpha", benchID("2"), t0.Add(4*time.Minute), &killed)
	f.run("alpha", benchID("3"), t0.Add(6*time.Minute), nil)
	f.run("beta", benchID("4"), t0.Add(7*time.Minute), &zero)
	f.exec(`INSERT INTO setup_receipts(bench,digest,run_id,completed) VALUES(?,?,?,?)`, "workspace:"+benchID("a")+":api", strings.Repeat("9", 64), benchID("1"), t0.Add(3*time.Minute).Format(time.RFC3339Nano))
	f.exec(`INSERT INTO setup_receipts(bench,digest,run_id,completed) VALUES(?,?,?,?)`, "workspace:"+benchID("b")+":api", strings.Repeat("9", 64), benchID("4"), t0.Add(8*time.Minute).Format(time.RFC3339Nano))
	r := f.reader()
	v := viewer("label:team=x")
	o := webproto.Observation{Operation: webproto.OpTimeline, Key: "alpha", BenchID: benchID("a")}

	got, err := observe(t, r, v, o)
	if err != nil {
		t.Fatal(err)
	}
	tl := got.(*webproto.TimelineResult)
	var order []string
	for _, it := range tl.Items {
		switch it.Source {
		case "history":
			order = append(order, it.Kind)
		case "run":
			order = append(order, "run:"+it.RunID[:1]+":"+it.Outcome)
		default:
			order = append(order, "setup:"+it.Outcome)
		}
	}
	want := "run:3:unknown,archive_refused,run:2:unknown,setup:known,phase_changed,leased,run:1:known,created"
	if strings.Join(order, ",") != want || tl.Dropped != 7 || tl.Coverage != "retained" || !tl.Complete {
		t.Fatalf("timeline %s dropped %d coverage %s complete %v", strings.Join(order, ","), tl.Dropped, tl.Coverage, tl.Complete)
	}
	refusal := tl.Items[1]
	if refusal.Detail == nil || refusal.Detail.Reason != "mirror_unavailable" || refusal.Count == nil || *refusal.Count != 3 || refusal.LastAt == nil {
		t.Fatalf("refusal %+v", refusal)
	}
	if signal := tl.Items[2]; signal.ExitCode != nil || signal.FinishedAt == nil {
		t.Fatalf("signal death %+v", signal)
	}
	if ok := tl.Items[6]; ok.ExitCode == nil || *ok.ExitCode != 0 {
		t.Fatalf("known run %+v", ok)
	}
	raw, err := json.Marshal(tl)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"/srv/data", "exit status", "lease-1", "workspace_id", "generation_id", "someone"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("timeline leaks %q: %s", leak, raw)
		}
	}
	if created := tl.Items[7]; created.Detail != nil {
		t.Fatalf("created detail exposed: %+v", created.Detail)
	}

	// Pages of three, newest first, the continuation bound to the snapshot.
	o.Limit = 3
	first, err := r.Observe(context.Background(), v, o)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := first.(webproto.Observed).Snapshot
	page := first.(webproto.Observed).Result.(*webproto.TimelineResult)
	var paged []webproto.TimelineItem
	paged = append(paged, page.Items...)
	for !page.Complete {
		next := webproto.Observation{Operation: webproto.OpTimeline, Key: "alpha", BenchID: benchID("a"), Limit: 3, Snapshot: snapshot, Cursor: page.NextCursor}
		got, err = observe(t, r, v, next)
		if err != nil {
			t.Fatal(err)
		}
		page = got.(*webproto.TimelineResult)
		paged = append(paged, page.Items...)
	}
	if len(paged) != len(tl.Items) {
		t.Fatalf("paged %d items, whole %d", len(paged), len(tl.Items))
	}
	for i := range paged {
		if paged[i].Source != tl.Items[i].Source || paged[i].ID != tl.Items[i].ID || paged[i].RunID != tl.Items[i].RunID {
			t.Fatalf("page item %d differs", i)
		}
	}
	other := webproto.Observation{Operation: webproto.OpTimeline, Key: "alpha", BenchID: benchID("a"), Snapshot: strings.Repeat("0", 64), Cursor: "x"}
	if _, err = r.Observe(context.Background(), v, other); !errors.Is(err, ErrStale) {
		t.Fatalf("other snapshot: %v", err)
	}
	other.Cursor = ""
	if _, err = r.Observe(context.Background(), v, other); !errors.Is(err, ErrStale) {
		t.Fatalf("first page, other snapshot: %v", err)
	}
}

// Runs are matched by key, so a run older than the generation's oldest
// retained event may be an earlier bench's: it is not shown, and a bench with
// no retained history shows no runs at all.
func TestTimelineRunsOnlySinceRetainedHistory(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", nil)
	f.workspace("beta", benchID("b"), "x", nil)
	f.event("alpha", "history_started", t0, "", "", "")
	zero := 0
	f.run("alpha", benchID("1"), t0.Add(-time.Hour), &zero)
	f.run("alpha", benchID("2"), t0.Add(time.Minute), &zero)
	f.run("beta", benchID("3"), t0.Add(time.Minute), &zero)
	r := f.reader()
	v := viewer("bench:"+benchID("a"), "bench:"+benchID("b"))
	runs := func(key, id string) []string {
		t.Helper()
		got, err := observe(t, r, v, webproto.Observation{Operation: webproto.OpTimeline, Key: key, BenchID: id})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range got.(*webproto.TimelineResult).Items {
			if it.Source == "run" {
				out = append(out, it.RunID)
			}
		}
		return out
	}
	if got := runs("alpha", benchID("a")); len(got) != 1 || got[0] != benchID("2") {
		t.Fatalf("alpha runs %v", got)
	}
	if got := runs("beta", benchID("b")); len(got) != 0 {
		t.Fatalf("beta runs with no history %v", got)
	}
}

func TestCheckGrantPerCall(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", nil)
	r := f.reader()
	v := viewer("label:team=x")
	v.Grants[0].ExpiresAt = f.now.Add(10 * time.Minute)
	o := webproto.Observation{Operation: webproto.OpNow, Key: "alpha", BenchID: benchID("a")}
	if _, err := observe(t, r, v, o); err != nil {
		t.Fatal(err)
	}
	removed := v
	removed.Grants = []remotegrant.Grant{v.Grants[0]}
	removed.Grants[0].RemovedAt = f.now
	if _, err := r.Observe(context.Background(), removed, o); err != ErrNotFound {
		t.Fatalf("removed grant: %v", err)
	}
	f.now = f.now.Add(11 * time.Minute)
	if _, err := r.Observe(context.Background(), v, o); err != ErrNotFound {
		t.Fatalf("expired grant: %v", err)
	}
	inv, err := observe(t, r, v, webproto.Observation{Operation: webproto.OpInventory})
	if err != nil || len(inv.(*webproto.InventoryResult).Items) != 0 {
		t.Fatalf("expired grant inventory: %v %+v", err, inv)
	}
}

func TestRefusalCode(t *testing.T) {
	for raw, want := range map[string]string{
		"aggregate member api is not merged into main":             "unmerged",
		"task checkpoint unmerged at /srv/x":                       "unmerged",
		"aggregate archive requires a complete stopped checkpoint": "checkpoint_unconfirmed",
		"aggregate checkout differs from its complete checkpoint":  "checkpoint_unconfirmed",
		"open /srv/data/alpha/api: permission denied":              "workspace_unreadable",
		"aggregate member worktree registration is missing":        "workspace_unreadable",
		"fetch https://example.invalid/repo.git: mirror timeout":   "mirror_unavailable",
		"": "other",
		"insufficient state space for durable lifecycle intent": "other",
		"\x00 something nobody planned for ✓":                   "other",
	} {
		if got := refusalCode(raw); got != want {
			t.Errorf("refusalCode(%q) = %q, want %q", raw, got, want)
		}
	}
}

// fakeTerminal is a terminal mirror with one input and one live bench.
type fakeTerminal struct {
	at   time.Time
	live string
}

func (f fakeTerminal) LastWrite(id string) (time.Time, bool) { return f.at, id == f.live }
func (f fakeTerminal) Live(id string) bool                   { return id == f.live }

// now.last_write and now.terminal_live come from the terminal mirror, per
// bench: known and live for the bench that had input, unknown and not live
// for another.
func TestNowLastWriteAndLive(t *testing.T) {
	f := newFixture(t)
	f.workspace("alpha", benchID("a"), "x", nil)
	f.workspace("beta", benchID("b"), "x", nil)
	r := f.reader()
	at := t0.Add(30*time.Minute + 1500*time.Microsecond)
	r.Terminal = fakeTerminal{at: at, live: benchID("a")}
	v := viewer("label:team=x")
	got, err := observe(t, r, v, webproto.Observation{Operation: webproto.OpNow, Key: "alpha", BenchID: benchID("a")})
	if err != nil {
		t.Fatal(err)
	}
	if a := got.(*webproto.NowResult); !a.LastWrite.Known || !a.LastWrite.At.Equal(at) || !a.TerminalLive {
		t.Fatalf("alpha %+v", a)
	}
	got, err = observe(t, r, v, webproto.Observation{Operation: webproto.OpNow, Key: "beta", BenchID: benchID("b")})
	if err != nil {
		t.Fatal(err)
	}
	if b := got.(*webproto.NowResult); b.LastWrite.Known || b.TerminalLive {
		t.Fatalf("beta %+v", b)
	}
	// Visible is the same grant check: a bench outside the grants, another
	// ID and a missing key are one ErrNotFound.
	ctx := context.Background()
	if err := r.Visible(ctx, v, "alpha", benchID("a")); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"alpha", benchID("b")}, {"nope", benchID("a")}} {
		if err := r.Visible(ctx, v, c[0], c[1]); !errors.Is(err, ErrNotFound) {
			t.Fatal(c, err)
		}
	}
	if err := r.Visible(ctx, viewer("label:team=y"), "alpha", benchID("a")); !errors.Is(err, ErrNotFound) {
		t.Fatal("uncovered", err)
	}
}
