package benchhistory

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
)

// database opens a fresh state file holding the given bench records.
func database(t *testing.T, records map[string]string) *sql.DB {
	t.Helper()
	db, err := statestore.Open(filepath.Join(t.TempDir(), "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec("CREATE TABLE benches (key TEXT PRIMARY KEY, record TEXT NOT NULL CHECK(json_valid(record)))"); err != nil {
		t.Fatal(err)
	}
	for k, v := range records {
		if _, err = db.Exec("INSERT INTO benches VALUES (?,?)", k, v); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// inTx runs fn in one committed transaction.
func inTx(t *testing.T, db *sql.DB, fn func(*sql.Tx) error) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// upgraded is a state at schema 33 with no benches.
func upgraded(t *testing.T) *sql.DB {
	t.Helper()
	db := database(t, nil)
	inTx(t, db, func(tx *sql.Tx) error { return Upgrade33(tx, "2026-12-03T00:00:00Z") })
	return db
}

func TestUpgrade33MarksExistingBenches(t *testing.T) {
	db := database(t, map[string]string{
		"legacy": `{"Key":"legacy","Repo":"r"}`,
		"ws":     `{"Key":"ws","Workspace":{"ID":"w1","Phase":"ready","Generation":3}}`,
	})
	inTx(t, db, func(tx *sql.Tx) error { return Upgrade33(tx, "2026-12-03T01:02:03.000000004Z") })
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != SchemaVersion || SchemaVersion != 33 {
		t.Fatalf("version %d, %v", version, err)
	}
	rows, err := db.Query("SELECT key,generation,at,kind,count FROM bench_events ORDER BY key")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		key, at, kind string
		gen, count    int64
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.key, &r.gen, &r.at, &r.kind, &r.count); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := []row{
		{"legacy", "2026-12-03T01:02:03.000000004Z", "history_started", 0, 1},
		{"ws", "2026-12-03T01:02:03.000000004Z", "history_started", 3, 1},
	}
	if len(got) != len(want) {
		t.Fatalf("rows %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d: %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestUpgrade33RefusesExistingTable(t *testing.T) {
	for _, table := range []string{"bench_events", "bench_event_trims"} {
		t.Run(table, func(t *testing.T) {
			db := database(t, map[string]string{"a": `{"Key":"a"}`})
			if _, err := db.Exec("CREATE TABLE " + table + "(id INTEGER PRIMARY KEY)"); err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err = Upgrade33(tx, "2026-12-03T00:00:00Z"); !errors.Is(err, ErrExists) {
				t.Fatalf("upgrade over an existing %s: %v", table, err)
			}
		})
	}
}
