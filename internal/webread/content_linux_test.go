//go:build linux

package webread

// The fixed commands run for real here: bash, git and find in a member
// checkout, started by ScopeRunner through a launcher that runs them as this
// user (the installed helper and its read-only scope are proven by the root
// fixture in internal/remoteaccessit).
import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// localLauncher runs each command with bash in the admission's root.
type localLauncher struct {
	home     string
	mu       sync.Mutex
	commands []string
}

type localProcess struct{ cmd *exec.Cmd }

func (p localProcess) Wait() (int, string, error) {
	err := p.cmd.Wait()
	if p.cmd.ProcessState == nil {
		return -1, "", err
	}
	if ws := p.cmd.ProcessState.Sys().(syscall.WaitStatus); ws.Signaled() {
		return -1, ws.Signal().String(), nil
	}
	return p.cmd.ProcessState.ExitCode(), "", nil
}

func (p localProcess) Terminate() { _ = p.cmd.Process.Kill() }

func (l *localLauncher) Start(_ context.Context, a remotestate.Admission, spec remotessh.SessionSpec, fds []*os.File) (remotessh.Process, error) {
	defer closeFiles(fds)
	l.mu.Lock()
	l.commands = append(l.commands, spec.Command)
	l.mu.Unlock()
	cmd := exec.Command("/bin/bash", "-c", spec.Command)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Root, fds[0], fds[1], fds[2]
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + l.home, "TMPDIR=" + l.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_OPTIONAL_LOCKS=0"}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return localProcess{cmd}, nil
}

// repo is the bench card whose member api is a real Git checkout.
type repo struct {
	t        *testing.T
	f        *fixture
	root     string
	dir      string
	launcher *localLauncher
	runner   *ScopeRunner
	r        Reader
	b        model.Bench
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	p := &repo{t: t, f: newFixture(t), root: filepath.Join(t.TempDir(), "card")}
	p.dir = filepath.Join(p.root, "api")
	if err := os.MkdirAll(p.dir, 0755); err != nil {
		t.Fatal(err)
	}
	p.git("init", "-q", "--template=")
	return p
}

func (p *repo) git(args ...string) string {
	p.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Dir, cmd.Env = p.dir, []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (p *repo) write(name, content string) {
	p.t.Helper()
	path := filepath.Join(p.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *repo) link(name, target string) {
	p.t.Helper()
	if err := os.Symlink(target, filepath.Join(p.dir, name)); err != nil {
		p.t.Fatal(err)
	}
}

func (p *repo) commit() string {
	p.t.Helper()
	p.git("add", "-A")
	p.git("commit", "-q", "--allow-empty", "-m", "fixture")
	return p.git("rev-parse", "HEAD")
}

// open records the bench with its base and checkpoint commits.
func (p *repo) open(base, checkpoint string) {
	p.b = p.f.contentBench(p.root, base, checkpoint)
	p.launcher = &localLauncher{home: p.t.TempDir()}
	p.runner = &ScopeRunner{Scopes: &fakeScopes{}, Launcher: p.launcher, Now: func() time.Time { return p.f.now }}
	p.r = p.f.contentReader(p.runner)
}

func (p *repo) observe(o webproto.Observation) (any, error) {
	p.t.Helper()
	return observe(p.t, p.r, contentViewer(), o)
}

func (p *repo) unavailable(o webproto.Observation) {
	p.t.Helper()
	if got, err := p.r.Observe(context.Background(), contentViewer(), o); !errors.Is(err, ErrContentUnavailable) {
		p.t.Fatalf("%s %s %q: %v %+v", o.Operation, o.Compare, o.Path, err, got)
	}
}

func (p *repo) file(path string) string {
	p.t.Helper()
	got, err := p.observe(ask(webproto.OpFile, "api", path))
	if err != nil {
		p.t.Fatalf("file %q: %v", path, err)
	}
	return decoded(p.t, &got.(*webproto.FileResult).DataBase64)
}

func (p *repo) diff(compare, path string) *webproto.DiffResult {
	p.t.Helper()
	o := ask(webproto.OpDiff, "api", path)
	if o.Compare = compare; compare == webproto.CompareWorktreeBase {
		o.BaseCheckpoint = ""
	}
	if path == "" {
		o.Member = ""
	}
	got, err := p.observe(o)
	if err != nil {
		p.t.Fatalf("diff %s %q: %v", compare, path, err)
	}
	return got.(*webproto.DiffResult)
}

func (p *repo) tree(path string) []webproto.TreeEntry {
	p.t.Helper()
	got, err := p.observe(ask(webproto.OpTree, "api", path))
	if err != nil {
		p.t.Fatalf("tree %q: %v", path, err)
	}
	return got.(*webproto.TreeResult).Entries
}

func named(entries []webproto.TreeEntry, name string) *webproto.TreeEntry {
	for i := range entries {
		if entries[i].Name == name {
			return &entries[i]
		}
	}
	return nil
}

func TestCompareModes(t *testing.T) {
	p := newRepo(t)
	p.write("f", "v1\n")
	p.write("same", "s\n")
	p.write("dir/x", "x1\n")
	base := p.commit()
	p.write("f", "v2\n")
	checkpoint := p.commit()
	p.write("f", "v3\n")
	p.write("dir/x", "x2\n")
	p.open(base, checkpoint)
	for compare, want := range map[string]string{webproto.CompareWorktreeBase: "-v1\n+v3\n", webproto.CompareCheckpointBase: "-v1\n+v2\n",
		webproto.CompareWorktreeCheckpoint: "-v2\n+v3\n", "": "-v2\n+v3\n"} {
		d := p.diff(compare, "f")
		if data := decoded(t, d.DataBase64); !strings.Contains(data, want) || strings.Count(data, "diff --git") != 1 || !d.Complete || d.Truncated {
			t.Fatalf("%q diff:\n%s", compare, data)
		}
		files := *p.diff(compare, "").Files
		if compare == webproto.CompareCheckpointBase {
			if len(files) != 1 || files[0].Path != "f" || *files[0].Additions != 1 || *files[0].Deletions != 1 || files[0].Status != "modified" {
				t.Fatalf("%q changes %+v", compare, files)
			}
		} else if len(files) != 2 || files[0].Path != "dir/x" || files[1].Path != "f" {
			t.Fatalf("%q changes %+v", compare, files)
		}
	}
	// Only the one path asked: not an unchanged file, not a directory.
	p.unavailable(ask(webproto.OpDiff, "api", "same"))
	p.unavailable(ask(webproto.OpDiff, "api", "dir"))
	// The checkpoint is the record's: another one is stale.
	o := ask(webproto.OpDiff, "api", "f")
	o.BaseCheckpoint = strings.Repeat("9", 64)
	if _, err := p.r.Observe(context.Background(), contentViewer(), o); !errors.Is(err, ErrStale) {
		t.Fatal("another checkpoint", err)
	}
}

func TestIgnoredCollapsed(t *testing.T) {
	p := newRepo(t)
	p.write(".gitignore", "node_modules/\n*.log\n")
	p.write("node_modules/pkg/index.js", "module\n")
	p.write("debug.log", "log\n")
	p.write("src/a.go", "package a\n")
	c := p.commit()
	p.open(c, c)
	root := p.tree("")
	nm, log, src := named(root, "node_modules"), named(root, "debug.log"), named(root, "src")
	if nm == nil || nm.Kind != "directory" || !nm.Ignored || nm.Readable || nm.Size != nil {
		t.Fatalf("node_modules %+v", nm)
	}
	if log == nil || log.Kind != "file" || log.Ignored || !log.Readable || *log.Size != 4 || src == nil || src.Ignored || !src.Readable || named(root, ".git") != nil {
		t.Fatalf("root %+v", root)
	}
	p.unavailable(ask(webproto.OpTree, "api", "node_modules"))
	p.unavailable(ask(webproto.OpTree, "api", "node_modules/pkg"))
	if got := p.tree("src"); len(got) != 1 || got[0].Name != "a.go" {
		t.Fatalf("src %+v", got)
	}
}

// TestSymlinkComponentRefused (Review Focus 2): a symlink in any component
// of a requested path is content_unavailable, never bytes; the tree shows
// symlinks unreadable, without size or target.
func TestSymlinkComponentRefused(t *testing.T) {
	p := newRepo(t)
	p.write(".env", "SECRET=1\n")
	p.write("sub/ok", "ok\n")
	base := p.commit()
	p.link("notes", ".env")
	p.link("dirlink", "sub")
	checkpoint := p.commit()
	p.link("outside", "/etc")
	p.write("sub/ok", "ok2\n")
	p.open(base, checkpoint)
	for _, path := range []string{"notes", "outside/passwd", "outside/hostname", "dirlink/ok", ".env"} {
		p.unavailable(ask(webproto.OpFile, "api", path))
	}
	p.unavailable(ask(webproto.OpTree, "api", "outside"))
	p.unavailable(ask(webproto.OpTree, "api", "dirlink"))
	// Refused as a symlink (exit 3) by each command itself, before git or
	// find can follow it.
	for _, c := range []struct{ command, path string }{{treeCommand, "dirlink"}, {treeCommand, "outside"}, {fileCommand, "notes"}, {fileCommand, "dirlink/ok"}} {
		if out, err := p.runner.Run(context.Background(), contentViewer(), p.b, c.command, stdin("api", c.path), maxListing); err != nil || out.Code != 3 {
			t.Fatalf("%q: exit %d %v", c.path, out.Code, err)
		}
	}
	if out, err := p.runner.Run(context.Background(), contentViewer(), p.b, diffPathCommand, stdin("api", base, "", "dirlink/ok"), maxDiff); err != nil || out.Code != 3 {
		t.Fatalf("worktree diff through dirlink: exit %d %v", out.Code, err)
	}
	o := ask(webproto.OpDiff, "api", "notes")
	o.Compare = webproto.CompareCheckpointBase
	p.unavailable(o)
	p.unavailable(ask(webproto.OpDiff, "api", "dirlink/ok"))
	if got := p.file("sub/ok"); got != "ok2\n" {
		t.Fatal("sub/ok", got)
	}
	root := p.tree("")
	for _, name := range []string{"notes", "dirlink", "outside"} {
		if e := named(root, name); e == nil || e.Kind != "symlink" || e.Readable || e.Size != nil {
			t.Fatalf("%s %+v", name, e)
		}
	}
}

// TestHostilePathNamesAreData (Review Focus 4): names with quotes, $(),
// a leading -, globs and a newline reach bash and git only as data.
func TestHostilePathNamesAreData(t *testing.T) {
	p := newRepo(t)
	names := []string{"$(touch x)", "-rf", `say "hi"`, "a'b", "*", "--output=x", "sp ace", ";touch x;", "`touch x`"}
	for _, n := range names {
		p.write(n, "content of "+n+"\n")
	}
	p.write("a\nb", "newline\n")
	c := p.commit()
	for _, n := range names {
		p.write(n, "changed "+n+"\n")
	}
	p.write("a\nb", "newline 2\n")
	p.open(c, c)

	root := p.tree("")
	for _, n := range names {
		if e := named(root, n); e == nil || !e.Readable {
			t.Fatalf("tree lost %q: %+v", n, root)
		}
		if got := p.file(n); got != "changed "+n+"\n" {
			t.Fatalf("file %q: %q", n, got)
		}
		data := decoded(t, p.diff("", n).DataBase64)
		if !strings.Contains(data, "-content of "+n+"\n+changed "+n+"\n") || strings.Count(data, "diff --git") != 1 {
			t.Fatalf("diff %q:\n%s", n, data)
		}
	}
	if len(root) != len(names) {
		t.Fatalf("a name the contract cannot carry was listed: %+v", root)
	}
	files := *p.diff("", "").Files
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	if want := slices.Sorted(slices.Values(names)); !slices.Equal(paths, want) {
		t.Fatalf("changes %q, want %q", paths, want)
	}
	// A newline cannot be asked for (it is refused before any command), but
	// the command itself takes it as data.
	before := len(p.launcher.commands)
	if _, err := (PayloadContent{Run: p.runner}).File(context.Background(), contentViewer(), p.b, ask(webproto.OpFile, "api", "a\nb")); !errors.Is(err, ErrInvalid) || len(p.launcher.commands) != before {
		t.Fatal("a newline path", err)
	}
	if out, err := p.runner.Run(context.Background(), contentViewer(), p.b, fileCommand, stdin("api", "a\nb"), maxFile); err != nil || string(out.Stdout) != "newline 2\n" {
		t.Fatal("newline as data", err, out)
	}
	for _, command := range p.launcher.commands {
		if !slices.Contains(commands, command) {
			t.Fatalf("a command not fixed:\n%s", command)
		}
	}
	// Nothing was created: no x anywhere under the bench or here.
	if err := filepath.WalkDir(p.root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "x" {
			return fmt.Errorf("created %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat("x"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("x created in the test directory", err)
	}
}

// TestPathspecMagicNamesAreData: names that would be pathspec magic to git
// check-ignore (":(exclude)", ":!", ":/") are classified as the plain names
// they are. "/build/" ignores only the top-level build, never ":/build".
func TestPathspecMagicNamesAreData(t *testing.T) {
	p := newRepo(t)
	p.write(".gitignore", "/build/\n")
	for _, name := range []string{"build/f", ":/build/f", ":(exclude)y/f", ":!x/f", ":(glob)*/f", ":(exclude)node_modules/f"} {
		p.write(name, "data\n")
	}
	c := p.commit()
	p.open(c, c)
	root := p.tree("")
	for _, name := range []string{":", ":(exclude)y", ":!x", ":(glob)*", ":(exclude)node_modules"} {
		if e := named(root, name); e == nil || e.Kind != "directory" || e.Ignored || !e.Readable {
			t.Fatalf("%q: %+v", name, root)
		}
		if got := p.tree(name); len(got) != 1 {
			t.Fatalf("tree %q: %+v", name, got)
		}
	}
	if e := named(root, "build"); e == nil || !e.Ignored {
		t.Fatalf("build: %+v", root)
	}
	if e := named(p.tree(":"), "build"); e == nil || e.Ignored || !e.Readable {
		t.Fatalf(":/build taken as the top-level build: %+v", e)
	}
	if got := p.tree(":/build"); len(got) != 1 || got[0].Name != "f" {
		t.Fatalf("tree :/build: %+v", got)
	}
	if got := p.file(":(exclude)y/f"); got != "data\n" {
		t.Fatal(got)
	}
}

// TestDiffLimitsInGit: 2 001 changed files list 2 000 and say truncated
// (2 000 do not); a 3 MiB diff is served as exactly 2 MiB, cut; a text file
// of 1 MiB is served, one byte more is not.
func TestDiffLimitsInGit(t *testing.T) {
	p := newRepo(t)
	for i := 0; i <= maxFiles; i++ {
		p.write(fmt.Sprintf("many/f%04d", i), "a\n")
	}
	p.write("big.txt", "small\n")
	p.write("exact", strings.Repeat("e", maxFile))
	p.write("over", strings.Repeat("o", maxFile+1))
	c := p.commit()
	for i := 0; i <= maxFiles; i++ {
		p.write(fmt.Sprintf("many/f%04d", i), "b\n")
	}
	p.write("big.txt", strings.Repeat("a line of the big diff\n", 3<<20/23))
	p.open(c, c)

	list := func() (int, int) {
		o := ask(webproto.OpDiff, "", "")
		total, cutPages := 0, 0
		for {
			got, err := p.observe(o)
			if err != nil {
				t.Fatal(err)
			}
			d := got.(*webproto.DiffResult)
			total += len(*d.Files)
			if d.Truncated {
				cutPages++
			}
			if d.Complete {
				return total, cutPages
			}
			o.Cursor = d.NextCursor
		}
	}
	if total, cut := list(); total != maxFiles || cut != 1 {
		t.Fatalf("2 002 changed: listed %d, truncated pages %d", total, cut)
	}
	p.git("checkout", "--", "big.txt", "many/f2000")
	if total, cut := list(); total != maxFiles || cut != 0 {
		t.Fatalf("2 000 changed: listed %d, truncated pages %d", total, cut)
	}
	p.write("big.txt", strings.Repeat("a line of the big diff\n", 3<<20/23))
	o, served := ask(webproto.OpDiff, "api", "big.txt"), 0
	for {
		got, err := p.observe(o)
		if err != nil {
			t.Fatal(err)
		}
		d := got.(*webproto.DiffResult)
		served += len(decoded(t, d.DataBase64))
		if d.Complete {
			if !d.Truncated || served != maxDiff {
				t.Fatalf("big diff: served %d, truncated %v", served, d.Truncated)
			}
			break
		}
		o.Cursor = d.NextCursor
	}
	got, err := p.observe(ask(webproto.OpFile, "api", "exact"))
	if err != nil || got.(*webproto.FileResult).TotalBytes != maxFile {
		t.Fatal("a 1 MiB file", err)
	}
	p.unavailable(ask(webproto.OpFile, "api", "over"))
}

// A core.fsmonitor command in the member's own .git/config must never run in
// the viewer's scope: every git the commands start turns it off.
func TestRepoConfigFsmonitorNotRun(t *testing.T) {
	p := newRepo(t)
	p.write("dir/f", "v1\n")
	base := p.commit()
	p.write("dir/f", "v2\n")
	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n: > "+marker+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	p.git("config", "core.fsmonitor", hook)
	p.open(base, base)
	if got := p.diff(webproto.CompareWorktreeBase, "dir/f"); got == nil {
		t.Fatal("no diff")
	}
	if f := p.diff(webproto.CompareWorktreeBase, "").Files; f == nil || len(*f) == 0 {
		t.Fatal("no changes listed")
	}
	p.tree("dir")
	p.tree("")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("core.fsmonitor ran in the viewer's scope")
	}
}
