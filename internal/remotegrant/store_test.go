package remotegrant

import (
	"database/sql"
	"errors"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
)

// state opens a database migrated through the real schema 32 upgrade.
func state(t *testing.T) *sql.DB {
	t.Helper()
	db, err := statestore.Open(filepath.Join(t.TempDir(), "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec("CREATE TABLE benches (key TEXT PRIMARY KEY, record TEXT NOT NULL CHECK(json_valid(record)))"); err != nil {
		t.Fatal(err)
	}
	if err = in(db, func(tx *sql.Tx) error { return remoteschema.Upgrade(tx, 30) }); err != nil {
		t.Fatal(err)
	}
	return db
}

func in(db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func insert(t *testing.T, db *sql.DB, g Grant, now time.Time) Grant {
	t.Helper()
	var out Grant
	if err := in(db, func(tx *sql.Tx) (err error) { out, err = Insert(tx, g, now); return }); err != nil {
		t.Fatal(err)
	}
	return out
}

func read(principal, scope, creator string, expires time.Time) Grant {
	return Grant{Principal: principal, Scope: scope, Mode: ModeRead, CreatedBy: creator, ExpiresAt: expires}
}

var hexID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestGrantTimesWholeSecondUTC(t *testing.T) {
	db := state(t)
	ist := time.FixedZone("IST", 5*3600+1800)
	now := time.Date(2026, 11, 29, 15, 30, 0, 250_000_000, ist)
	g := insert(t, db, read("alice", "bench:"+benchA, OperatorCreator(0), time.Date(2026, 11, 29, 12, 0, 0, 500_000_000, time.UTC)), now)
	var created, expires string
	if err := db.QueryRow(`SELECT created_at,expires_at FROM remote_grants WHERE id=?`, g.ID).Scan(&created, &expires); err != nil {
		t.Fatal(err)
	}
	if created != "2026-11-29T10:00:00Z" || expires != "2026-11-29T12:00:00Z" {
		t.Fatalf("stored %q %q", created, expires)
	}
	if g.ExpiresAt.Nanosecond() != 0 || g.CreatedAt.Nanosecond() != 0 || g.CreatedAt.Location() != time.UTC {
		t.Fatal("returned grant keeps a fraction or zone", g)
	}
	removed := time.Date(2026, 11, 29, 11, 0, 0, 999_999_999, time.UTC)
	if err := in(db, func(tx *sql.Tx) error { _, err := Remove(tx, g.ID, removed); return err }); err != nil {
		t.Fatal(err)
	}
	rows, err := Recent(db, 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	for _, at := range []time.Time{rows[0].CreatedAt, rows[0].ExpiresAt, rows[0].RemovedAt} {
		if at.IsZero() || at.Nanosecond() != 0 || at.Location() != time.UTC {
			t.Fatal("read back", rows[0])
		}
	}
	var removedAt string
	if err := db.QueryRow(`SELECT removed_at FROM remote_grants WHERE id=?`, g.ID).Scan(&removedAt); err != nil || removedAt != "2026-11-29T11:00:00Z" {
		t.Fatal(removedAt, err)
	}
}

func TestInsertRefusesInvalid(t *testing.T) {
	db := state(t)
	ok := read("alice", "bench:"+benchA, OperatorCreator(0), time.Time{})
	for name, mutate := range map[string]func(*Grant){
		"principal": func(g *Grant) { g.Principal = "a b" },
		"scope":     func(g *Grant) { g.Scope = "label:card=*" },
		"mode":      func(g *Grant) { g.Mode = "admin" },
		"creator":   func(g *Grant) { g.CreatedBy = "root" },
		"operator":  func(g *Grant) { g.CreatedBy = "operator:x" },
		"coord":     func(g *Grant) { g.CreatedBy = "coordinator:" },
		"expired":   func(g *Grant) { g.ExpiresAt = t0 },
	} {
		g := ok
		mutate(&g)
		if err := in(db, func(tx *sql.Tx) error { _, err := Insert(tx, g, t0); return err }); !errors.Is(err, ErrGrant) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInsertIsIdempotentAndExtends(t *testing.T) {
	db := state(t)
	scope := "bench:" + benchA
	first := insert(t, db, read("alice", scope, CoordinatorCreator("hub"), t0.Add(8*time.Hour)), t0)
	if !hexID.MatchString(first.ID) {
		t.Fatal("id", first.ID)
	}
	again := insert(t, db, read("alice", scope, CoordinatorCreator("hub"), t0.Add(4*time.Hour)), t0.Add(time.Hour))
	if again.ID != first.ID || !again.ExpiresAt.Equal(t0.Add(8*time.Hour)) {
		t.Fatal("shorter re-add changed the grant", again)
	}
	later := insert(t, db, read("alice", scope, CoordinatorCreator("hub"), t0.Add(9*time.Hour)), t0.Add(time.Hour))
	if later.ID != first.ID || !later.ExpiresAt.Equal(t0.Add(9*time.Hour)) || !later.CreatedAt.Equal(t0) {
		t.Fatal("re-add did not extend", later)
	}
	forever := insert(t, db, read("alice", scope, CoordinatorCreator("hub"), time.Time{}), t0.Add(time.Hour))
	if forever.ID != first.ID || !forever.ExpiresAt.IsZero() {
		t.Fatal("zero expiry did not win", forever)
	}
	still := insert(t, db, read("alice", scope, CoordinatorCreator("hub"), t0.Add(10*time.Hour)), t0.Add(time.Hour))
	if !still.ExpiresAt.IsZero() {
		t.Fatal("permanent grant gained an expiry", still)
	}
	other := insert(t, db, read("alice", scope, OperatorCreator(0), time.Time{}), t0)
	if other.ID == first.ID {
		t.Fatal("other creator reused the id")
	}
	active, err := LoadActive(db, t0.Add(time.Hour))
	if err != nil || len(active) != 2 {
		t.Fatal(active, err)
	}
}

func TestInsertAfterExpiryMakesNewID(t *testing.T) {
	db := state(t)
	first := insert(t, db, read("alice", "bench:"+benchA, OperatorCreator(0), t0.Add(time.Hour)), t0)
	next := insert(t, db, read("alice", "bench:"+benchA, OperatorCreator(0), t0.Add(3*time.Hour)), t0.Add(2*time.Hour))
	if next.ID == first.ID {
		t.Fatal("expired grant revived")
	}
}

func TestRemoveThenInsertMakesNewID(t *testing.T) {
	db := state(t)
	g := read("alice", "label:card=c1", OperatorCreator(0), time.Time{})
	first := insert(t, db, g, t0)
	var removed Grant
	if err := in(db, func(tx *sql.Tx) (err error) { removed, err = Remove(tx, first.ID, t0.Add(time.Minute)); return }); err != nil {
		t.Fatal(err)
	}
	if removed.ID != first.ID || !removed.RemovedAt.Equal(t0.Add(time.Minute)) {
		t.Fatal("removed", removed)
	}
	if err := in(db, func(tx *sql.Tx) error { _, err := Remove(tx, first.ID, t0.Add(2*time.Minute)); return err }); !errors.Is(err, ErrNotFound) {
		t.Fatal("second remove", err)
	}
	if err := in(db, func(tx *sql.Tx) error { _, err := Remove(tx, "nope", t0); return err }); !errors.Is(err, ErrNotFound) {
		t.Fatal("unknown remove", err)
	}
	next := insert(t, db, g, t0.Add(3*time.Minute))
	if next.ID == first.ID {
		t.Fatal("removed grant revived")
	}
	recent, err := Recent(db, 10)
	if err != nil || len(recent) != 2 || recent[0].ID != next.ID || recent[1].ID != first.ID {
		t.Fatal("recent", recent, err)
	}
}

func TestLoadActiveSkipsRemovedAndExpired(t *testing.T) {
	db := state(t)
	live := insert(t, db, read("alice", "bench:"+benchA, OperatorCreator(0), time.Time{}), t0)
	insert(t, db, read("bob", "bench:"+benchA, OperatorCreator(0), t0.Add(time.Hour)), t0)
	gone := insert(t, db, read("carol", "bench:"+benchA, OperatorCreator(0), time.Time{}), t0)
	if err := in(db, func(tx *sql.Tx) error { _, err := Remove(tx, gone.ID, t0); return err }); err != nil {
		t.Fatal(err)
	}
	active, err := LoadActive(db, t0.Add(time.Hour))
	if err != nil || len(active) != 1 || active[0] != live {
		t.Fatal(active, err)
	}
	if active, _ := LoadActive(db, t0); len(active) != 2 {
		t.Fatal("before expiry", active)
	}
}

func TestInsertPrunesBeyondMax(t *testing.T) {
	db := state(t)
	keep := insert(t, db, read("keeper", "bench:"+benchA, OperatorCreator(0), time.Time{}), t0)
	expired := insert(t, db, read("old", "bench:"+benchA, OperatorCreator(0), t0.Add(time.Second)), t0)
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO remote_grants(id,principal,scope,mode,created_by,created_at,removed_at) SELECT printf('%032x',i),'p','bench:'||?,'read','operator:0','2026-11-29T10:00:00Z','2026-11-29T10:00:00Z' FROM n`, MaxGrantRows, benchA); err != nil {
		t.Fatal(err)
	}
	insert(t, db, read("new", "bench:"+benchA, OperatorCreator(0), time.Time{}), t0.Add(time.Hour))
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM remote_grants`).Scan(&n); err != nil || n != MaxGrantRows {
		t.Fatal("rows", n, err)
	}
	var left int
	db.QueryRow(`SELECT count(*) FROM remote_grants WHERE id=?`, expired.ID).Scan(&left)
	if left != 0 {
		t.Fatal("oldest expired row kept")
	}
	active, err := LoadActive(db, t0.Add(time.Hour))
	if err != nil || len(active) != 2 || active[0].ID != keep.ID {
		t.Fatal("active rows pruned", active, err)
	}
}
