package benchstate

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/repository"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
)

// Shared fixtures for the in-package tests that need unexported access. The
// black-box tests in benchstateit carry their own copy of the same helpers.

func oldDatabase(t *testing.T, version int, b *model.Bench) *sql.DB {
	t.Helper()
	db, err := statestore.Open(filepath.Join(t.TempDir(), "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec("CREATE TABLE benches (key TEXT PRIMARY KEY, record TEXT NOT NULL CHECK(json_valid(record)))"); err != nil {
		t.Fatal(err)
	}
	if b != nil {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("INSERT INTO benches VALUES (?, ?)", b.Key, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("PRAGMA user_version=" + strconv.Itoa(version)); err != nil {
		t.Fatal(err)
	}
	return db
}
func migrateForTest(db *sql.DB, state string, pin func(*model.Bench) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = Migrate(tx, state, pin); err != nil {
		return err
	}
	return tx.Commit()
}
func assertVersion(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow("PRAGMA user_version").Scan(&got); err != nil || got != want {
		t.Fatal(got, want, err)
	}
}

func aggregate() *model.Bench {
	data := "/srv/data"
	root := filepath.Join(data, "benches", "card")
	repo := "/srv/source.git"
	return &model.Bench{Key: "card", Path: root, Lease: &model.Lease{Holder: "initialization", Token: strings.Repeat("a", 48), Continuation: strings.Repeat("b", 32)}, Workspace: &model.Workspace{ID: strings.Repeat("c", 32), CreationID: "request1", Phase: "materializing", CheckpointRepository: "api", Members: []model.WorkspaceMember{{Name: "api", Repository: repo, Branch: "bench/card", Base: "main", Path: filepath.Join(root, "api"), Mirror: repository.Path(data, repo), Source: strings.Repeat("d", 40), ObjectFormat: "sha1"}}}}
}
