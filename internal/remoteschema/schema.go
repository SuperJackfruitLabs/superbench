// Package remoteschema owns the state schema for remote access: lease identity
// and the certificate and session audit tables. No table stores a lease token.
package remoteschema

import (
	"database/sql"
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

const SchemaVersion = 35

// ErrAuthority refuses state that already holds remote access tables a schema
// has not created (certificates and sessions below 31, grants and watch scopes
// below 32, web sessions below 34, relay connections below 35), and a version this package does not know:
// an old or foreign schema never adopts certificate, session, grant, watch or
// web session authority.
var ErrAuthority = errors.New("remote access tables require their state schema")

// An open session has an empty ended_at and end_reason.
const tables = `CREATE TABLE remote_certificates(serial INTEGER NOT NULL UNIQUE,key TEXT NOT NULL,bench_id TEXT NOT NULL,lease_id TEXT NOT NULL,generation INTEGER NOT NULL,execution_id TEXT NOT NULL,holder TEXT NOT NULL,fingerprint TEXT NOT NULL,issued_at TEXT NOT NULL,valid_before TEXT NOT NULL);
CREATE INDEX remote_certificates_key ON remote_certificates(key);
CREATE TABLE remote_sessions(id INTEGER PRIMARY KEY,serial INTEGER NOT NULL,key TEXT NOT NULL,bench_id TEXT NOT NULL,fingerprint TEXT NOT NULL,source TEXT NOT NULL,kind TEXT NOT NULL CHECK(kind IN ('shell','exec','sftp')),command_name TEXT NOT NULL,started_at TEXT NOT NULL,ended_at TEXT NOT NULL DEFAULT '',bytes_in INTEGER NOT NULL DEFAULT 0,bytes_out INTEGER NOT NULL DEFAULT 0,end_reason TEXT NOT NULL DEFAULT '' CHECK(end_reason IN ('','exit','closed','fenced','expired','revoked','refused')));
CREATE INDEX remote_sessions_key ON remote_sessions(key);
CREATE INDEX remote_sessions_open ON remote_sessions(bench_id,end_reason);`

// Upgrade31 moves schema 30 state to 31 inside the caller's transaction. Each
// lease without an ID gets its own ID at generation 1; other records keep their
// bytes. Migrate calls it only below 31, so existing audit tables are refused.
func Upgrade31(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('remote_certificates','remote_sessions')`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return ErrAuthority
	}
	rows, err := tx.Query(`SELECT key FROM benches WHERE json_type(record,'$.Lease')='object' AND coalesce(json_extract(record,'$.Lease.ID'),'')=''`)
	if err != nil {
		return err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, key)
	}
	err = rows.Err()
	if e := rows.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	for _, key := range keys {
		id, err := model.Nonce()
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE benches SET record=json_set(record,'$.Lease.ID',?,'$.Lease.Generation',1) WHERE key=?`, id, key); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(tables); err != nil {
		return err
	}
	_, err = tx.Exec("PRAGMA user_version=31")
	return err
}

// Upgrade32 moves schema 31 state to 32 inside the caller's transaction. Old
// certificate and session rows become write access with no grant or principal.
// It refuses state that already holds grant or watch scope tables.
func Upgrade32(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('remote_grants','remote_watch_scopes')`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return ErrAuthority
	}
	_, err := tx.Exec(`ALTER TABLE remote_certificates ADD COLUMN mode TEXT NOT NULL DEFAULT 'write' CHECK(mode IN ('write','read'));
ALTER TABLE remote_certificates ADD COLUMN grant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE remote_certificates ADD COLUMN principal TEXT NOT NULL DEFAULT '';
ALTER TABLE remote_sessions ADD COLUMN access TEXT NOT NULL DEFAULT 'write' CHECK(access IN ('write','read'));
ALTER TABLE remote_sessions ADD COLUMN grant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE remote_sessions ADD COLUMN principal TEXT NOT NULL DEFAULT '';
CREATE TABLE remote_grants(id TEXT PRIMARY KEY,principal TEXT NOT NULL,scope TEXT NOT NULL,mode TEXT NOT NULL CHECK(mode IN ('read','write')),created_by TEXT NOT NULL,created_at TEXT NOT NULL,expires_at TEXT NOT NULL DEFAULT '',removed_at TEXT NOT NULL DEFAULT '');
CREATE INDEX remote_grants_active ON remote_grants(removed_at);
CREATE TABLE remote_watch_scopes(id TEXT PRIMARY KEY,key TEXT NOT NULL,bench_id TEXT NOT NULL,grant_id TEXT NOT NULL,principal TEXT NOT NULL,serial INTEGER NOT NULL,root TEXT NOT NULL,boot_id TEXT NOT NULL,host_id TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE INDEX remote_watch_scopes_bench ON remote_watch_scopes(bench_id);
PRAGMA user_version=32`)
	return err
}

// sessions34 is remote_sessions as schema 34 has it: kind also allows attach.
const sessions34 = `CREATE TABLE remote_sessions_34(id INTEGER PRIMARY KEY,serial INTEGER NOT NULL,key TEXT NOT NULL,bench_id TEXT NOT NULL,fingerprint TEXT NOT NULL,source TEXT NOT NULL,kind TEXT NOT NULL CHECK(kind IN ('shell','exec','sftp','attach')),command_name TEXT NOT NULL,started_at TEXT NOT NULL,ended_at TEXT NOT NULL DEFAULT '',bytes_in INTEGER NOT NULL DEFAULT 0,bytes_out INTEGER NOT NULL DEFAULT 0,end_reason TEXT NOT NULL DEFAULT '' CHECK(end_reason IN ('','exit','closed','fenced','expired','revoked','refused')),access TEXT NOT NULL DEFAULT 'write' CHECK(access IN ('write','read')),grant_id TEXT NOT NULL DEFAULT '',principal TEXT NOT NULL DEFAULT '');
INSERT INTO remote_sessions_34(id,serial,key,bench_id,fingerprint,source,kind,command_name,started_at,ended_at,bytes_in,bytes_out,end_reason,access,grant_id,principal) SELECT id,serial,key,bench_id,fingerprint,source,kind,command_name,started_at,ended_at,bytes_in,bytes_out,end_reason,access,grant_id,principal FROM remote_sessions;
DROP TABLE remote_sessions;
ALTER TABLE remote_sessions_34 RENAME TO remote_sessions;
CREATE INDEX remote_sessions_key ON remote_sessions(key);
CREATE INDEX remote_sessions_open ON remote_sessions(bench_id,end_reason);
ALTER TABLE remote_watch_scopes ADD COLUMN web_session TEXT NOT NULL DEFAULT '';
CREATE TABLE remote_web_sessions(id TEXT PRIMARY KEY,principal TEXT NOT NULL,method TEXT NOT NULL CHECK(method IN ('oidc','key')),source TEXT NOT NULL,started_at TEXT NOT NULL,ended_at TEXT NOT NULL DEFAULT '',end_reason TEXT NOT NULL DEFAULT '' CHECK(end_reason IN ('','signed_out','idle','expired','revoked','restart')),bytes_out INTEGER NOT NULL DEFAULT 0);
PRAGMA user_version=34`

// Upgrade34 moves schema 33 state to 34 inside the caller's transaction: it
// rebuilds remote_sessions so kind also allows attach, keeping every row and
// index; gives watch scopes a web session (empty for a watcher's); and creates
// the web session audit table. It refuses state that already holds that table.
func Upgrade34(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('remote_web_sessions','remote_sessions_34')`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return ErrAuthority
	}
	_, err := tx.Exec(sessions34)
	return err
}

// relay35 creates the relay connection audit: one row per connection a relay
// made, open until it has an end reason. It holds no key, only its fingerprint.
// It also records which path opened each web session: via is "socket" or
// "relay:<name>" (empty for a row from schema 34).
const relay35 = `ALTER TABLE remote_web_sessions ADD COLUMN via TEXT NOT NULL DEFAULT '';
CREATE TABLE remote_relay_connections(id INTEGER PRIMARY KEY,relay TEXT NOT NULL,fingerprint TEXT NOT NULL,source TEXT NOT NULL,started_at TEXT NOT NULL,ended_at TEXT NOT NULL DEFAULT '',end_reason TEXT NOT NULL DEFAULT '' CHECK(end_reason IN ('','closed','revoked','restart','limit')),channels INTEGER NOT NULL DEFAULT 0);
PRAGMA user_version=35`

// Upgrade35 moves schema 34 state to 35 inside the caller's transaction: it
// creates the relay connection audit table and gives the web session audit its
// via column. It refuses state that already holds that table.
func Upgrade35(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='remote_relay_connections'`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return ErrAuthority
	}
	_, err := tx.Exec(relay35)
	return err
}

// Upgrade runs the remote access upgrades from state schema v up to 32: 30
// passes through 31, 31 through 32, and 32 needs nothing. Schema 33 belongs to
// the bench event log; Upgrade34 and Upgrade35 follow it. Any other version is refused.
func Upgrade(tx *sql.Tx, v int) error {
	switch {
	case v == 30:
		if err := Upgrade31(tx); err != nil {
			return err
		}
		return Upgrade32(tx)
	case v == 31:
		return Upgrade32(tx)
	case v == 32:
		return nil
	}
	return ErrAuthority
}
