package benchhistory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Event is one row of a bench's log. Lease columns name the lease the event
// is about; Count and LastAt grow only when an archive refusal folds.
type Event struct {
	ID              int64           `json:"id"`
	Key             string          `json:"key"`
	Generation      uint32          `json:"generation"`
	At              string          `json:"at"`
	Kind            string          `json:"kind"`
	LeaseID         string          `json:"lease_id"`
	LeaseGeneration uint64          `json:"lease_generation"`
	Holder          string          `json:"holder"`
	Detail          json.RawMessage `json:"detail"`
	Count           int64           `json:"count"`
	LastAt          string          `json:"last_at"`
}

// Page is a run of events, newest first. Next is the before value for the
// following page, 0 when there is none; Dropped counts rows the cap removed.
type Page struct {
	Events  []Event `json:"events"`
	Next    int64   `json:"next"`
	Dropped int64   `json:"dropped"`
}

// Querier is the read surface List needs: a *sql.DB or a *sql.Tx.
type Querier interface {
	QueryRow(string, ...any) *sql.Row
	Query(string, ...any) (*sql.Rows, error)
}

// List returns up to limit (1-1000) events of key with an ID below before
// (0 for the newest), newest first. An unknown key is an empty page.
func List(db Querier, key string, before int64, limit int) (Page, error) {
	if limit < 1 || limit > 1000 {
		return Page{}, fmt.Errorf("event limit %d outside 1-1000", limit)
	}
	if before < 0 {
		return Page{}, fmt.Errorf("event before %d is negative", before)
	}
	page := Page{Events: []Event{}}
	err := db.QueryRow(`SELECT dropped FROM bench_event_trims WHERE key=?`, key).Scan(&page.Dropped)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Page{}, err
	}
	rows, err := db.Query(`SELECT id,key,generation,at,kind,lease_id,lease_generation,holder,detail,count,last_at FROM bench_events WHERE key=? AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?`, key, before, before, limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Event
		var detail string
		if err = rows.Scan(&e.ID, &e.Key, &e.Generation, &e.At, &e.Kind, &e.LeaseID, &e.LeaseGeneration, &e.Holder, &detail, &e.Count, &e.LastAt); err != nil {
			return Page{}, err
		}
		e.Detail = json.RawMessage(detail)
		page.Events = append(page.Events, e)
	}
	if err = rows.Err(); err != nil {
		return Page{}, err
	}
	if len(page.Events) > limit {
		page.Events = page.Events[:limit]
		page.Next = page.Events[limit-1].ID
	}
	return page, nil
}
