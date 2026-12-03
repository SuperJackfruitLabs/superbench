package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
)

func eventsFixture(t *testing.T) (state, data string) {
	t.Helper()
	root := t.TempDir()
	state, data = filepath.Join(root, "state"), filepath.Join(root, "data")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	b := bench.Bench{Key: "other", Repo: "repo", Branch: "task", Path: filepath.Join(data, "other"), Mirror: filepath.Join(data, "mirror"), Checkpoint: "sealed"}
	raw, err := json.Marshal(map[string]bench.Bench{"other": b})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "benches.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := invokeBench(t, "migrate", "--state", state, "--data", data); err != nil {
		t.Fatal(err)
	}
	db, err := statestore.Open(filepath.Join(state, "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, at := range []string{"t1", "t2", "t3"} {
		if _, err := db.Exec(`INSERT INTO bench_events(key,generation,at,kind) VALUES('card',0,?,'leased')`, at); err != nil {
			t.Fatal(err)
		}
	}
	return state, data
}

func invokeBench(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	prior := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = prior }()
	runErr := run(args)
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return out, runErr
}

type eventsPage struct {
	Events []struct {
		ID int64  `json:"id"`
		At string `json:"at"`
	} `json:"events"`
	Next    int64 `json:"next"`
	Dropped int64 `json:"dropped"`
}

func TestEventsCommandPrintsPage(t *testing.T) {
	state, data := eventsFixture(t)
	read := func(extra ...string) eventsPage {
		t.Helper()
		args := append([]string{"events", "--state", state, "--data", data}, extra...)
		out, err := invokeBench(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		var p eventsPage
		if err := json.Unmarshal(out, &p); err != nil {
			t.Fatal(err, string(out))
		}
		return p
	}
	first := read("--limit", "2", "card")
	if len(first.Events) != 2 || first.Events[0].At != "t3" || first.Events[1].At != "t2" || first.Next != first.Events[1].ID || first.Dropped != 0 {
		t.Fatalf("first page %+v", first)
	}
	rest := read("--limit", "2", "--before", strconv.FormatInt(first.Next, 10), "card")
	if len(rest.Events) != 1 || rest.Events[0].At != "t1" {
		t.Fatalf("oldest page %+v", rest)
	}
	out, err := invokeBench(t, "events", "--state", state, "--data", data, "nobody")
	if err != nil || strings.TrimSpace(string(out)) != `{"events":[],"next":0,"dropped":0}` {
		t.Fatalf("unknown key: %s %v", out, err)
	}
}

func TestEventsCommandRefusesSchema32(t *testing.T) {
	state, data := eventsFixture(t)
	db, err := statestore.Open(filepath.Join(state, "bench.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version=32`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := invokeBench(t, "events", "--state", state, "--data", data, "card"); err == nil || !strings.Contains(err.Error(), "bench migrate") {
		t.Fatalf("schema 32 error: %v", err)
	}
}

func TestEventsCommandNoDatabaseIsEmptyPage(t *testing.T) {
	root := t.TempDir()
	state, data := filepath.Join(root, "state"), filepath.Join(root, "data")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	out, err := invokeBench(t, "events", "--state", state, "--data", data, "card")
	if err != nil || strings.TrimSpace(string(out)) != `{"events":[],"next":0,"dropped":0}` {
		t.Fatalf("no database: %s %v", out, err)
	}
	if _, err := os.Lstat(filepath.Join(state, "bench.db")); !os.IsNotExist(err) {
		t.Fatal("read created a database", err)
	}
}
