package workspacediscard

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

func record(t *testing.T, state, key, id, when, request string) {
	t.Helper()
	dir := filepath.Join(Directory(state, key), id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(Record{Version: Version, ID: id, Key: key, RequestID: request, UID: 7, Time: when})
	if err := os.WriteFile(filepath.Join(dir, "discard.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// At most MaxRetained discards stay per workspace; the oldest go first, and
// anything that is not a readable record of this key is never removed.
func TestPruneKeepsTheNewestEightAndOnlyRecords(t *testing.T) {
	state := t.TempDir()
	for n := 0; n < MaxRetained+2; n++ {
		record(t, state, "card", fmt.Sprintf("%032x", n), fmt.Sprintf("2026-12-09T10:00:%02dZ", n), "r")
	}
	stranger := filepath.Join(Directory(state, "card"), "notes")
	if err := os.WriteFile(stranger, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := prune(state, "card"); err != nil {
		t.Fatal(err)
	}
	kept, err := records(state, "card")
	if err != nil || len(kept) != MaxRetained || kept[0].ID != fmt.Sprintf("%032x", 2) {
		t.Fatalf("pruned to %d records starting %v: %v", len(kept), kept, err)
	}
	if _, err := os.Lstat(stranger); err != nil {
		t.Fatal("prune removed an entry that is not a discard", err)
	}
}

// A retried request finds the discard it kept, and only its own: another
// caller's or another request's record never answers it.
func TestRetainedNamesOnlyTheRequestsOwnDiscard(t *testing.T) {
	state := t.TempDir()
	id := strings.Repeat("a", 32)
	record(t, state, "card", id, "2026-12-09T10:00:00Z", "discard-1")
	if got, ok := Retained(state, "card", 7, "discard-1"); !ok || got != id {
		t.Fatalf("retained discard not found: %q %v", got, ok)
	}
	for _, miss := range []struct {
		uid     uint32
		request string
		key     string
	}{{8, "discard-1", "card"}, {7, "discard-2", "card"}, {7, "discard-1", "other"}, {7, "", "card"}} {
		if got, ok := Retained(state, miss.key, miss.uid, miss.request); ok {
			t.Fatalf("%+v answered with %q", miss, got)
		}
	}
}

// Reclaim forgets a workspace's discards: none survive it, and another
// workspace's stay.
func TestForgetRemovesOnlyThatWorkspacesDiscards(t *testing.T) {
	state := t.TempDir()
	record(t, state, "card", strings.Repeat("a", 32), "2026-12-09T10:00:00Z", "r")
	record(t, state, "other", strings.Repeat("b", 32), "2026-12-09T10:00:00Z", "r")
	if err := Forget(state, "card"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(Directory(state, "card")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reclaimed workspace kept its discards", err)
	}
	if kept, _ := records(state, "other"); len(kept) != 1 {
		t.Fatal("another workspace's discards went too")
	}
	if Forget(state, "card") != nil || Forget(state, "../card") == nil {
		t.Fatal("forget is not idempotent, or accepted a path for a key")
	}
}

// Open removes staging an interrupted discard left, never a published one.
func TestOpenRemovesOnlyInterruptedStaging(t *testing.T) {
	state := t.TempDir()
	id := strings.Repeat("c", 32)
	record(t, state, "card", id, "2026-12-09T10:00:00Z", "r")
	staging := filepath.Join(Directory(state, "card"), ".staging-"+strings.Repeat("d", 32))
	if err := os.Mkdir(staging, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := open(state, "card"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("interrupted staging survived", err)
	}
	if kept, _ := records(state, "card"); len(kept) != 1 {
		t.Fatal("open removed a published discard")
	}
	if info, err := os.Lstat(Directory(state, "card")); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("retention is not private", info, err)
	}
}

func TestStatusEntriesCountRenamesOnceAndNameFiveShownPaths(t *testing.T) {
	raw := []byte(" M a.txt\x00R  new.txt\x00old.txt\x00?? dir/x\x00?? tab\there\x00?? " + strings.Repeat("é", 200) + "\x00?? sixth\x00")
	list := entries(raw)
	if len(list) != 6 || list[1].path != "new.txt" || list[1].from != "old.txt" {
		t.Fatalf("parsed %+v", list)
	}
	shownPaths := first(list)
	if len(shownPaths) != model.MaxDirtyPaths || shownPaths[3] != `"tab\there"` || len(shownPaths[4]) > MaxPathBytes || !strings.HasSuffix(shownPaths[4], "...") {
		t.Fatalf("shown paths %q", shownPaths)
	}
	if got := lines("api", list[:2]); got != "api\t M\ta.txt\napi\tR \tnew.txt\told.txt\n" {
		t.Fatalf("paths.txt lines %q", got)
	}
	if first(nil) == nil {
		t.Fatal("no paths must still be a list")
	}
}

// Discard acts only on a ready, held workspace with a complete checkpoint.
func TestReadyRefusesEveryOtherWorkspaceState(t *testing.T) {
	base := func() *model.Bench {
		return &model.Bench{Lease: &model.Lease{Holder: "worker"}, Workspace: &model.Workspace{Phase: "ready",
			Members:    []model.WorkspaceMember{{Name: "api"}},
			Checkpoint: &model.WorkspaceCheckpoint{Members: []model.WorkspaceCommit{{Name: "api", Commit: strings.Repeat("c", 40)}}}}}
	}
	if err := ready(base()); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*model.Bench){
		"pending":       func(b *model.Bench) { b.Workspace.Pending = &model.WorkspaceCheckpoint{} },
		"archived":      func(b *model.Bench) { b.Workspace.Archive = &model.WorkspaceArchive{} },
		"transfer":      func(b *model.Bench) { b.Workspace.Transfer = &model.WorkspaceTransfer{} },
		"repair":        func(b *model.Bench) { b.Workspace.InitializationRepair = &model.WorkspaceInitializationRepair{} },
		"prepared":      func(b *model.Bench) { b.Workspace.Phase = "prepared" },
		"released":      func(b *model.Bench) { b.Lease = nil },
		"no-checkpoint": func(b *model.Bench) { b.Workspace.Checkpoint = nil },
	} {
		b := base()
		change(b)
		want := ErrState
		if name == "no-checkpoint" {
			want = ErrNoCheckpoint
		}
		if err := ready(b); !reflect.DeepEqual(err, want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
