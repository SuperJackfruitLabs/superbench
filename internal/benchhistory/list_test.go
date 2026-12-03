package benchhistory

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
)

func insertRaw(t *testing.T, db *sql.DB, key string, n int) {
	t.Helper()
	inTx(t, db, func(tx *sql.Tx) error {
		for i := 0; i < n; i++ {
			if _, err := tx.Exec(`INSERT INTO bench_events(key,generation,at,kind) VALUES(?,0,?,'leased')`, key, fmt.Sprintf("t%05d", i)); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestListPagesNewestFirst(t *testing.T) {
	db := upgraded(t)
	insertRaw(t, db, "a", 25)
	insertRaw(t, db, "b", 3)
	var ids []int64
	before := int64(0)
	for page := 0; ; page++ {
		p, err := List(db, "a", before, 10)
		if err != nil {
			t.Fatal(err)
		}
		for i, e := range p.Events {
			if e.Key != "a" {
				t.Fatalf("event of key %q", e.Key)
			}
			if i > 0 && e.ID >= p.Events[i-1].ID {
				t.Fatalf("not descending: %d after %d", e.ID, p.Events[i-1].ID)
			}
			ids = append(ids, e.ID)
		}
		if page < 2 {
			if len(p.Events) != 10 || p.Next != p.Events[9].ID {
				t.Fatalf("page %d: %d events, next %d", page, len(p.Events), p.Next)
			}
		} else {
			if len(p.Events) != 5 || p.Next != 0 {
				t.Fatalf("last page: %d events, next %d", len(p.Events), p.Next)
			}
			break
		}
		before = p.Next
	}
	if len(ids) != 25 {
		t.Fatalf("%d events over all pages", len(ids))
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] >= ids[i-1] {
			t.Fatalf("pages overlap or reorder at %d", i)
		}
	}
}

func TestListLimitBounds(t *testing.T) {
	db := upgraded(t)
	for _, limit := range []int{0, 1001, -1} {
		if _, err := List(db, "a", 0, limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
	for _, limit := range []int{1, 1000} {
		if _, err := List(db, "a", 0, limit); err != nil {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
	if _, err := List(db, "a", -1, 10); err == nil {
		t.Fatal("negative before accepted")
	}
}

func TestListUnknownKeyEmpty(t *testing.T) {
	db := upgraded(t)
	insertRaw(t, db, "a", 2)
	p, err := List(db, "nope", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Events) != 0 || p.Next != 0 || p.Dropped != 0 {
		t.Fatalf("page %+v", p)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"events":[],"next":0,"dropped":0}` {
		t.Fatalf("json %s", raw)
	}
}

func TestEventJSONNames(t *testing.T) {
	raw, err := json.Marshal(Event{ID: 1, Key: "k", Generation: 2, At: "a", Kind: "leased", LeaseID: "l", LeaseGeneration: 3, Holder: "h", Detail: json.RawMessage(`{}`), Count: 1, LastAt: "b"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":1,"key":"k","generation":2,"at":"a","kind":"leased","lease_id":"l","lease_generation":3,"holder":"h","detail":{},"count":1,"last_at":"b"}`
	if string(raw) != want {
		t.Fatalf("json %s", raw)
	}
}
