package freshtree_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/freshtree"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacediscard"
)

var _ freshtree.Discarder = (*payload)(nil)

// overflowedBy counts discard vectors refused at the route's output bound.
var overflowedBy = map[*payload]int{}

// Discard stands in for the helper's discard route: one vector, run as the
// payload in the member, with the route's output bound.
func (p *payload) Discard(ctx context.Context, b *model.Bench, member, _ string, args []string, input []byte, limit uint64) (out []byte, err error) {
	err = p.as("discard", func() error {
		c := gitcontrol.Command(ctx, filepath.Join(b.Path, member), args...)
		c.Env = append(gitcontrol.Environment(os.Environ()), identity...)
		c.Stdin = bytes.NewReader(input)
		raw, e := c.Output()
		if e == nil && uint64(len(raw)) > limit {
			overflowedBy[p]++
			return io.ErrShortBuffer
		}
		out = raw
		return e
	})
	return out, err
}

// payloadState is what the payload sees in one member: its files, status and HEAD.
func (f *fixture) payloadState(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := f.payload.as("look", func() error {
		out["status"], _ = git(dir, "status", "--porcelain=v1", "--untracked-files=all")
		out["HEAD"], _ = git(dir, "rev-parse", "HEAD")
		entries, err := os.ReadDir(dir)
		for _, e := range entries {
			if !e.IsDir() {
				raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
				out[e.Name()] = string(raw)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A Fresh workspace discards only through the payload route: the daemon
// never enters the tree, the bound refuses whole, ignored files stay, and the
// retained bundle restores the payload's exact work.
func TestFreshDiscardRoutesThroughThePayloadAndKeepsTheWork(t *testing.T) {
	f := newFixture(t)
	if _, err := f.initialize(f.selector); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l := f.lifecycle(f.selector)
	held, err := l.Acquire(ctx, "card", "writer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.manager(f.selector).PrepareAcquired(ctx, held, "", false); err != nil {
		t.Fatal(err)
	}
	member := held.Workspace.Members[1]
	checkpoint := held.Workspace.Checkpoint.Members[1].Commit
	if err = f.payload.as("work", func() error {
		if err := os.MkdirAll(filepath.Join(freshtree.Admin(held, member.Name), "info"), 0700); err != nil {
			return err
		}
		for name, content := range map[string]string{filepath.Join(freshtree.Admin(held, member.Name), "info", "exclude"): "*.log\n", filepath.Join(member.Path, "after.txt"): "committed after\n"} {
			if err := os.WriteFile(name, []byte(content), 0600); err != nil {
				return err
			}
		}
		if _, err := git(member.Path, "add", "after.txt"); err != nil {
			return err
		}
		if _, err := git(member.Path, "commit", "-m", "payload commit after the checkpoint"); err != nil {
			return err
		}
		for name, content := range map[string]string{"package.json": "{\"changed\":true}\n", "untracked.txt": "payload scratch\n", "run.log": "ignored\n"} {
			if err := os.WriteFile(filepath.Join(member.Path, name), []byte(content), 0600); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := f.payloadState(t, member.Path)
	request := workspacediscard.Request{Key: "card", Token: held.Lease.Token, RequestID: "discard-1"}

	// Over the bound: refused, nothing changed.
	if _, err = (workspacediscard.Manager{Lifecycle: l, Bound: 64}).Discard(ctx, request); !errors.Is(err, workspacediscard.ErrTooLarge) {
		t.Fatalf("oversized Fresh discard: %v", err)
	}
	if overflowedBy[f.payload] == 0 {
		t.Fatal("the oversized pack was not refused at the route's output bound")
	}
	if !reflect.DeepEqual(before, f.payloadState(t, member.Path)) {
		t.Fatal("a refused Fresh discard changed the payload tree")
	}
	// A root entry outside every member is refused, not removed.
	stray := filepath.Join(held.Path, "stray")
	if err = f.payload.as("work", func() error { return os.WriteFile(stray, nil, 0600) }); err != nil {
		t.Fatal(err)
	}
	if _, err = (workspacediscard.Manager{Lifecycle: l}).Discard(ctx, request); !errors.Is(err, workspacediscard.ErrRootEntries) {
		t.Fatalf("Fresh discard with a root entry: %v", err)
	}
	if err = f.payload.as("work", func() error { return os.Remove(stray) }); err != nil {
		t.Fatal(err)
	}

	calls := f.payload.calls["discard"]
	out, err := (workspacediscard.Manager{Lifecycle: l}).Discard(ctx, request)
	if err != nil {
		t.Fatalf("Fresh discard: %v (payload calls %v)", err, f.payload.calls)
	}
	if f.payload.calls["discard"] <= calls || out.Members[1].Paths != 2 || out.Members[1].Checkpoint != checkpoint || out.Members[0].Paths != 0 {
		t.Fatalf("Fresh discard result %+v, payload calls %v", out.Members, f.payload.calls)
	}
	after := f.payloadState(t, member.Path)
	if after["status"] != "" || strings.TrimSpace(after["HEAD"]) != checkpoint || after["run.log"] != "ignored\n" || after["untracked.txt"] != "" {
		t.Fatalf("Fresh member after discard: %v", after)
	}
	if info, err := os.Lstat(f.payload.root); err != nil || info.Mode().Perm() != 0 {
		t.Fatal("payload root privacy changed", err)
	}
	scratch := filepath.Join(t.TempDir(), "restore")
	must(t, filepath.Dir(scratch), "clone", "--quiet", member.Repository, scratch)
	must(t, scratch, "fetch", "--quiet", filepath.Join(out.Retained, member.Name+".bundle"), "refs/heads/discarded:refs/heads/restored")
	must(t, scratch, "checkout", "--quiet", "restored")
	for name, want := range map[string]string{"package.json": "{\"changed\":true}\n", "untracked.txt": "payload scratch\n", "after.txt": "committed after\n"} {
		if raw, err := os.ReadFile(filepath.Join(scratch, name)); err != nil || string(raw) != want {
			t.Fatalf("restored %s = %q %v", name, raw, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(scratch, "run.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an ignored file was kept as discarded work")
	}
	if _, err = l.Checkpoint(ctx, "card", held.Lease.Token); err != nil {
		t.Fatalf("checkpoint after a Fresh discard: %v", err)
	}
	if _, err = l.Release(ctx, "card", held.Lease.Token); err != nil {
		t.Fatalf("release after a Fresh discard: %v", err)
	}
}
