package remoteschema

import (
	"database/sql"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func audited(t *testing.T) *sql.DB {
	t.Helper()
	db := database(t, nil)
	upgrade(t, db)
	return db
}

func within(t *testing.T, db *sql.DB, fn func(*sql.Tx) error) error {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func session(serial uint64) SessionRecord {
	return SessionRecord{Serial: serial, Key: "card", BenchID: strings.Repeat("c", 32), Fingerprint: "SHA256:client", Source: "100.64.0.9:50000", Kind: "exec", CommandName: "git", StartedAt: time.Unix(1000+int64(serial), 0)}
}

func TestAuditRoundTripAndEnds(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 11, 24, 10, 0, 0, 123, time.UTC)
	c := CertificateRecord{Serial: 7, Key: "card", BenchID: strings.Repeat("c", 32), LeaseID: strings.Repeat("5", 32), Generation: 3, ExecutionID: strings.Repeat("7", 32), Holder: "worker", Fingerprint: "SHA256:client", IssuedAt: at, ValidBefore: at.Add(30 * time.Minute)}
	var open, other int64
	err := within(t, db, func(tx *sql.Tx) error {
		if err := RecordCertificate(tx, c); err != nil {
			return err
		}
		var err error
		if open, err = StartSession(tx, session(7)); err != nil {
			return err
		}
		elsewhere := session(8)
		elsewhere.BenchID = strings.Repeat("d", 32)
		other, err = StartSession(tx, elsewhere)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = within(t, db, func(tx *sql.Tx) error { return EndOpenSessions(tx, strings.Repeat("c", 32), at, "fenced") }); err != nil {
		t.Fatal(err)
	}
	certs, sessions, err := Recent(db, "card", 10)
	if err != nil || len(certs) != 1 || len(sessions) != 2 {
		t.Fatal("recent rows", certs, sessions, err)
	}
	if !certs[0].IssuedAt.Equal(at) || certs[0].Generation != 3 || certs[0].Holder != "worker" || certs[0].ExecutionID != c.ExecutionID {
		t.Fatal("certificate did not round-trip", certs[0])
	}
	for _, s := range sessions {
		switch s.ID {
		case open:
			if s.EndReason != "fenced" || !s.EndedAt.Equal(at) {
				t.Fatal("open session on the fenced bench not ended", s)
			}
		case other:
			if s.EndReason != "" || !s.EndedAt.IsZero() {
				t.Fatal("fence ended another bench's session", s)
			}
		}
	}
	if err = within(t, db, func(tx *sql.Tx) error { return EndSession(tx, other, at, math.MaxUint64, 5, "exit") }); err != nil {
		t.Fatal("ending with a huge byte count failed", err)
	}
	if err = within(t, db, func(tx *sql.Tx) error { return EndSession(tx, other, at.Add(time.Hour), 1, 9, "closed") }); err != nil {
		t.Fatal("second end failed", err)
	}
	if err = within(t, db, func(tx *sql.Tx) error { return EndSession(tx, other+100, at, 1, 1, "closed") }); err == nil {
		t.Fatal("unknown session ended")
	}
	_, sessions, _ = Recent(db, "card", 10)
	for _, s := range sessions {
		if s.ID == other && (s.EndReason != "exit" || !s.EndedAt.Equal(at) || s.BytesIn != math.MaxInt64 || s.BytesOut != 9) {
			t.Fatal("second end rewrote the first", s)
		}
	}
	for _, reason := range []string{"", "killed"} {
		if err = within(t, db, func(tx *sql.Tx) error { return EndOpenSessions(tx, "x", at, reason) }); err == nil {
			t.Fatalf("end reason %q accepted", reason)
		}
	}
}

func TestAuditRefusesValuesSQLiteCannotHold(t *testing.T) {
	db := audited(t)
	big := uint64(math.MaxInt64) + 1
	for name, fn := range map[string]func(*sql.Tx) error{
		"serial": func(tx *sql.Tx) error { return RecordCertificate(tx, CertificateRecord{Serial: big, Key: "card"}) },
		"generation": func(tx *sql.Tx) error {
			return RecordCertificate(tx, CertificateRecord{Serial: 1, Generation: big, Key: "card"})
		},
		"session-serial": func(tx *sql.Tx) error { _, err := StartSession(tx, session(big)); return err },
		"session-kind": func(tx *sql.Tx) error {
			s := session(1)
			s.Kind = "x11"
			_, err := StartSession(tx, s)
			return err
		},
	} {
		if err := within(t, db, fn); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestAuditPrunesOldestEnded(t *testing.T) {
	db := audited(t)
	var first, open int64
	err := within(t, db, func(tx *sql.Tx) error {
		var err error
		if open, err = StartSession(tx, session(1)); err != nil {
			return err
		}
		for i := uint64(2); i < MaxAuditRows+7; i++ {
			id, err := StartSession(tx, session(i))
			if err != nil {
				return err
			}
			if i == 2 {
				first = id
			}
			if err = EndSession(tx, id, time.Unix(5000, 0), 1, 1, "exit"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var total, kept, oldest int
	if err = db.QueryRow("SELECT count(*), sum(id=?), sum(id=?) FROM remote_sessions", open, first).Scan(&total, &kept, &oldest); err != nil {
		t.Fatal(err)
	}
	if total != MaxAuditRows || kept != 1 || oldest != 0 {
		t.Fatal("pruning kept", total, "rows; open kept", kept, "oldest ended kept", oldest)
	}
	err = within(t, db, func(tx *sql.Tx) error {
		for i := uint64(1); i <= MaxAuditRows+5; i++ {
			if err := RecordCertificate(tx, CertificateRecord{Serial: i, Key: "card", IssuedAt: time.Unix(int64(i), 0), ValidBefore: time.Unix(int64(i), 0)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var lowest int
	if err = db.QueryRow("SELECT count(*), min(serial) FROM remote_certificates").Scan(&total, &lowest); err != nil {
		t.Fatal(err)
	}
	if total != MaxAuditRows || lowest != 6 {
		t.Fatal("certificate pruning kept", total, "lowest serial", lowest)
	}
}

func TestCommandName(t *testing.T) {
	for in, want := range map[string]string{
		"git status --short":      "git",
		"/usr/bin/env FOO=1 make": "env",
		"\x01x":                   "?",
		"ls\x7f -l":               "?",
		"caf\xe9":                 "?",
		"":                        "",
		"   ":                     "",
		strings.Repeat("n", 200):  strings.Repeat("n", 64),
		"/bin/" + strings.Repeat("é", 40) + " arg": strings.Repeat("é", 32),
	} {
		if got := CommandName(in); got != want {
			t.Errorf("CommandName(%q) = %q, want %q", in, got, want)
		}
	}
}

// FenceSessions relabels a session that ended after OpenSessions listed it,
// keeps its end time and counts, ends the still-open one, and leaves a
// session that ended before the listing and another bench's session alone.
func TestFenceSessionsWinsOverARacingEnd(t *testing.T) {
	db := audited(t)
	bench := strings.Repeat("c", 32)
	exited, at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC), time.Date(2026, 11, 24, 10, 0, 1, 0, time.UTC)
	ids := make([]int64, 4)
	if err := within(t, db, func(tx *sql.Tx) error {
		for i := range ids {
			s := session(uint64(10 + i))
			if i == 3 {
				s.BenchID = strings.Repeat("d", 32)
			}
			var err error
			if ids[i], err = StartSession(tx, s); err != nil {
				return err
			}
		}
		return EndSession(tx, ids[0], exited, 1, 2, "closed") // before the listing
	}); err != nil {
		t.Fatal(err)
	}
	var open []int64
	if err := within(t, db, func(tx *sql.Tx) (err error) { open, err = OpenSessions(tx, bench); return }); err != nil || len(open) != 2 || open[0] != ids[1] || open[1] != ids[2] {
		t.Fatal("open sessions", open, err)
	}
	if err := within(t, db, func(tx *sql.Tx) error {
		if err := EndSession(tx, ids[1], exited, 10, 20, "exit"); err != nil { // the kill's own end
			return err
		}
		return FenceSessions(tx, bench, open, at)
	}); err != nil {
		t.Fatal(err)
	}
	_, sessions, err := Recent(db, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]SessionRecord{
		ids[0]: {EndReason: "closed", EndedAt: exited, BytesIn: 1, BytesOut: 2},
		ids[1]: {EndReason: "fenced", EndedAt: exited, BytesIn: 10, BytesOut: 20},
		ids[2]: {EndReason: "fenced", EndedAt: at},
		ids[3]: {},
	}
	for _, s := range sessions {
		w := want[s.ID]
		if s.EndReason != w.EndReason || !s.EndedAt.Equal(w.EndedAt) || s.BytesIn != w.BytesIn || s.BytesOut != w.BytesOut {
			t.Fatalf("session %d: %+v, want %+v", s.ID, s, w)
		}
	}
}

func TestAuditRecordsCarryMode(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := CertificateRecord{Serial: 9, Key: "card", BenchID: strings.Repeat("c", 32), LeaseID: strings.Repeat("5", 32), Generation: 1, ExecutionID: strings.Repeat("7", 32), Holder: "w", Fingerprint: "SHA256:x", IssuedAt: at, ValidBefore: at.Add(time.Minute), Mode: "read", GrantID: "grt_1", Principal: "alice"}
	w := c
	w.Serial, w.Mode, w.GrantID, w.Principal = 10, "", "", ""
	bad := c
	bad.Serial, bad.Mode = 11, "admin"
	if err := within(t, db, func(tx *sql.Tx) error { return errors.Join(RecordCertificate(tx, c), RecordCertificate(tx, w)) }); err != nil {
		t.Fatal(err)
	}
	if err := within(t, db, func(tx *sql.Tx) error { return RecordCertificate(tx, bad) }); err == nil {
		t.Fatal("bad mode accepted")
	}
	certs, _, err := Recent(db, "card", 10)
	if err != nil || len(certs) != 2 {
		t.Fatal(certs, err)
	}
	if got := certs[1]; got.Mode != "read" || got.GrantID != "grt_1" || got.Principal != "alice" {
		t.Fatal("watch certificate", got)
	}
	if got := certs[0]; got.Mode != "write" || got.GrantID != "" || got.Principal != "" {
		t.Fatal("writer certificate", got)
	}
}

// F27: a watcher's session row names who watched and under which grant.
func TestWatcherSessionRowsNameWho(t *testing.T) {
	db := audited(t)
	watcher, writer, bad := session(1), session(2), session(3)
	watcher.Access, watcher.GrantID, watcher.Principal = "read", "grt_1", "alice"
	bad.Access = "root"
	if err := within(t, db, func(tx *sql.Tx) error {
		_, e1 := StartSession(tx, watcher)
		_, e2 := StartSession(tx, writer)
		return errors.Join(e1, e2)
	}); err != nil {
		t.Fatal(err)
	}
	if err := within(t, db, func(tx *sql.Tx) error { _, err := StartSession(tx, bad); return err }); err == nil {
		t.Fatal("bad access accepted")
	}
	_, sessions, err := Recent(db, "card", 10)
	if err != nil || len(sessions) != 2 {
		t.Fatal(sessions, err)
	}
	if s := sessions[1]; s.Access != "read" || s.GrantID != "grt_1" || s.Principal != "alice" {
		t.Fatal("watcher session", s)
	}
	if s := sessions[0]; s.Access != "write" || s.GrantID != "" || s.Principal != "" {
		t.Fatal("writer session", s)
	}
}

// A writer's fence lists and ends writer sessions only: a watcher's open
// session on the same bench is neither listed nor ended (its watch scope
// ends it, with its own reason).
func TestFenceSessionsLeavesWatchers(t *testing.T) {
	db := audited(t)
	bench := strings.Repeat("c", 32)
	at := time.Date(2026, 11, 24, 10, 0, 1, 0, time.UTC)
	var writer, watcher int64
	if err := within(t, db, func(tx *sql.Tx) (err error) {
		if writer, err = StartSession(tx, session(10)); err != nil {
			return err
		}
		read := session(11)
		read.Access, read.GrantID, read.Principal = "read", strings.Repeat("a", 32), "alice"
		watcher, err = StartSession(tx, read)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var open []int64
	if err := within(t, db, func(tx *sql.Tx) (err error) { open, err = OpenSessions(tx, bench); return }); err != nil || len(open) != 1 || open[0] != writer {
		t.Fatal("open writer sessions", open, err)
	}
	if err := within(t, db, func(tx *sql.Tx) error { return FenceSessions(tx, bench, append(open, watcher), at) }); err != nil {
		t.Fatal(err)
	}
	_, sessions, err := Recent(db, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if want := map[int64]string{writer: "fenced", watcher: ""}[s.ID]; s.EndReason != want {
			t.Errorf("session %d (%s) ended %q, want %q", s.ID, s.Access, s.EndReason, want)
		}
	}
}

// N2: at start no watcher session from an earlier process is live (the
// start fence killed every watch scope), so every open read row ends, and
// writer rows are left to the writer's own fence.
func TestEndOpenReadSessions(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 11, 24, 10, 0, 1, 0, time.UTC)
	var writer, watcher, other int64
	if err := within(t, db, func(tx *sql.Tx) (err error) {
		if writer, err = StartSession(tx, session(10)); err != nil {
			return err
		}
		read := session(11)
		read.Access, read.GrantID, read.Principal = "read", strings.Repeat("a", 32), "alice"
		if watcher, err = StartSession(tx, read); err != nil {
			return err
		}
		read.BenchID = strings.Repeat("d", 32)
		other, err = StartSession(tx, read)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := within(t, db, func(tx *sql.Tx) error { return EndOpenReadSessions(tx, at, "closed") }); err != nil {
		t.Fatal(err)
	}
	_, sessions, err := Recent(db, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		want := map[int64]string{writer: "", watcher: "closed", other: "closed"}[s.ID]
		if s.EndReason != want || (want != "") != !s.EndedAt.IsZero() {
			t.Errorf("session %d (%s) ended %q at %v, want %q", s.ID, s.Access, s.EndReason, s.EndedAt, want)
		}
	}
	if err := within(t, db, func(tx *sql.Tx) error { return EndOpenReadSessions(tx, at, "restart") }); err == nil {
		t.Error("an unknown reason was accepted")
	}
}
