package workspaceops

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacediscard"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacereclaim"
)

type dirty struct {
	m          Manager
	origin     string // the api member's remote
	token      string
	api, web   string // member checkouts
	checkpoint string // api's checkpoint commit
	head       string // api's HEAD after the commit made since
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func execute(t *testing.T, m Manager, r protocolv2.Request) *Result {
	t.Helper()
	out, err := m.Execute(context.Background(), r, 42)
	if err != nil {
		t.Fatal(r.Operation, err)
	}
	return out
}

func op(name, token, id string) protocolv2.Request {
	return protocolv2.Request{Version: protocolv2.Version, Operation: name, Key: "card", LeaseToken: token, RequestID: id}
}

// heldDirty is a held legacy workspace whose api member ignores *.log, was
// checkpointed, then got a commit, a modified file, a staged new file,
// untracked files (one binary, one in a new directory) and an ignored log.
func heldDirty(t *testing.T) dirty {
	t.Helper()
	m, r := fixture(t)
	create(t, m, r)
	held := execute(t, m, request("lease"))
	d := dirty{m: m, origin: r.Repositories[0].Repository, token: held.GrantToken, api: filepath.Join(held.Workspace.Path, "api"), web: filepath.Join(held.Workspace.Path, "web")}
	write(t, filepath.Join(d.api, ".gitignore"), "*.log\n")
	git(t, d.api, "add", ".gitignore")
	git(t, d.api, "commit", "-m", "ignore logs")
	cp := execute(t, m, op("checkpoint", d.token, ""))
	d.checkpoint = cp.Workspace.Workspace.Checkpoint.Members[0].Commit
	write(t, filepath.Join(d.api, "after.txt"), "made after the checkpoint\n")
	git(t, d.api, "add", "after.txt")
	git(t, d.api, "commit", "-m", "after the checkpoint")
	d.head = git(t, d.api, "rev-parse", "HEAD")
	write(t, filepath.Join(d.api, "source.txt"), "api changed\n")
	write(t, filepath.Join(d.api, "staged.txt"), "staged only\n")
	git(t, d.api, "add", "staged.txt")
	write(t, filepath.Join(d.api, "untracked.txt"), "untracked\n")
	write(t, filepath.Join(d.api, "new", "deep.txt"), "in a new directory\n")
	write(t, filepath.Join(d.api, "binary.dat"), "\x00\x01\x02binary\xff")
	write(t, filepath.Join(d.api, "build.log"), "ignored output\n")
	return d
}

// tree is every file of a member checkout but its .git link, with content,
// plus its status list: a refusal must leave both byte-identical.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{"status": git(t, dir, "status", "--porcelain=v1", "--untracked-files=all"), "HEAD": git(t, dir, "rev-parse", "HEAD")}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || filepath.Base(path) == ".git" {
			return err
		}
		raw, err := os.ReadFile(path)
		out[path] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDiscardReturnsLegacyWorkspaceToItsCheckpointAndKeepsWhatItRemoved(t *testing.T) {
	d := heldDirty(t)
	before := snapshot(t, d.m)[0]
	webBefore := git(t, d.web, "rev-parse", "HEAD")
	out := execute(t, d.m, op("discard", d.token, "discard-1"))
	k := out.Discard
	if k == nil || len(k.ID) != 32 || k.Retained != filepath.Join(d.m.Store.State, "workspace-discards", "card", k.ID) || len(k.Members) != 2 {
		t.Fatalf("discard result %+v", k)
	}
	if a := k.Members[0]; a.Name != "api" || a.Checkpoint != d.checkpoint || a.Head != d.head || a.Paths != 5 || len(a.FirstPaths) != 5 {
		t.Fatalf("api discard %+v", a)
	}
	if w := k.Members[1]; w.Paths != 0 || w.Head != w.Checkpoint || w.Head != webBefore || len(w.FirstPaths) != 0 {
		t.Fatalf("unchanged web member %+v", w)
	}
	// The tree is the checkpoint, clean; the ignored log stays.
	if git(t, d.api, "status", "--porcelain", "--untracked-files=all") != "" || git(t, d.api, "rev-parse", "HEAD") != d.checkpoint {
		t.Fatal("api member not at its checkpoint")
	}
	if raw, err := os.ReadFile(filepath.Join(d.api, "build.log")); err != nil || string(raw) != "ignored output\n" {
		t.Fatal("discard removed an ignored file", err)
	}
	// The row is unchanged: same lease, token, holder, checkpoint, execution.
	after := snapshot(t, d.m)[0]
	if !reflect.DeepEqual(before, after) || d.m.Store.CheckWorkspaceOwner("card", d.token, "worker") != nil {
		t.Fatal("discard changed the workspace record")
	}
	// The record names everything; paths.txt is the full list.
	listed, err := os.ReadFile(filepath.Join(k.Retained, "paths.txt"))
	if err != nil || !bytes.Contains(listed, []byte("api\t??\tnew/deep.txt\n")) || !bytes.Contains(listed, []byte("api\tA \tstaged.txt\n")) {
		t.Fatalf("paths.txt %q %v", listed, err)
	}
	if info, err := os.Lstat(k.Retained); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("retained discard is not private", err)
	}
	// The bundle restores the exact discarded state over the checkpoint.
	scratch := filepath.Join(t.TempDir(), "restore")
	git(t, filepath.Dir(scratch), "clone", "--quiet", d.origin, scratch)
	git(t, scratch, "fetch", "--quiet", filepath.Join(k.Retained, "api.bundle"), "refs/heads/discarded:refs/heads/restored")
	git(t, scratch, "checkout", "--quiet", "restored")
	for name, want := range map[string]string{"source.txt": "api changed\n", "staged.txt": "staged only\n", "untracked.txt": "untracked\n", "new/deep.txt": "in a new directory\n", "binary.dat": "\x00\x01\x02binary\xff", "after.txt": "made after the checkpoint\n"} {
		if raw, err := os.ReadFile(filepath.Join(scratch, name)); err != nil || string(raw) != want {
			t.Fatalf("restored %s = %q %v", name, raw, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(scratch, "build.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an ignored file was kept as discarded work")
	}
	if git(t, scratch, "rev-parse", "restored^1") != d.head || git(t, scratch, "show", "restored^2:staged.txt") != "staged only" {
		t.Fatal("restored commit does not carry HEAD and the index")
	}
	// Checkpoint and release now succeed, as usual.
	execute(t, d.m, op("checkpoint", d.token, ""))
	if released := execute(t, d.m, op("release", d.token, "")); released.Workspace.Lease != nil {
		t.Fatal("release kept the lease")
	}
}

// An administrator never discards under a live holder. After stop_admin it
// may, and the lease keeps its token and holder.
func TestDiscardAdminNeedsAFencedLeaseAndKeepsItsOwner(t *testing.T) {
	d := heldDirty(t)
	before := tree(t, d.api)
	if _, err := d.m.Execute(context.Background(), op("discard_admin", "", "admin-1"), 42); !errors.Is(err, workspacediscard.ErrNotFenced) {
		t.Fatalf("discard_admin under a live holder: %v", err)
	}
	if !reflect.DeepEqual(before, tree(t, d.api)) {
		t.Fatal("refused discard_admin changed the tree")
	}
	stopped := execute(t, d.m, protocolv2.Request{Version: protocolv2.Version, Operation: "stop_admin", Key: "card"})
	if stopped.GrantToken != d.token {
		t.Fatal("stop_admin did not grant the held token")
	}
	out := execute(t, d.m, op("discard_admin", "", "admin-1"))
	if out.Discard == nil || git(t, d.api, "rev-parse", "HEAD") != d.checkpoint || git(t, d.api, "status", "--porcelain", "--untracked-files=all") != "" {
		t.Fatal("discard_admin did not return the fenced workspace to its checkpoint")
	}
	row := snapshot(t, d.m)[0]
	if row.Lease == nil || row.Lease.Holder != "worker" || !row.Lease.StopRequested || d.m.Store.CheckWorkspaceOwner("card", d.token, "worker") != nil {
		t.Fatal("discard_admin changed the fenced owner")
	}
	if raw, err := os.ReadFile(filepath.Join(out.Discard.Retained, "discard.json")); err != nil || !strings.Contains(string(raw), `"caller": "admin"`) || !strings.Contains(string(raw), `"request_id": "admin-1"`) {
		t.Fatalf("record %s %v", raw, err)
	}
}

// With no confirmed checkpoint to return to, discard refuses and the tree
// stays byte for byte.
func TestDiscardRefusesWithoutAConfirmedCheckpoint(t *testing.T) {
	d := heldDirty(t)
	before := tree(t, d.api)
	// The remote task branch moves elsewhere: the checkpoint is no longer confirmed.
	git(t, d.origin, "update-ref", "refs/heads/bench/card", git(t, d.origin, "rev-parse", "refs/heads/main"))
	_, err := d.m.Execute(context.Background(), op("discard", d.token, "discard-1"), 42)
	if !errors.Is(err, workspacediscard.ErrNoCheckpoint) {
		t.Fatalf("discard without a confirmed checkpoint: %v", err)
	}
	if !reflect.DeepEqual(before, tree(t, d.api)) {
		t.Fatal("refused discard changed the tree")
	}
	if _, err := os.Lstat(filepath.Join(d.m.Store.State, "workspace-discards", "card")); err == nil {
		if kept, _ := os.ReadDir(filepath.Join(d.m.Store.State, "workspace-discards", "card")); len(kept) != 0 {
			t.Fatal("a refused discard retained something", kept)
		}
	}
}

// discarder is the manager the service builds, under the managed Git context.
func discarder(t *testing.T, m Manager) (workspacediscard.Manager, context.Context) {
	t.Helper()
	repair, err := m.Store.WorkspaceRepair()
	if err != nil {
		t.Fatal(err)
	}
	_, ctx, err := m.Store.WorkspaceArchiveAdministration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return workspacediscard.Manager{Lifecycle: repair.Lifecycle}, ctx
}

// Changes larger than the bound are refused whole: nothing is removed, the
// index keeps its staged entry, nothing is retained.
func TestDiscardRefusesChangesTooLargeToKeep(t *testing.T) {
	d := heldDirty(t)
	before := tree(t, d.api)
	dm, ctx := discarder(t, d.m)
	dm.Bound = 512
	noise := make([]byte, 8<<10) // incompressible, so its bundle passes the bound
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(d.api, "large.bin"), string(noise))
	before[filepath.Join(d.api, "large.bin")] = string(noise)
	before["status"] = git(t, d.api, "status", "--porcelain=v1", "--untracked-files=all")
	if _, err := dm.Discard(ctx, workspacediscard.Request{Key: "card", Token: d.token, RequestID: "big"}); !errors.Is(err, workspacediscard.ErrTooLarge) {
		t.Fatalf("oversized discard: %v", err)
	}
	if !reflect.DeepEqual(before, tree(t, d.api)) {
		t.Fatal("refused discard changed the tree or the index")
	}
	if kept, _ := os.ReadDir(workspacediscard.Directory(d.m.Store.State, "card")); len(kept) != 0 {
		t.Fatal("an oversized discard retained something", kept)
	}
}

// While anything still runs in the workspace, discard refuses before Git.
func TestDiscardRefusesWhileTheWriterRuns(t *testing.T) {
	d := heldDirty(t)
	before := tree(t, d.api)
	dm, ctx := discarder(t, d.m)
	dm.Lifecycle.Stopped = func(*model.Bench) error { return bench.ErrNotFenced }
	if _, err := dm.Discard(ctx, workspacediscard.Request{Key: "card", Token: d.token, RequestID: "running"}); !errors.Is(err, bench.ErrNotFenced) {
		t.Fatalf("discard under a running writer: %v", err)
	}
	if !reflect.DeepEqual(before, tree(t, d.api)) {
		t.Fatal("refused discard changed the tree")
	}
	// It refused before capturing anything, not only before the reset.
	if _, err := os.Lstat(filepath.Join(d.m.Store.State, "workspace-discards")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("discard captured under a running writer", err)
	}
}

// A crash between retention and reset leaves the tree untouched and the
// discard retained under its request: a retry with the same request id is
// told the retained id, and a new discard then resets fully.
func TestDiscardInterruptedAfterRetentionAnswersWithTheRetainedID(t *testing.T) {
	d := heldDirty(t)
	before := tree(t, d.api)
	dm, ctx := discarder(t, d.m)
	crash := errors.New("crash")
	dm.AfterRetain = func() error { return crash }
	if _, err := dm.Discard(ctx, workspacediscard.Request{Key: "card", Token: d.token, RequestID: "discard-1", UID: 42}); !errors.Is(err, crash) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, tree(t, d.api)) {
		t.Fatal("an interrupted discard changed the tree before its reset")
	}
	id, ok := workspacediscard.Retained(d.m.Store.State, "card", 42, "discard-1")
	if !ok {
		t.Fatal("interrupted discard kept no record")
	}
	request := op("discard", d.token, "discard-1")
	status, code, message := ReceiptAnswer(d.m.Store.State, request, 42)(409, "operation_in_doubt", "inspect workspace state before using another request id")
	if status != 409 || code != "operation_in_doubt" || !strings.Contains(message, id) || len(message) > 256 {
		t.Fatalf("in-doubt answer %d %s %q", status, code, message)
	}
	if _, _, message = ReceiptAnswer(d.m.Store.State, op("discard", d.token, "discard-2"), 42)(409, "operation_in_doubt", "x"); !strings.Contains(message, "no file was removed") {
		t.Fatalf("answer for a discard that kept nothing: %q", message)
	}
	if _, _, message = ReceiptAnswer(d.m.Store.State, request, 42)(409, "conflict", "request id was used with another body"); message != "request id was used with another body" {
		t.Fatal("a conflict answer was rewritten")
	}
	out := execute(t, d.m, op("discard", d.token, "discard-2"))
	if out.Discard.ID == id || git(t, d.api, "status", "--porcelain", "--untracked-files=all") != "" || git(t, d.api, "rev-parse", "HEAD") != d.checkpoint {
		t.Fatal("a later discard did not reset fully")
	}
}

// A held workspace already at its checkpoint has nothing to discard.
func TestDiscardOfACleanWorkspaceRefusesAndKeepsNothing(t *testing.T) {
	m, r := fixture(t)
	create(t, m, r)
	held := execute(t, m, request("lease"))
	if _, err := m.Execute(context.Background(), op("discard", held.GrantToken, "discard-1"), 42); !errors.Is(err, workspacediscard.ErrNothing) {
		t.Fatalf("clean discard: %v", err)
	}
	if kept, _ := os.ReadDir(workspacediscard.Directory(m.Store.State, "card")); len(kept) != 0 {
		t.Fatal("a clean discard retained something", kept)
	}
}

// No retained discard outlives a reclaim.
func TestReclaimForgetsRetainedDiscards(t *testing.T) {
	d := heldDirty(t)
	out := execute(t, d.m, op("discard", d.token, "discard-1"))
	b := snapshot(t, d.m)[0]
	saved := reclaimWith
	t.Cleanup(func() { reclaimWith = saved })
	reclaimWith = func(workspacereclaim.Manager, context.Context, string) (*model.Bench, error) { return &b, nil }
	if _, err := d.m.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: "reclaim", Key: "card"}, 42); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(out.Discard.Retained); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a discard survived reclaim", err)
	}
}
