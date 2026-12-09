//go:build linux && serviceidentityfixture

package remoteaccessit

// Opt-in root fixture: discard on a Fresh workspace through the real
// installed helper. The daemon uid stages a Fresh workspace (root builds its
// payload layout, as bootstrap does), initializes it, acquires it, and after
// the payload's work discards it with workspacediscard's own route
// (payloadgit.Discard through freshtree's installed tree), then checkpoints
// and releases. Root checks the tree and restores the retained bundle.
import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/freshtree"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadexec"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/serviceidentity"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacediscard"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspaceprep"
)

const (
	discardDaemonMode = "SUPERBENCH_DISCARD_FIXTURE_DAEMON"
	discardKey        = "discard"
)

// discardMessage is one line each way between the daemon and root: the
// daemon asks (Op) and root answers (Error empty on success).
type discardMessage struct {
	Op, Error                        string
	State, Data, Scopes, Origin      string // the daemon's configuration
	ID, Root, Mirror, Branch, Source string // a layout request
	Head, Checkpoint, Retained       string // the work's HEAD; the discard's result
	Digest                           string
	Paths                            int
}

func discardGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitcontrol.Command(ctx, dir, args...)
	cmd.Env = gitcontrol.Environment(os.Environ())
	raw, err := cmd.Output()
	return strings.TrimSpace(string(raw)), err
}

type discardBackend struct{}

func (discardBackend) Create(string, string) (execution.Identity, error) {
	return execution.Identity{HostID: "fixture-host", BootID: "fixture-boot"}, nil
}
func (discardBackend) Start(*exec.Cmd, *execution.Execution) error {
	return errors.New("no execution expected")
}
func (discardBackend) Fence(*execution.Execution) error { return nil }
func (discardBackend) Empty(*execution.Execution) error { return nil }

// discardDaemon is benchd's side, as the daemon uid. It talks to root on
// stdin/stdout and stops at the first failure, reporting it.
func discardDaemon() int {
	syscall.Umask(0o077)
	in := bufio.NewReader(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	ask := func(m discardMessage) (discardMessage, error) {
		if err := out.Encode(m); err != nil {
			return m, err
		}
		line, err := in.ReadBytes('\n')
		var reply discardMessage
		if err == nil {
			err = json.Unmarshal(line, &reply)
		}
		if err == nil && reply.Error != "" {
			err = errors.New(reply.Error)
		}
		return reply, err
	}
	fail := func(step string, err error) int {
		_ = out.Encode(discardMessage{Op: "failed", Error: step + ": " + err.Error()})
		return 1
	}
	line, err := in.ReadBytes('\n')
	var c discardMessage
	if err != nil || json.Unmarshal(line, &c) != nil {
		return fail("configuration", errors.New("none"))
	}
	ctx := context.Background()
	within := fixtureWithin(c.State)
	freshQuota := func(b *model.Bench) error {
		if b.ProjectID != 10000 || b.QuotaBytes != 1<<30 || b.QuotaInodes != 1000 {
			return errors.New("another allocation")
		}
		return nil
	}
	prep := workspaceprep.Manager{State: c.State, Data: c.Data, CgroupRoot: c.Scopes, Backend: discardBackend{},
		Update: func(change func(benchstate.Database, *sql.Tx) error) error {
			return within(func(u workspace.Update) error { return u(change) })
		},
		Read: func(fn func(benchstate.Database) error) error {
			return statestore.Read(c.State, func(db *sql.DB) error {
				rows, err := benchstate.Load(db)
				if err != nil {
					return err
				}
				return fn(rows)
			})
		},
		Gate: func(_ string, fn func() error) error { return fn() }, Git: discardGit, Admit: func() error { return nil },
		Quota: func(*model.Bench) error { return errors.New("a Fresh allocation is never applied") }, FreshQuota: freshQuota,
		ReserveLog: func(benchstate.Database) (uint64, error) { return 4096, nil },
		Seal:       func(string, *output.Capture, *int, bool) error { return errors.New("no execution expected") }}
	l := workspace.Lifecycle{State: c.State, Data: c.Data, Git: discardGit, Within: within, Prepared: prep.Prepared,
		Released: workspaceprep.ReleaseHistory, Admit: func() error { return nil },
		Allocate: func(*model.Bench) error { return errors.New("a Fresh allocation is never applied") }, FreshQuota: freshQuota,
		Stopped: func(*model.Bench) error { return nil }}

	// Stage: root builds the payload layout, as bootstrap does, and registers it.
	m := workspace.Manager{State: c.State, Data: c.Data, Git: discardGit, Within: within, Admit: func() error { return nil },
		Allocate: func(*model.Bench) error { return errors.New("fresh staging never allocates through the legacy worker") }}
	m.Fresh = func(_ context.Context, b *model.Bench) error {
		member := b.Workspace.Members[0]
		if _, err := ask(discardMessage{Op: "layout", ID: b.Workspace.ID, Root: b.Path, Mirror: member.Mirror, Branch: member.Branch, Source: member.Source}); err != nil {
			return err
		}
		b.ProjectID, b.QuotaBytes, b.QuotaInodes = 10000, 1<<30, 1000
		return nil
	}
	staged, err := m.Stage(ctx, "create-discard", workspace.Spec{Key: discardKey, CheckpointRepository: "api", Repositories: []workspace.Repository{{Name: "api", Repository: c.Origin}}})
	if err != nil {
		return fail("stage", err)
	}
	if _, err = prep.PrepareAcquired(ctx, staged, "", false); err != nil {
		return fail("prepare", err)
	}
	if _, err = l.FinishInitialization(ctx, discardKey, staged.Lease.Token); err != nil {
		return fail("initialize", err)
	}
	held, err := l.Acquire(ctx, discardKey, "writer")
	if err != nil {
		return fail("acquire", err)
	}
	if held, err = prep.PrepareAcquired(ctx, held, "", false); err != nil {
		return fail("prepare held", err)
	}
	checkpoint := held.Workspace.Checkpoint.Members[0].Commit
	work, err := ask(discardMessage{Op: "work", Checkpoint: checkpoint})
	if err != nil {
		return fail("work", err)
	}

	// Through the real route, every other vector is refused before the helper.
	tree, err := freshtree.Select(c.State, held)
	if err != nil {
		return fail("select", err)
	}
	route, ok := tree.(freshtree.Discarder)
	if !ok {
		return fail("select", errors.New("the installed tree has no discard route"))
	}
	before, err := ask(discardMessage{Op: "digest"})
	if err != nil {
		return fail("digest", err)
	}
	for _, args := range [][]string{{"reset", "--hard", "HEAD"}, {"reset", "--hard", work.Head}, {"clean", "-fdx"}, {"clean", "-ffd"},
		{"checkout", "--", "."}, {"stash", "push", "-u"}, {"read-tree", "-u", "--reset", checkpoint}, {"commit", "-am", "x"}, {"status", "--porcelain"}} {
		if _, err := route.Discard(ctx, held, "api", checkpoint, args, nil, 1<<20); !errors.Is(err, gitpolicy.ErrPolicy) {
			return fail("vector "+strings.Join(args, " "), fmt.Errorf("not refused by policy: %v", err))
		}
	}
	if _, err := route.Discard(ctx, held, "api", checkpoint, []string{"pack-objects", "--revs", "--stdout"}, []byte("--all\n--not\n"+checkpoint+"\n"), 1<<20); !errors.Is(err, gitpolicy.ErrPolicy) {
		return fail("pack input", fmt.Errorf("not refused by policy: %v", err))
	}
	if after, err := ask(discardMessage{Op: "digest"}); err != nil || after.Digest != before.Digest {
		return fail("refused vectors", fmt.Errorf("changed the tree: %v", err))
	}
	if _, err := ask(discardMessage{Op: "refused"}); err != nil {
		return fail("refused", err)
	}

	// Discard, then checkpoint and release as usual.
	result, err := workspacediscard.Manager{Lifecycle: l}.Discard(ctx, workspacediscard.Request{Key: discardKey, Token: held.Lease.Token, RequestID: "discard-1", UID: uint32(os.Getuid())})
	if err != nil {
		return fail("discard", err)
	}
	if _, err = l.Checkpoint(ctx, discardKey, held.Lease.Token); err != nil {
		return fail("checkpoint after discard", err)
	}
	if _, err = l.Release(ctx, discardKey, held.Lease.Token); err != nil {
		return fail("release after discard", err)
	}
	_, err = ask(discardMessage{Op: "result", Checkpoint: checkpoint, Head: work.Head, Retained: result.Retained, Paths: result.Members[0].Paths})
	if err != nil {
		return fail("result", err)
	}
	return 0
}

// fixtureWithin is benchd's state transaction for a fixture daemon: each
// change is validated as a transition and written back.
func fixtureWithin(state string) func(func(workspace.Update) error) error {
	return func(fn func(workspace.Update) error) error {
		return statestore.Within(state, nil, func(s *statestore.Session) error {
			return fn(func(change workspace.Change) error {
				return s.Update(func(tx *sql.Tx) error {
					if err := benchstate.Migrate(tx, state, func(*model.Bench) error { return nil }); err != nil {
						return err
					}
					rows, err := benchstate.Load(tx)
					if err != nil {
						return err
					}
					before := benchstate.Capture(rows)
					if err = change(rows, tx); err != nil {
						return err
					}
					if err = benchstate.Validate(rows); err != nil {
						return err
					}
					if err = benchstate.ValidateTransition(before, rows); err != nil {
						return err
					}
					for k, b := range rows {
						raw, err := json.Marshal(b)
						if err != nil {
							return err
						}
						if _, err = tx.Exec("INSERT INTO benches VALUES (?,?) ON CONFLICT(key) DO UPDATE SET record=excluded.record", k, string(raw)); err != nil {
							return err
						}
					}
					return nil
				})
			})
		})
	}
}

// runAs runs one command as uid:gid in dir with a fixed environment.
func runAs(t *testing.T, uid, gid uint32, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "LANG=C.UTF-8",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	if uid != 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func chownTree(t *testing.T, dir string, uid, gid uint32) {
	t.Helper()
	must(t, filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, int(uid), int(gid))
	}))
}

func TestInstalledDiscard(t *testing.T) {
	f, base, _ := installedWorld(t)
	p := f.p
	daemon, payload := [2]uint32{p.DaemonUID, p.DaemonGID}, [2]uint32{p.PayloadUID, p.PayloadGID}
	// Storage leaves the data root and benches traversable (root-owned,
	// 0755); the payload's Git follows its gitfile's absolute admin path.
	for _, dir := range []string{p.DataRoot, filepath.Join(p.DataRoot, "benches")} {
		must(t, os.Chmod(dir, 0755))
	}
	root := filepath.Join(p.DataRoot, "benches", discardKey)
	checkout, admin := filepath.Join(root, "api"), filepath.Join(root, ".superbench-git", "api")
	rootGit := func(dir string, args ...string) string {
		// Root never takes the index's optional lock: it must not rewrite payload files.
		return runAs(t, 0, 0, dir, append([]string{"/usr/bin/git", "--no-optional-locks", "-c", "safe.directory=*"}, args...)...)
	}
	payloadGit := func(args ...string) string {
		return runAs(t, payload[0], payload[1], checkout, append([]string{"/usr/bin/git"}, args...)...)
	}

	// The registered origin, a bare repository the daemon owns.
	seed := filepath.Join(base, "seed")
	must(t, os.Mkdir(seed, 0755))
	rootGit(seed, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(seed, "f"), []byte("member file\n"), 0644))
	rootGit(seed, "add", "f")
	rootGit(seed, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "-q", "-m", "seed")
	origin := filepath.Join(base, "origin.git")
	rootGit(base, "clone", "-q", "--bare", seed, origin)
	chownTree(t, origin, daemon[0], daemon[1])

	group := execution.Execution{Root: p.CgroupRoot, ID: randomHex(t)}
	must(t, os.Mkdir(filepath.Join(group.Root, group.ID), 0755))
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(group.Root, group.ID)); err != nil {
			t.Errorf("discard daemon cgroup: %v", err)
		}
	})
	stderr := &lockedBuffer{}
	cmd := exec.Command("/proc/self/exe")
	cmd.Dir, cmd.Env, cmd.Stderr = "/", []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", discardDaemonMode + "=1"}, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: daemon[0], Gid: daemon[1], Groups: []uint32{}}, Setpgid: true}
	in, err := cmd.StdinPipe()
	must(t, err)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	must(t, execution.Host{}.Start(cmd, &group))
	done := make(chan error, 1)
	t.Cleanup(func() {
		_ = in.Close()
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("discard daemon exit: %v", err)
			}
		case <-time.After(30 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			t.Errorf("discard daemon did not stop")
		}
		t.Logf("discard daemon log:\n%s", stderr.String())
	})
	requests := json.NewDecoder(stdout)
	reply := func(m discardMessage) {
		raw, err := json.Marshal(m)
		must(t, err)
		_, err = in.Write(append(raw, '\n'))
		must(t, err)
	}
	reply(discardMessage{State: p.StateRoot, Data: p.DataRoot, Scopes: p.CgroupRoot, Origin: origin})
	digest := func() string {
		head := rootGit(checkout, "rev-parse", "HEAD")
		return head + "\n" + rootGit(checkout, "status", "--porcelain=v1", "--untracked-files=all", "--ignored") + "\n" + f.digestOf(root)
	}
	var result discardMessage
	for result.Op == "" {
		var m discardMessage
		if err := requests.Decode(&m); err != nil {
			t.Fatalf("discard daemon stopped: %v\n%s", err, stderr.String())
		}
		switch m.Op {
		case "failed":
			t.Fatalf("discard daemon: %s\n%s", m.Error, stderr.String())
		case "layout":
			// As bootstrap leaves a Fresh member: payload-owned, an independent
			// Git admin, the registered remote and the task branch.
			for _, name := range []string{"", ".superbench-git", ".superbench-runtime", ".superbench-runtime/.root", ".superbench-runtime/.root/home", ".superbench-runtime/.root/tmp", ".superbench-runtime/api", ".superbench-runtime/api/home", ".superbench-runtime/api/tmp"} {
				mkdir(t, filepath.Join(m.Root, name), payload[0], payload[1], 0700)
			}
			rootGit(m.Root, "clone", "-q", "--template=", "--no-local", "--no-hardlinks", "--no-checkout", "--separate-git-dir", admin, "--", m.Mirror, checkout)
			rootGit(checkout, "config", "--local", "remote.origin.url", origin)
			rootGit(checkout, "checkout", "-q", "--no-guess", "-b", m.Branch, m.Source, "--")
			chownTree(t, m.Root, payload[0], payload[1])
			for _, dir := range []string{checkout, admin} {
				must(t, os.Chmod(dir, 0700))
			}
			registry, err := serviceidentity.ForPolicy(p)
			must(t, err)
			l := payloadexec.Layout{Version: payloadexec.LayoutVersion, Key: discardKey, ID: m.ID, PolicyDigest: registry.PolicySHA256, Root: node(t, m.Root),
				RootHome: node(t, filepath.Join(m.Root, ".superbench-runtime/.root/home")), RootTemp: node(t, filepath.Join(m.Root, ".superbench-runtime/.root/tmp")),
				Members: []payloadexec.LayoutMember{{Name: "api", Checkout: node(t, checkout), Admin: node(t, admin), Home: node(t, filepath.Join(m.Root, ".superbench-runtime/api/home")), Temp: node(t, filepath.Join(m.Root, ".superbench-runtime/api/tmp"))}}}
			raw, err := l.Bytes(p)
			must(t, err)
			write(t, filepath.Join(p.StateRoot, "payload-layouts", discardKey+".json"), raw, daemon[0], daemon[1], 0600)
			reply(discardMessage{})
		case "work":
			// The payload's work: a commit after the checkpoint, a change, a
			// staged file, untracked files, and an ignored one.
			must(t, os.MkdirAll(filepath.Join(admin, "info"), 0700))
			write(t, filepath.Join(admin, "info", "exclude"), []byte("*.log\n"), payload[0], payload[1], 0600)
			must(t, os.Lchown(filepath.Join(admin, "info"), int(payload[0]), int(payload[1])))
			write(t, filepath.Join(checkout, "after.txt"), []byte("committed after the checkpoint\n"), payload[0], payload[1], 0644)
			payloadGit("add", "after.txt")
			payloadGit("commit", "-q", "-m", "after the checkpoint")
			write(t, filepath.Join(checkout, "f"), []byte("member file\nchanged\n"), payload[0], payload[1], 0644)
			write(t, filepath.Join(checkout, "staged.txt"), []byte("staged only\n"), payload[0], payload[1], 0644)
			payloadGit("add", "staged.txt")
			write(t, filepath.Join(checkout, "untracked.txt"), []byte("untracked\n"), payload[0], payload[1], 0644)
			mkdir(t, filepath.Join(checkout, "new"), payload[0], payload[1], 0755)
			write(t, filepath.Join(checkout, "new", "deep.bin"), []byte("\x00\x01binary\xff"), payload[0], payload[1], 0644)
			write(t, filepath.Join(checkout, "run.log"), []byte("ignored output\n"), payload[0], payload[1], 0644)
			reply(discardMessage{Head: rootGit(checkout, "rev-parse", "HEAD")})
		case "digest":
			reply(discardMessage{Digest: digest()})
		case "refused":
			t.Log("DISCARD_ROUTE_REFUSES_OTHER_VECTORS")
			reply(discardMessage{})
		case "result":
			result = m
			reply(discardMessage{})
		default:
			t.Fatalf("unknown daemon request %q", m.Op)
		}
	}

	// The tree is the checkpoint, clean; the ignored file stays.
	if rootGit(checkout, "status", "--porcelain", "--untracked-files=all") != "" || rootGit(checkout, "rev-parse", "HEAD") != result.Checkpoint {
		t.Fatalf("the member is not at its checkpoint after discard")
	}
	if raw, err := os.ReadFile(filepath.Join(checkout, "run.log")); err != nil || string(raw) != "ignored output\n" || result.Paths != 4 {
		t.Fatalf("ignored file %q %v; paths %d", raw, err, result.Paths)
	}
	t.Log("DISCARD_FRESH_INSTALLED_HELPER_TREE_AT_CHECKPOINT")
	t.Log("DISCARD_FRESH_CHECKPOINT_AND_RELEASE_AFTER")

	// The retained bundle restores the exact discarded state.
	if info, err := os.Lstat(result.Retained); err != nil || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != daemon[0] {
		t.Fatalf("retained discard %v", err)
	}
	scratch := filepath.Join(base, "restore")
	rootGit(base, "clone", "-q", origin, scratch)
	rootGit(scratch, "fetch", "-q", filepath.Join(result.Retained, "api.bundle"), "refs/heads/discarded:refs/heads/restored")
	rootGit(scratch, "checkout", "-q", "restored")
	for name, want := range map[string]string{"f": "member file\nchanged\n", "staged.txt": "staged only\n", "untracked.txt": "untracked\n", "new/deep.bin": "\x00\x01binary\xff", "after.txt": "committed after the checkpoint\n"} {
		if raw, err := os.ReadFile(filepath.Join(scratch, name)); err != nil || string(raw) != want {
			t.Fatalf("restored %s = %q %v", name, raw, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(scratch, "run.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an ignored file was kept as discarded work")
	}
	if rootGit(scratch, "rev-parse", "restored^1") != result.Head || rootGit(scratch, "show", "restored^2:staged.txt") != "staged only" {
		t.Fatal("the restored commit does not carry the discarded HEAD and index")
	}
	t.Log("DISCARD_FRESH_BUNDLE_RESTORES_EXACT_STATE")
}

// digestOf is digest for another tree than the fixture's bench.
func (f *watcherFixture) digestOf(dir string) string {
	saved := f.bench
	defer func() { f.bench = saved }()
	f.bench = dir
	return f.digest()
}
