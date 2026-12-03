// Package benchhistory owns the bench event log: one row per lifecycle change
// of a bench (created, phases, leases, checkpoints, archive refusals), written in
// the transaction of the change itself. No column ever holds a lease token.
package benchhistory

import (
	"database/sql"
	"errors"
)

const (
	SchemaVersion     = 33
	MaxEventsPerBench = 10000
	MaxReasonBytes    = 512
)

// ErrExists refuses state that already holds the event tables before schema
// 33 created them: an upgrade never adopts rows it did not write.
var ErrExists = errors.New("bench event tables already exist before their state schema")

const tables = `CREATE TABLE bench_events(id INTEGER PRIMARY KEY AUTOINCREMENT,key TEXT NOT NULL,generation INTEGER NOT NULL,at TEXT NOT NULL,kind TEXT NOT NULL CHECK(kind IN ('history_started','created','recovered','setup_completed','ready','archived','reclaimed','reaped','phase_changed','leased','lease_renewed','stop_requested','released','checkpoint_recorded','checkpoint_confirmed','archive_refused')),lease_id TEXT NOT NULL DEFAULT '',lease_generation INTEGER NOT NULL DEFAULT 0,holder TEXT NOT NULL DEFAULT '',detail TEXT NOT NULL DEFAULT '{}',count INTEGER NOT NULL DEFAULT 1,last_at TEXT NOT NULL DEFAULT '');
CREATE INDEX bench_events_key ON bench_events(key,id);
CREATE TABLE bench_event_trims(key TEXT PRIMARY KEY,dropped INTEGER NOT NULL);`

// Upgrade33 moves schema 32 state to 33 inside the caller's transaction: it
// creates the event tables and marks every existing bench with one
// history_started event at now, since its earlier life was never recorded.
func Upgrade33(tx *sql.Tx, now string) error {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('bench_events','bench_event_trims')`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return ErrExists
	}
	if _, err := tx.Exec(tables); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO bench_events(key,generation,at,kind) SELECT key,coalesce(json_extract(record,'$.Workspace.Generation'),0),?,'history_started' FROM benches ORDER BY key`, now); err != nil {
		return err
	}
	_, err := tx.Exec(`PRAGMA user_version=33`)
	return err
}
