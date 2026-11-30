package remoteschema

import (
	"database/sql"
	"testing"
	"time"
)

func TestWatchScopeRows(t *testing.T) {
	db := audited(t)
	at := time.Date(2026, 11, 29, 10, 0, 0, 5, time.UTC)
	scope := func(id, bench string) WatchScope {
		return WatchScope{ID: id, Key: "card", BenchID: bench, GrantID: "grt_1", Principal: "alice", Serial: 7, Root: "/srv/" + bench, BootID: "boot", HostID: "host", CreatedAt: at}
	}
	if err := within(t, db, func(tx *sql.Tx) error {
		if err := InsertWatchScope(tx, scope("w1", "b1")); err != nil {
			return err
		}
		return InsertWatchScope(tx, scope("w2", "b2"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := within(t, db, func(tx *sql.Tx) error { return InsertWatchScope(tx, scope("w1", "b3")) }); err == nil {
		t.Fatal("duplicate id accepted")
	}
	one, err := WatchScopes(db, "b1")
	if err != nil || len(one) != 1 || one[0] != scope("w1", "b1") {
		t.Fatal("scopes for b1", one, err)
	}
	if all, err := WatchScopes(db, ""); err != nil || len(all) != 2 {
		t.Fatal("all scopes", all, err)
	}
	if err = within(t, db, func(tx *sql.Tx) error { return DeleteWatchScope(tx, "w1") }); err != nil {
		t.Fatal(err)
	}
	if err = within(t, db, func(tx *sql.Tx) error { return DeleteWatchScope(tx, "w2") }); err != nil {
		t.Fatal(err)
	}
	if all, err := WatchScopes(db, ""); err != nil || len(all) != 0 {
		t.Fatal("scopes after delete", all, err)
	}
}
