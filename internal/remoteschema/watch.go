package remoteschema

import (
	"database/sql"
	"time"
)

// A WatchScope is the identity a read-only watcher's view of one bench is
// pinned to: the grant and principal it runs under, the certificate serial,
// and the root, boot and host it was made on. A web session's scope has serial
// 0 and names its web session; a watcher's has an empty WebSession.
type WatchScope struct {
	ID, Key, BenchID, GrantID, Principal string
	Serial                               uint64
	Root, BootID, HostID                 string
	CreatedAt                            time.Time
	WebSession                           string
}

func InsertWatchScope(tx *sql.Tx, s WatchScope) error {
	if !signed(s.Serial) || s.ID == "" || s.Key == "" || s.BenchID == "" {
		return errAudit
	}
	_, err := tx.Exec(`INSERT INTO remote_watch_scopes(id,key,bench_id,grant_id,principal,serial,root,boot_id,host_id,created_at,web_session) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		s.ID, s.Key, s.BenchID, s.GrantID, s.Principal, int64(s.Serial), s.Root, s.BootID, s.HostID, stamp(s.CreatedAt), s.WebSession)
	return err
}

func DeleteWatchScope(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`DELETE FROM remote_watch_scopes WHERE id=?`, id)
	return err
}

// WatchScopes lists scopes oldest first, for one bench or, when benchID is
// empty, all.
func WatchScopes(r Reader, benchID string) ([]WatchScope, error) {
	rows, err := r.Query(`SELECT id,key,bench_id,grant_id,principal,serial,root,boot_id,host_id,created_at,web_session FROM remote_watch_scopes WHERE ?='' OR bench_id=? ORDER BY rowid`, benchID, benchID)
	if err != nil {
		return nil, err
	}
	var out []WatchScope
	err = scan(rows, func() error {
		var s WatchScope
		var serial int64
		var created string
		if err := rows.Scan(&s.ID, &s.Key, &s.BenchID, &s.GrantID, &s.Principal, &serial, &s.Root, &s.BootID, &s.HostID, &created, &s.WebSession); err != nil {
			return err
		}
		s.Serial = uint64(serial)
		var err error
		s.CreatedAt, err = parse(created)
		out = append(out, s)
		return err
	})
	return out, err
}
