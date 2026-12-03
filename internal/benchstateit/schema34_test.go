package benchstateit

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	. "forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

// sessionColumns are the remote_sessions columns from schema 31 on.
const sessionColumns = "id,serial,key,bench_id,fingerprint,source,kind,command_name,started_at,ended_at,bytes_in,bytes_out,end_reason"

func sessionRow(t *testing.T, db *sql.DB, columns string) string {
	t.Helper()
	var row string
	if err := db.QueryRow("SELECT json_array(" + columns + ") FROM remote_sessions").Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

// Every state from 30 to 33 reaches 34 and on to 35: old session rows keep every column,
// the kind check gains attach and refuses anything else, watch scopes gain the
// web session column, and the web session table is new and empty.
func TestUpgrade34FromEachVersion(t *testing.T) {
	for _, version := range []int{30, 31, 32, 33} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			db := schema(t, version, registered("card"))
			columns, before := sessionColumns, ""
			if version >= 31 {
				if _, err := db.Exec(`INSERT INTO remote_sessions(serial,key,bench_id,fingerprint,source,kind,command_name,started_at,ended_at,bytes_in,bytes_out,end_reason) VALUES (3,'card','b','SHA256:f','100.64.0.9:1','sftp','','2026-12-01T00:00:00Z','2026-12-01T01:00:00Z',5,6,'exit')`); err != nil {
					t.Fatal(err)
				}
				if version >= 32 {
					columns += ",access,grant_id,principal"
					if _, err := db.Exec(`UPDATE remote_sessions SET access='read',grant_id='grt_1',principal='alice'`); err != nil {
						t.Fatal(err)
					}
				}
				before = sessionRow(t, db, columns)
			}
			if err := migrateForTest(db, t.TempDir(), nil); err != nil {
				t.Fatal(err)
			}
			assertVersion(t, db, 35)
			if err := CheckVersion(db); err != nil {
				t.Fatal(err)
			}
			if before != "" {
				if got := sessionRow(t, db, columns); got != before {
					t.Fatalf("old session row changed:\n%s\n%s", before, got)
				}
				if version == 31 {
					if got := sessionRow(t, db, "access,grant_id,principal"); got != `["write","",""]` {
						t.Fatal("31 session row access", got)
					}
				}
			}
			if _, err := db.Exec(`INSERT INTO remote_sessions(serial,key,bench_id,fingerprint,source,kind,command_name,started_at) VALUES (4,'card','b','f','s','attach','','t')`); err != nil {
				t.Fatal("attach refused", err)
			}
			if _, err := db.Exec(`INSERT INTO remote_sessions(serial,key,bench_id,fingerprint,source,kind,command_name,started_at) VALUES (5,'card','b','f','s','bogus','','t')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
				t.Fatal("bogus kind", err)
			}
			if _, err := db.Exec(`INSERT INTO remote_sessions(serial,key,bench_id,fingerprint,source,kind,command_name,started_at,access) VALUES (5,'card','b','f','s','exec','','t','admin')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
				t.Fatal("access check lost", err)
			}
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name IN ('remote_sessions_key','remote_sessions_open')`).Scan(&n); err != nil || n != 2 {
				t.Fatal("session indexes", n, err)
			}
			var web string
			if _, err := db.Exec(`INSERT INTO remote_watch_scopes(id,key,bench_id,grant_id,principal,serial,root,boot_id,host_id,created_at) VALUES ('w','card','b','','',0,'','','','')`); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT web_session FROM remote_watch_scopes WHERE id='w'`).Scan(&web); err != nil || web != "" {
				t.Fatal("web_session default", web, err)
			}
			if _, err := db.Exec(`UPDATE remote_watch_scopes SET web_session=NULL`); err == nil {
				t.Fatal("web_session allows NULL")
			}
			if err := db.QueryRow(`SELECT count(*) FROM remote_web_sessions`).Scan(&n); err != nil || n != 0 {
				t.Fatal("web session table", n, err)
			}
			if err := migrateForTest(db, t.TempDir(), nil); err != nil {
				t.Fatal("current state migrated again", err)
			}
			if got := eventKinds(t, db, "card"); strings.Join(got, ",") != "history_started" {
				t.Fatal("events", got)
			}
		})
	}
}

// A schema 33 database read before its migration, as the compatibility
// preflight does, returns the same records with no error and no new tables.
func TestSchema33ReadsBeforeMigration(t *testing.T) {
	b := registered("card")
	b.Lease = &model.Lease{ID: strings.Repeat("1", 32), Generation: 3, Token: strings.Repeat("a", 32), Holder: "worker"}
	db := schema(t, 33, b)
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
		t.Fatal("ordinary projection accepted schema 33")
	}
	assertVersion(t, db, 33)
	var tables int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='remote_web_sessions'").Scan(&tables); err != nil || tables != 0 {
		t.Fatal("read created the web session table", tables, err)
	}
}
