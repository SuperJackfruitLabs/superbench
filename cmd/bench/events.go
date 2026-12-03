package main

import (
	"database/sql"
	"fmt"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchhistory"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
)

// benchEvents reads one page of a bench's event log without creating state.
// State older than the event log is refused; an absent state has no events.
func benchEvents(state, key string, before int64, limit int) (page benchhistory.Page, err error) {
	err = statestore.Read(state, func(db *sql.DB) error {
		if db == nil {
			page = benchhistory.Page{Events: []benchhistory.Event{}}
			return nil
		}
		var version int
		if e := db.QueryRow(`PRAGMA user_version`).Scan(&version); e != nil {
			return e
		}
		if version != benchstate.SchemaVersion {
			return fmt.Errorf("state schema %d has no event log (need %d): run bench migrate", version, benchstate.SchemaVersion)
		}
		page, err = benchhistory.List(db, key, before, limit)
		return err
	})
	return page, err
}
