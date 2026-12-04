package remoteschema

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func relayConn(relay string) RelayConn {
	return RelayConn{Relay: relay, Fingerprint: "SHA256:abc", Source: "100.64.0.9:50000", StartedAt: time.Date(2026, 12, 3, 10, 0, 0, 7, time.UTC)}
}

type relayRow struct {
	Relay, Fingerprint, Source, Started, Ended, Reason string
	Channels                                           int64
}

func relayRows(t *testing.T, db *sql.DB) map[int64]relayRow {
	t.Helper()
	rows, err := db.Query(`SELECT id,relay,fingerprint,source,started_at,ended_at,end_reason,channels FROM remote_relay_connections`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[int64]relayRow{}
	for rows.Next() {
		var id int64
		var r relayRow
		if err = rows.Scan(&id, &r.Relay, &r.Fingerprint, &r.Source, &r.Started, &r.Ended, &r.Reason, &r.Channels); err != nil {
			t.Fatal(err)
		}
		got[id] = r
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestUpgrade35FromEachVersion(t *testing.T) {
	db := database(t, nil)
	upgradeTo(t, db, 34)
	if err := within(t, db, Upgrade35); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 35 || SchemaVersion != 35 {
		t.Fatal(version, SchemaVersion, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM remote_relay_connections`).Scan(&n); err != nil || n != 0 {
		t.Fatal("relay table", n, err)
	}
	if _, err := db.Exec(`INSERT INTO remote_relay_connections(relay,fingerprint,source,started_at,end_reason) VALUES ('r','f','s','t','bogus')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Fatal("end reason unchecked", err)
	}
	if err := within(t, db, Upgrade35); !errors.Is(err, ErrAuthority) {
		t.Fatal("existing relay table adopted", err)
	}
	// A refused upgrade leaves the version where it was.
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 35 {
		t.Fatal(version, err)
	}
}

func TestRelayRowsAndPrune(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 12, 3, 11, 0, 0, 9, time.UTC)
	var a, b int64
	if err := within(t, db, func(tx *sql.Tx) (err error) {
		if a, err = InsertRelayConn(tx, relayConn("edge")); err != nil {
			return err
		}
		b, err = InsertRelayConn(tx, relayConn("edge"))
		return err
	}); err != nil || a == b {
		t.Fatal(a, b, err)
	}
	if r := relayRows(t, db)[a]; r.Relay != "edge" || r.Fingerprint != "SHA256:abc" || r.Source != "100.64.0.9:50000" || r.Ended != "" || r.Reason != "" || r.Channels != 0 || r.Started != "2026-12-03T10:00:00.000000007Z" {
		t.Fatal("open row", r)
	}
	if err := within(t, db, func(tx *sql.Tx) error { return EndRelayConn(tx, a, "closed", at, 3) }); err != nil {
		t.Fatal(err)
	}
	if r := relayRows(t, db)[a]; r.Reason != "closed" || r.Ended != "2026-12-03T11:00:00.000000009Z" || r.Channels != 3 {
		t.Fatal("ended row", r)
	}
	// An ended row keeps its reason and time and only gains channels.
	if err := within(t, db, func(tx *sql.Tx) error { return EndRelayConn(tx, a, "limit", at.Add(time.Hour), 2) }); err != nil {
		t.Fatal(err)
	}
	if r := relayRows(t, db)[a]; r.Reason != "closed" || r.Ended != "2026-12-03T11:00:00.000000009Z" || r.Channels != 3 {
		t.Fatal("re-ended row", r)
	}
	for _, old := range []string{"expired", "refused"} {
		if err := within(t, db, func(tx *sql.Tx) error { return EndRelayConn(tx, b, old, at, 0) }); err == nil {
			t.Fatal(old, "accepted")
		}
	}
	for _, bad := range []func(*sql.Tx) error{
		func(tx *sql.Tx) error { return EndRelayConn(tx, b, "", at, 0) },
		func(tx *sql.Tx) error { return EndRelayConn(tx, b, "bogus", at, 0) },
		func(tx *sql.Tx) error { return EndRelayConn(tx, b, "closed", at, -1) },
		func(tx *sql.Tx) error { return EndRelayConn(tx, 999, "closed", at, 0) },
	} {
		if err := within(t, db, bad); err == nil {
			t.Fatal("bad end accepted")
		}
	}
	for _, c := range []RelayConn{{Fingerprint: "f", StartedAt: at}, {Relay: "r", StartedAt: at}, {Relay: "r", Fingerprint: "f", StartedAt: at, EndReason: "closed"}, {Relay: "r", Fingerprint: "f", StartedAt: at, Channels: -1}} {
		if err := within(t, db, func(tx *sql.Tx) error { _, err := InsertRelayConn(tx, c); return err }); !errors.Is(err, errAudit) {
			t.Fatal("bad connection accepted", c, err)
		}
	}
	// Pruning drops the oldest ended rows and never an open one.
	if err := within(t, db, func(tx *sql.Tx) error {
		for i := 0; i < MaxAuditRows+5; i++ {
			id, err := InsertRelayConn(tx, relayConn("r"+strconv.Itoa(i)))
			if err != nil {
				return err
			}
			if err = EndRelayConn(tx, id, "closed", at, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var rows, open int
	if err := db.QueryRow(`SELECT count(*),sum(end_reason='') FROM remote_relay_connections`).Scan(&rows, &open); err != nil || rows > MaxAuditRows+1 || open != 1 {
		t.Fatal("pruned", rows, open, err)
	}
	if _, ok := relayRows(t, db)[b]; !ok {
		t.Fatal("open connection pruned")
	}
}

func TestLeftoverRelayConnsEndAsRestart(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var done int64
	if err := within(t, db, func(tx *sql.Tx) (err error) {
		if done, err = InsertRelayConn(tx, relayConn("one")); err != nil {
			return err
		}
		if _, err = InsertRelayConn(tx, relayConn("two")); err != nil {
			return err
		}
		if _, err = InsertRelayConn(tx, relayConn("three")); err != nil {
			return err
		}
		return EndRelayConn(tx, done, "revoked", at, 1)
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := within(t, db, func(tx *sql.Tx) (err error) { n, err = EndLeftoverRelayConns(tx, at.Add(time.Minute)); return }); err != nil || n != 2 {
		t.Fatal("ended", n, err)
	}
	for id, r := range relayRows(t, db) {
		switch {
		case id == done && (r.Reason != "revoked" || r.Ended != "2026-12-03T12:00:00Z"):
			t.Fatal("ended row touched", r)
		case id != done && (r.Reason != "restart" || r.Ended != "2026-12-03T12:01:00Z"):
			t.Fatal("leftover row", r)
		}
	}
	if err := within(t, db, func(tx *sql.Tx) (err error) { n, err = EndLeftoverRelayConns(tx, at); return }); err != nil || n != 0 {
		t.Fatal("second sweep", n, err)
	}
}
