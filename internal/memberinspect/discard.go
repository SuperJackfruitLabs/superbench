package memberinspect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/freshtree"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

var (
	// ErrTooLarge refuses a capture whose bundles would pass the discard's budget.
	ErrTooLarge = errors.New("discarded changes exceed the retention bound")
	// ErrUnmerged refuses a member whose index has unmerged entries: its
	// staged state cannot be written as a tree, so it cannot be kept.
	ErrUnmerged = errors.New("member index has unmerged paths")
)

// MaxStatus bounds one member's status list, as the Fresh observation route does.
const MaxStatus = 1 << 20

const discardTimeout = 10 * time.Minute

// Captured is one member's retained discard state. Status is the raw
// `status --porcelain=v1 -z --untracked-files=all` list; Bytes is the size
// of the bundle written, zero when the member had nothing to discard.
type Captured struct {
	Status []byte
	Head   string
	Bytes  int64
}

// Capture keeps everything a reset of member to checkpoint would remove, as
// one Git bundle at bundle: a commit of the working tree (add -A, so ignored
// files are left out, as clean leaves them) whose parents are HEAD and a
// commit of the index, over the commits since checkpoint, like `git stash -u`.
// HEAD and the files are untouched; the index's content is restored from its
// own tree (its stat cache is rebuilt by the next status). staging is a
// private directory for the commits' quarantine. Nothing larger than budget
// is written: the bundle is refused with ErrTooLarge instead.
func (i Inspector) Capture(ctx context.Context, b *model.Bench, member model.WorkspaceMember, checkpoint, staging, bundle string, budget int64) (Captured, error) {
	var out Captured
	if !lowerID(checkpoint) || budget <= 0 {
		return out, errors.New("discard capture requires a checkpoint and a budget")
	}
	run := func(input []byte, limit int64, args ...string) (string, error) {
		raw, err := i.discardGit(ctx, b, member, checkpoint, input, limit, args...)
		return string(raw), err
	}
	status, err := run(nil, MaxStatus, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return out, err
	}
	head, err := run(nil, 4096, "rev-parse", "--verify", "HEAD^{commit}")
	out.Status, out.Head = []byte(status), strings.TrimSpace(head)
	if err != nil || !lowerID(out.Head) || len(out.Head) != len(checkpoint) {
		return out, errors.Join(errors.New("member HEAD is not a commit of the checkpoint's format"), err)
	}
	if status == "" && out.Head == checkpoint {
		return out, nil
	}
	index, err := run(nil, 4096, "write-tree")
	if index = strings.TrimSpace(index); err != nil || !lowerID(index) {
		return out, errors.Join(ErrUnmerged, err)
	}
	if _, err = run(nil, 64<<10, "add", "-A"); err == nil {
		var tree string
		tree, err = run(nil, 4096, "write-tree")
		if tree = strings.TrimSpace(tree); err == nil && !lowerID(tree) {
			err = errors.New("working tree did not write as a tree")
		}
		// The index gets its own content back whatever happened above.
		if _, restore := run(nil, 4096, "read-tree", index); restore != nil || err != nil {
			return out, errors.Join(err, restore)
		}
		var pack []byte
		if i.Tree != nil {
			// A Fresh checkout's objects are the payload's: carry exactly the new
			// ones across. A legacy checkout already writes into its mirror.
			revisions := index + "\n" + tree + "\n" + out.Head + "\n--not\n" + checkpoint + "\n"
			pack, err = i.discardGit(ctx, b, member, checkpoint, []byte(revisions), budget, "pack-objects", "--revs", "--stdout")
			if errors.Is(err, io.ErrShortBuffer) {
				return out, ErrTooLarge
			}
			if err != nil {
				return out, err
			}
		}
		out.Bytes, err = i.bundle(ctx, staging, member, checkpoint, out.Head, index, tree, pack, bundle, budget)
	}
	return out, err
}

// Reset returns member to checkpoint: reset --hard, then clean -fd, which
// leaves ignored files. The caller re-inspects the tree afterwards.
func (i Inspector) Reset(ctx context.Context, b *model.Bench, member model.WorkspaceMember, checkpoint string) error {
	if !lowerID(checkpoint) {
		return errors.New("discard reset requires a checkpoint commit")
	}
	if _, err := i.discardGit(ctx, b, member, checkpoint, nil, 64<<10, "reset", "--hard", checkpoint); err != nil {
		return err
	}
	_, err := i.discardGit(ctx, b, member, checkpoint, nil, 1<<20, "clean", "-fd")
	return err
}

// bundle writes the discard commits in a private quarantine that borrows the
// member's mirror objects, then bundles them over the checkpoint.
func (i Inspector) bundle(ctx context.Context, staging string, member model.WorkspaceMember, checkpoint, head, index, tree string, pack []byte, path string, budget int64) (int64, error) {
	dir, err := os.MkdirTemp(staging, "quarantine-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	mirror, err := filepath.Abs(member.Mirror)
	if err != nil {
		return 0, err
	}
	repo := filepath.Join(dir, "discard.git")
	q := func(input []byte, args ...string) (string, error) {
		// Global options may follow -C; they name the commits' fixed author.
		out, err := i.importGit(ctx, dir, repo, input, append([]string{"-c", "user.name=SuperBench", "-c", "user.email=discard@superbench.invalid"}, args...)...)
		return strings.TrimSpace(out), err
	}
	if _, err = i.importGit(ctx, dir, dir, nil, "init", "--bare", "--quiet", "--template=", "--object-format="+member.ObjectFormat, repo); err != nil {
		return 0, err
	}
	if err = os.WriteFile(filepath.Join(repo, "objects", "info", "alternates"), []byte(filepath.Join(mirror, "objects")+"\n"), 0600); err != nil {
		return 0, err
	}
	if pack != nil {
		if _, err = q(pack, "index-pack", "--strict", "--stdin"); err != nil {
			return 0, err
		}
	}
	staged, err := q(nil, "commit-tree", index, "-p", head, "-m", "superbench discard: index of "+member.Name)
	if err != nil {
		return 0, err
	}
	discarded, err := q(nil, "commit-tree", tree, "-p", head, "-p", staged, "-m", "superbench discard: working tree of "+member.Name)
	if err != nil {
		return 0, err
	}
	if _, err = q(nil, "update-ref", "refs/heads/discarded", discarded); err != nil {
		return 0, err
	}
	if _, err = q(nil, "bundle", "create", "--quiet", path, "refs/heads/discarded", "--not", checkpoint); err != nil {
		return 0, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if info.Size() > budget {
		return 0, ErrTooLarge
	}
	return info.Size(), nil
}

// discardGit runs one discard vector in member: through the payload
// helper's discard route for a Fresh tree, or directly in a legacy checkout,
// which the daemon owns, with no system or global configuration and no hooks.
func (i Inspector) discardGit(ctx context.Context, b *model.Bench, member model.WorkspaceMember, checkpoint string, input []byte, limit int64, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if i.Tree != nil {
		route, ok := i.Tree.(freshtree.Discarder)
		if !ok {
			return nil, freshtree.ErrUnavailable
		}
		return route.Discard(ctx, b, member.Name, checkpoint, args, input, uint64(limit))
	}
	if input != nil {
		return nil, errors.New("a legacy discard vector takes no input")
	}
	ctx, cancel := context.WithTimeout(ctx, discardTimeout)
	defer cancel()
	argv := append([]string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-C", member.Path}, args...)
	cmd := exec.CommandContext(ctx, "/usr/bin/git", argv...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1"}
	out, stderr := &limited{limit: limit}, &limited{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = out, stderr
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if err := gitcontrol.Run(ctx, cmd); err != nil {
		if out.over {
			return nil, io.ErrShortBuffer
		}
		return nil, fmt.Errorf("discard git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

type limited struct {
	bytes.Buffer
	limit int64
	over  bool
}

func (l *limited) Write(p []byte) (int, error) {
	if int64(l.Len())+int64(len(p)) > l.limit {
		l.over = true
		return 0, io.ErrShortBuffer
	}
	return l.Buffer.Write(p)
}

func lowerID(s string) bool { return model.ValidCommit(s) && s == strings.ToLower(s) }
