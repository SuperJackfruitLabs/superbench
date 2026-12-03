package autoarchive

import (
	"database/sql"
	"fmt"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchhistory"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
)

// recordRefusal writes a refused archive attempt to the bench's event log.
// The sweep's result is unaffected by a failure here; the caller reports it.
func (m *Manager) recordRefusal(key string, generation uint32, reason string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := statestore.Within(m.Store.State, nil, func(s *statestore.Session) error {
		return s.Update(func(tx *sql.Tx) error {
			if err := benchstate.CheckVersion(tx); err != nil {
				return err
			}
			return benchhistory.RecordRefusal(tx, key, generation, reason, now)
		})
	})
	if err != nil {
		return fmt.Errorf("record archive refusal of %s: %w", key, err)
	}
	return nil
}
