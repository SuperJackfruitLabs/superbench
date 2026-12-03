package remoteschema

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func webSession(id string) WebSession {
	return WebSession{ID: id, Principal: "alice", Method: "oidc", Source: "100.64.0.9:50000", StartedAt: time.Date(2026, 12, 3, 10, 0, 0, 7, time.UTC)}
}

func webRow(t *testing.T, db *sql.DB, id string) (s WebSession) {
	t.Helper()
	var started, ended string
	if err := db.QueryRow(`SELECT id,principal,method,source,started_at,ended_at,end_reason,bytes_out FROM remote_web_sessions WHERE id=?`, id).Scan(&s.ID, &s.Principal, &s.Method, &s.Source, &started, &ended, &s.EndReason, &s.BytesOut); err != nil {
		t.Fatal(id, err)
	}
	var e1, e2 error
	s.StartedAt, e1 = parse(started)
	s.EndedAt, e2 = parse(ended)
	if err := errors.Join(e1, e2); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestUpgrade34KeepsSessionsAndAllowsAttach(t *testing.T) {
	db := database(t, nil)
	upgradeTo(t, db, 32)
	var old int64
	if err := within(t, db, func(tx *sql.Tx) (err error) {
		old, err = StartSession(tx, session(7))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO remote_watch_scopes(id,key,bench_id,grant_id,principal,serial,root,boot_id,host_id,created_at) VALUES ('w0','card','b1','','',1,'','','','')`); err != nil {
		t.Fatal(err)
	}
	if err := within(t, db, Upgrade34); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 34 || SchemaVersion != 35 {
		t.Fatal(version, SchemaVersion, err)
	}
	_, sessions, err := Recent(db, "", 10)
	want := session(7)
	want.ID, want.Access, want.StartedAt = old, "write", want.StartedAt.UTC()
	if err != nil || len(sessions) != 1 || sessions[0] != want {
		t.Fatal("old session after 34", sessions, err)
	}
	var indexes int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND tbl_name='remote_sessions' AND name IN ('remote_sessions_key','remote_sessions_open')`).Scan(&indexes); err != nil || indexes != 2 {
		t.Fatal("indexes", indexes, err)
	}
	scopes, err := WatchScopes(db, "")
	if err != nil || len(scopes) != 1 || scopes[0].WebSession != "" {
		t.Fatal("old watch scope", scopes, err)
	}
	attach := session(8)
	attach.Kind, attach.CommandName = "attach", ""
	if err = within(t, db, func(tx *sql.Tx) error { _, err := StartSession(tx, attach); return err }); err != nil {
		t.Fatal("attach refused", err)
	}
	if _, err = db.Exec(`INSERT INTO remote_sessions(serial,key,bench_id,fingerprint,source,kind,command_name,started_at) VALUES (1,'k','b','f','s','bogus','','')`); err == nil {
		t.Fatal("bogus kind accepted")
	}
	bogus := session(9)
	bogus.Kind = "bogus"
	if err = within(t, db, func(tx *sql.Tx) error { _, err := StartSession(tx, bogus); return err }); !errors.Is(err, errAudit) {
		t.Fatal("bogus kind", err)
	}
	if err = within(t, db, func(tx *sql.Tx) error {
		return InsertWatchScope(tx, WatchScope{ID: "w1", Key: "card", BenchID: "b1", WebSession: "web_1"})
	}); err != nil {
		t.Fatal(err)
	}
	if scopes, err = WatchScopes(db, "b1"); err != nil || len(scopes) != 2 || scopes[1].WebSession != "web_1" {
		t.Fatal("web watch scope", scopes, err)
	}
	if err = within(t, db, Upgrade34); !errors.Is(err, ErrAuthority) {
		t.Fatal("existing web session table adopted", err)
	}
}

func TestWebSessionRows(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 12, 3, 11, 0, 0, 9, time.UTC)
	key := webSession("web_2")
	key.Method, key.Principal = "key", "bob"
	if err := within(t, db, func(tx *sql.Tx) error {
		if err := InsertWebSession(tx, webSession("web_1")); err != nil {
			return err
		}
		return InsertWebSession(tx, key)
	}); err != nil {
		t.Fatal(err)
	}
	if got := webRow(t, db, "web_1"); got != webSession("web_1") {
		t.Fatal("open row", got)
	}
	for name, bad := range map[string]WebSession{
		"no id":     {Principal: "a", Method: "oidc"},
		"no method": {ID: "x", Principal: "a"},
		"method":    {ID: "x", Principal: "a", Method: "password"},
		"ended":     {ID: "x", Principal: "a", Method: "oidc", EndReason: "idle"},
		"bytes":     {ID: "x", Principal: "a", Method: "oidc", BytesOut: -1},
	} {
		if err := within(t, db, func(tx *sql.Tx) error { return InsertWebSession(tx, bad) }); !errors.Is(err, errAudit) {
			t.Fatal(name, err)
		}
	}
	if err := within(t, db, func(tx *sql.Tx) error { return InsertWebSession(tx, webSession("web_1")) }); err == nil {
		t.Fatal("duplicate id accepted")
	}
	if err := within(t, db, func(tx *sql.Tx) error { return EndWebSession(tx, "web_1", "signed_out", at, 4096) }); err != nil {
		t.Fatal(err)
	}
	want := webSession("web_1")
	want.EndedAt, want.EndReason, want.BytesOut = at, "signed_out", 4096
	if got := webRow(t, db, "web_1"); got != want {
		t.Fatal("ended row", got)
	}
	// A second end keeps the first reason and time; bytes never go down.
	if err := within(t, db, func(tx *sql.Tx) error { return EndWebSession(tx, "web_1", "revoked", at.Add(time.Hour), 10) }); err != nil {
		t.Fatal(err)
	}
	if got := webRow(t, db, "web_1"); got != want {
		t.Fatal("ended twice", got)
	}
	for _, reason := range []string{"", "exit", "fenced", "restarted"} {
		if err := within(t, db, func(tx *sql.Tx) error { return EndWebSession(tx, "web_2", reason, at, 0) }); !errors.Is(err, errAudit) {
			t.Fatal(reason, err)
		}
	}
	if err := within(t, db, func(tx *sql.Tx) error { return EndWebSession(tx, "web_2", "idle", at, -1) }); !errors.Is(err, errAudit) {
		t.Fatal("negative bytes", err)
	}
	if err := within(t, db, func(tx *sql.Tx) error { return EndWebSession(tx, "missing", "idle", at, 0) }); err == nil {
		t.Fatal("unknown session ended")
	}
	for _, sql := range []string{
		`UPDATE remote_web_sessions SET end_reason='exit' WHERE id='web_2'`,
		`INSERT INTO remote_web_sessions(id,principal,method,source,started_at) VALUES ('web_3','a','password','','')`,
	} {
		if _, err := db.Exec(sql); err == nil || !strings.Contains(err.Error(), "CHECK") {
			t.Fatal("CHECK let through", sql, err)
		}
	}
	for _, reason := range []string{"idle", "expired", "revoked", "restart"} {
		if err := within(t, db, func(tx *sql.Tx) error {
			s := webSession("web_" + reason)
			if err := InsertWebSession(tx, s); err != nil {
				return err
			}
			return EndWebSession(tx, s.ID, reason, at, 1)
		}); err != nil {
			t.Fatal(reason, err)
		}
	}
}

func TestLeftoverWebSessionsEndAsRestart(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	earlier := at.Add(-time.Hour)
	if err := within(t, db, func(tx *sql.Tx) error {
		for _, id := range []string{"open_1", "open_2", "done"} {
			if err := InsertWebSession(tx, webSession(id)); err != nil {
				return err
			}
		}
		return EndWebSession(tx, "done", "idle", earlier, 3)
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := within(t, db, func(tx *sql.Tx) (err error) {
		n, err = EndLeftoverWebSessions(tx, at)
		return err
	}); err != nil || n != 2 {
		t.Fatal("ended", n, err)
	}
	for _, id := range []string{"open_1", "open_2"} {
		if got := webRow(t, db, id); got.EndReason != "restart" || !got.EndedAt.Equal(at) {
			t.Fatal(id, got)
		}
	}
	if got := webRow(t, db, "done"); got.EndReason != "idle" || !got.EndedAt.Equal(earlier) || got.BytesOut != 3 {
		t.Fatal("ended row changed", got)
	}
	if err := within(t, db, func(tx *sql.Tx) (err error) {
		n, err = EndLeftoverWebSessions(tx, at)
		return err
	}); err != nil || n != 0 {
		t.Fatal("second sweep", n, err)
	}
}

func TestWebSessionsArePruned(t *testing.T) {
	db := audited(t)
	if err := within(t, db, func(tx *sql.Tx) error {
		if err := InsertWebSession(tx, webSession("kept_open")); err != nil {
			return err
		}
		for i := 0; i < MaxAuditRows+5; i++ {
			s := webSession("w" + strconv.Itoa(i))
			if err := InsertWebSession(tx, s); err != nil {
				return err
			}
			if err := EndWebSession(tx, s.ID, "idle", s.StartedAt, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var rows, open int
	if err := db.QueryRow(`SELECT count(*),sum(end_reason='') FROM remote_web_sessions`).Scan(&rows, &open); err != nil || rows > MaxAuditRows+1 || open != 1 {
		t.Fatal("pruned", rows, open, err)
	}
}

// Schema 35: a web session row records the path that opened it.
func TestWebSessionRecordsVia(t *testing.T) {
	db := database(t, nil)
	upgrade(t, db)
	s := webSession("web_via")
	s.Via = "relay:front"
	if err := within(t, db, func(tx *sql.Tx) error { return InsertWebSession(tx, s) }); err != nil {
		t.Fatal(err)
	}
	var via string
	if err := db.QueryRow(`SELECT via FROM remote_web_sessions WHERE id='web_via'`).Scan(&via); err != nil || via != "relay:front" {
		t.Fatal(via, err)
	}
}
