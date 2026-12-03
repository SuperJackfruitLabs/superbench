package remoteschema

import (
	"database/sql"
	"errors"
	"time"
)

// A RelayConn is one relay connection's audit row. It holds the relay's name
// and its key's fingerprint, never the key or a channel's content. Channels
// counts the channels the connection opened.
type RelayConn struct {
	Relay, Fingerprint, Source string
	StartedAt, EndedAt         time.Time
	EndReason                  string
	Channels                   int64
}

func relayEnding(reason string) bool {
	switch reason {
	case "closed", "revoked", "restart", "limit":
		return true
	}
	return false
}

// InsertRelayConn records an open relay connection and returns its ID.
// Inserting prunes the oldest ended rows past MaxAuditRows.
func InsertRelayConn(tx *sql.Tx, c RelayConn) (int64, error) {
	if c.Relay == "" || c.Fingerprint == "" || c.EndReason != "" || !c.EndedAt.IsZero() || c.Channels < 0 {
		return 0, errAudit
	}
	result, err := tx.Exec(`INSERT INTO remote_relay_connections(relay,fingerprint,source,started_at,channels) VALUES (?,?,?,?,?)`, c.Relay, c.Fingerprint, c.Source, stamp(c.StartedAt), c.Channels)
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(`DELETE FROM remote_relay_connections WHERE rowid IN (SELECT rowid FROM remote_relay_connections WHERE end_reason!='' ORDER BY rowid LIMIT max(0,(SELECT count(*) FROM remote_relay_connections)-?))`, MaxAuditRows)
	return id, err
}

// EndRelayConn ends a relay connection with its channel count. A connection
// already ended keeps its reason and time and only gains channels, which never
// go down. An unknown connection is an error.
func EndRelayConn(tx *sql.Tx, id int64, reason string, at time.Time, channels int64) error {
	if !relayEnding(reason) || channels < 0 {
		return errAudit
	}
	result, err := tx.Exec(`UPDATE remote_relay_connections SET channels=max(channels,?),ended_at=CASE WHEN end_reason='' THEN ? ELSE ended_at END,end_reason=CASE WHEN end_reason='' THEN ? ELSE end_reason END WHERE id=?`, channels, stamp(at), reason, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.Join(errors.New("relay connection not recorded"), err)
	}
	return nil
}

// EndLeftoverRelayConns ends, as "restart", every relay connection an earlier
// process left open: connections live in memory, so none survives a start. It
// returns how many it ended.
func EndLeftoverRelayConns(tx *sql.Tx, at time.Time) (int, error) {
	result, err := tx.Exec(`UPDATE remote_relay_connections SET ended_at=?,end_reason='restart' WHERE end_reason=''`, stamp(at))
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}
