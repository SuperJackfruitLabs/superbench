package benchstateit

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchhistory"
	. "forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
)

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
}

func eventKinds(t *testing.T, q querier, key string) []string {
	t.Helper()
	rows, err := q.Query("SELECT kind FROM bench_events WHERE key=? ORDER BY id", key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var kind string
		if err = rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		out = append(out, kind)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func registered(key string) *model.Bench {
	return &model.Bench{RegistrationID: strings.Repeat("e", 32), Key: key, Path: "/fixed/benches/" + key, Mirror: "/fixed/mirrors/repo", Repo: "repo", Branch: "card/" + key}
}

// schema builds a database at version 30 to 34 holding b, stepping up
// through the remote access and event log upgrades as a real installation did.
func schema(t *testing.T, version int, b *model.Bench) *sql.DB {
	t.Helper()
	db, err := statestore.Open(filepath.Join(t.TempDir(), "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// A schema 30 database is the current one without the remote access and
	// event tables.
	if err = migrateForTest(db, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE IF EXISTS bench_events; DROP TABLE IF EXISTS bench_event_trims; DROP TABLE remote_certificates; DROP TABLE remote_sessions; DROP TABLE remote_grants; DROP TABLE remote_watch_scopes; DROP TABLE remote_relay_connections; DROP TABLE remote_web_sessions; INSERT INTO benches VALUES (?,?); PRAGMA user_version=30", b.Key, string(raw)); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	switch version {
	case 31:
		err = remoteschema.Upgrade31(tx)
	case 32:
		err = remoteschema.Upgrade(tx, 30)
	case 33, 34:
		if err = remoteschema.Upgrade(tx, 30); err == nil {
			err = benchhistory.Upgrade33(tx, "2026-12-03T00:00:00Z")
		}
		if err == nil && version == 34 {
			err = remoteschema.Upgrade34(tx)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertVersion(t, db, version)
	return db
}

func update(db *sql.DB, fn func(Database, *sql.Tx) error) (*sql.Tx, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	if err = Update(tx, fn); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func TestUpdateRecordsInSameTransaction(t *testing.T) {
	db := schema(t, 32, registered("card"))
	if err := migrateForTest(db, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	take := func(rows Database, _ *sql.Tx) error {
		rows["card"].Lease = &model.Lease{ID: strings.Repeat("1", 32), Generation: 1, Token: strings.Repeat("a", 32), Holder: "worker"}
		return nil
	}
	tx, err := update(db, take)
	if err != nil {
		t.Fatal(err)
	}
	if got := eventKinds(t, tx, "card"); strings.Join(got, ",") != "history_started,leased" {
		t.Fatal("inside the transaction", got)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := eventKinds(t, db, "card"); strings.Join(got, ",") != "history_started" {
		t.Fatal("rolled back change left events", got)
	}
	if tx, err = update(db, take); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := eventKinds(t, db, "card"); strings.Join(got, ",") != "history_started,leased" {
		t.Fatal("committed lease", got)
	}
	refused := errors.New("refused")
	if _, err = update(db, func(rows Database, _ *sql.Tx) error {
		rows["card"].Lease.Holder = "thief"
		rows["card"].Lease.Generation = 2
		return refused
	}); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if got := eventKinds(t, db, "card"); strings.Join(got, ",") != "history_started,leased" {
		t.Fatal("failed callback recorded", got)
	}
	rows, err := Load(db)
	if err != nil || rows["card"].Lease == nil || rows["card"].Lease.Holder != "worker" || rows["card"].Lease.Generation != 1 {
		t.Fatal("lease changed by a failed callback", rows, err)
	}
}

func TestUnchangedUpdateRecordsNothing(t *testing.T) {
	db := oldDatabase(t, 29, aggregate())
	if err := migrateForTest(db, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	var before, after int
	if err := db.QueryRow("SELECT count(*) FROM bench_events").Scan(&before); err != nil || before != 1 {
		t.Fatal(before, err)
	}
	for i := 0; i < 50; i++ {
		tx, err := update(db, func(Database, *sql.Tx) error { return nil })
		if err != nil {
			t.Fatal(i, err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.QueryRow("SELECT count(*) FROM bench_events").Scan(&after); err != nil || after != before {
		t.Fatal("no-op updates recorded events", before, after, err)
	}
}

func TestMigrateFrom30_31_32ReachesHistory(t *testing.T) {
	for _, version := range []int{30, 31, 32} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			db := schema(t, version, registered("card"))
			if err := migrateForTest(db, t.TempDir(), nil); err != nil {
				t.Fatal(err)
			}
			assertVersion(t, db, 35)
			if err := CheckVersion(db); err != nil {
				t.Fatal(err)
			}
			if got := eventKinds(t, db, "card"); strings.Join(got, ",") != "history_started" {
				t.Fatal(got)
			}
			var tables int
			if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('remote_grants','remote_watch_scopes','bench_event_trims')").Scan(&tables); err != nil || tables != 3 {
				t.Fatal("tables", tables, err)
			}
			if err := migrateForTest(db, t.TempDir(), nil); err != nil {
				t.Fatal("current state migrated again", err)
			}
			if got := eventKinds(t, db, "card"); len(got) != 1 {
				t.Fatal("second migration added events", got)
			}
		})
	}
}

func TestFreshStateReachesCurrent(t *testing.T) {
	state := t.TempDir()
	raw, err := json.Marshal(Database{"card": {Key: "card", Repo: "/srv/repo", Path: "/srv/card", Mirror: "/srv/mirror"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(state, "benches.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := statestore.Open(filepath.Join(state, "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = migrateForTest(db, state, nil); err != nil {
		t.Fatal(err)
	}
	assertVersion(t, db, 35)
	if SchemaVersion != 35 {
		t.Fatal(SchemaVersion)
	}
	if got := eventKinds(t, db, "card"); strings.Join(got, ",") != "history_started" {
		t.Fatal(got)
	}
}

// Review focus: a schema 32 database read before its migration, as the
// compatibility preflight does, returns the same records with no error.
func TestSchema32ReadsBeforeMigration(t *testing.T) {
	b := registered("card")
	b.Lease = &model.Lease{ID: strings.Repeat("1", 32), Generation: 3, Token: strings.Repeat("a", 32), Holder: "worker"}
	db := schema(t, 32, b)
	want, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func() (Database, error){
		"kinds": func() (Database, error) { return LoadKinds(db, t.TempDir()) },
		"load":  func() (Database, error) { return Load(db) },
	} {
		rows, err := read()
		if err != nil {
			t.Fatal(name, err)
		}
		got, err := json.Marshal(rows["card"])
		if err != nil || len(rows) != 1 || string(got) != string(want) {
			t.Fatal(name, string(got), err)
		}
	}
	if err = CheckVersion(db); err == nil {
		t.Fatal("ordinary projection accepted schema 32")
	}
	assertVersion(t, db, 32)
	var tables int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('bench_events','bench_event_trims')").Scan(&tables); err != nil || tables != 0 {
		t.Fatal("read created event tables", tables, err)
	}
}

// The documented downgrade (docs/pilot-installation.md, Rollback across
// schema 33) keeps every bench change and loses only the history.
func TestDowngradeFrom33KeepsBenchChanges(t *testing.T) {
	db := schema(t, 32, registered("card"))
	if err := migrateForTest(db, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	tx, err := update(db, func(rows Database, _ *sql.Tx) error {
		rows["card"].Lease = &model.Lease{ID: strings.Repeat("1", 32), Generation: 1, Token: strings.Repeat("a", 32), Holder: "worker"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Schema 34's objects go first, then schema 33's.
	if _, err = db.Exec("DROP TABLE remote_relay_connections; DROP TABLE remote_web_sessions; ALTER TABLE remote_watch_scopes DROP COLUMN web_session; DROP TABLE bench_events; DROP TABLE bench_event_trims; PRAGMA user_version=32;"); err != nil {
		t.Fatal(err)
	}
	assertVersion(t, db, 32)
	state := t.TempDir()
	rows, err := LoadKinds(db, state)
	if err != nil || rows["card"] == nil || rows["card"].Lease == nil || rows["card"].Lease.Holder != "worker" {
		t.Fatal("change lost by the downgrade", rows, err)
	}
	if rows, err = Load(db); err != nil || rows["card"].Lease == nil || rows["card"].Lease.Holder != "worker" {
		t.Fatal("Load lost the change", rows, err)
	}
	if err = migrateForTest(db, state, nil); err != nil {
		t.Fatal("migrating again", err)
	}
	assertVersion(t, db, 35)
	if got := eventKinds(t, db, "card"); strings.Join(got, ",") != "history_started" {
		t.Fatal(got)
	}
	if rows, err = Load(db); err != nil || rows["card"].Lease == nil || rows["card"].Lease.Holder != "worker" {
		t.Fatal("change lost by the re-migration", rows, err)
	}
}

// The documented downgrade (docs/pilot-installation.md, Rollback across
// schemas 35 and 34) is exactly the SQL below, after the schema 35 step: the
// state then reads at schema 33 with
// every bench change, and migrating again brings it back to 34.
func TestDowngradeFrom34KeepsBenchChanges(t *testing.T) {
	db := schema(t, 33, registered("card"))
	if err := migrateForTest(db, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	assertVersion(t, db, 35)
	tx, err := update(db, func(rows Database, _ *sql.Tx) error {
		rows["card"].Lease = &model.Lease{ID: strings.Repeat("1", 32), Generation: 1, Token: strings.Repeat("a", 32), Holder: "worker"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO remote_web_sessions(id,principal,method,source,started_at) VALUES ('web1','alice','key','127.0.0.1','2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE remote_relay_connections; PRAGMA user_version=34;"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE remote_web_sessions; ALTER TABLE remote_watch_scopes DROP COLUMN web_session; PRAGMA user_version=33;"); err != nil {
		t.Fatal(err)
	}
	assertVersion(t, db, 33)
	state := t.TempDir()
	rows, err := LoadKinds(db, state)
	if err != nil || rows["card"] == nil || rows["card"].Lease == nil || rows["card"].Lease.Holder != "worker" {
		t.Fatal("change lost by the downgrade", rows, err)
	}
	if rows, err = Load(db); err != nil || rows["card"].Lease == nil || rows["card"].Lease.Holder != "worker" {
		t.Fatal("Load lost the change", rows, err)
	}
	if err = migrateForTest(db, state, nil); err != nil {
		t.Fatal("migrating again", err)
	}
	assertVersion(t, db, 35)
	if rows, err = Load(db); err != nil || rows["card"].Lease == nil || rows["card"].Lease.Holder != "worker" {
		t.Fatal("change lost by the re-migration", rows, err)
	}
}
