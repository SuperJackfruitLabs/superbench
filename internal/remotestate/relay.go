package remotestate

import (
	"database/sql"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
)

// RelayStarted records an open relay connection and returns its row ID.
func (m Manager) RelayStarted(c remoteschema.RelayConn) (int64, error) {
	if err := m.valid(); err != nil {
		return 0, err
	}
	if c.StartedAt.IsZero() {
		c.StartedAt = m.now()
	}
	var id int64
	err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) (err error) {
		id, err = remoteschema.InsertRelayConn(tx, c)
		return err
	})
	return id, err
}

// RelayEnded ends a relay connection's row with its reason and channel count.
func (m Manager) RelayEnded(id int64, reason string, channels int64) error {
	if err := m.valid(); err != nil {
		return err
	}
	return m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		return remoteschema.EndRelayConn(tx, id, reason, m.now(), channels)
	})
}

// EndLeftoverRelayConns ends, as "restart", every relay connection row an
// earlier process left open. Serve calls it before it listens.
func (m Manager) EndLeftoverRelayConns() error {
	if err := m.valid(); err != nil {
		return err
	}
	return m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		_, err := remoteschema.EndLeftoverRelayConns(tx, m.now())
		return err
	})
}
