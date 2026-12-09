package payloadfetch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/freshtree"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/repository"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/setup"
)

// Planner decides a Fresh member's store use before its stage, outside every
// state transaction: a fetch can take minutes. A legacy member gets the zero
// Use, which changes nothing. Read and Fetch default to the daemon's mirror
// reader and the installed helper.
type Planner struct {
	Data, State string
	Fresh       freshtree.Selector
	Read        func(ctx context.Context, mirror, commit string, names []string) (map[string][]byte, error)
	Fetch       Fetcher
}

// StoreFunc decides one member's store use (Planner.Use).
type StoreFunc func(context.Context, *model.Bench, model.WorkspaceMember, *setup.Config) Use

// For runs f for the member's current record, between the member's state
// transactions, never inside one: a fetch can take minutes. A nil f, or a
// record that cannot be read, is the zero Use; the stage's own checks follow.
func (f StoreFunc) For(ctx context.Context, current func(string) (*model.Bench, error), key string, member model.WorkspaceMember, c *setup.Config) Use {
	if f == nil {
		return Use{}
	}
	b, err := current(key)
	if err != nil {
		return Use{}
	}
	return f(ctx, b, member, c)
}

// ErrMirror is a member whose mirror or commit is not the daemon's own.
var ErrMirror = errors.New("the member's mirror is not the daemon's registered mirror")

func (p Planner) Use(ctx context.Context, b *model.Bench, member model.WorkspaceMember, c *setup.Config) Use {
	if b == nil || b.Path != filepath.Join(p.Data, "benches", b.Key) {
		return Use{}
	}
	if fresh, err := freshtree.Selected(p.Fresh, p.State, b); err != nil || !fresh {
		return Use{}
	}
	bench, err := freshtree.Manifests(ctx, p.Fresh, p.State, b, member)
	if err != nil {
		return Use{} // the stage's own launch checks refuse or proceed as before
	}
	root := payloadstore.Root(p.Data)
	info, err := os.Lstat(root)
	in := Member{Data: p.Data, Hooks: c != nil && c.Hooks(), Modes: *freshtree.Caches(c), Bench: bench, Present: root != "" && err == nil && info.IsDir()}
	read, fetch := p.Read, p.Fetch
	if read == nil {
		read = MirrorFiles
	}
	if fetch == nil {
		fetch = Fetch
	}
	// Committed content from the daemon's own mirror only, never the bench.
	return Decide(ctx, in, func(ctx context.Context, names []string) (map[string][]byte, error) {
		if member.Mirror != repository.Path(p.Data, member.Repository) || !model.ValidCommit(member.Source) {
			return nil, ErrMirror
		}
		return read(ctx, member.Mirror, member.Source, names)
	}, fetch)
}

type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > l.max {
		return 0, errors.New("mirror output exceeds its bound")
	}
	return l.Buffer.Write(p)
}

// MirrorFiles reads named top-level files of a commit from a bare mirror the
// daemon owns, through its own Git control. Only regular files count; a
// symlink, submodule or directory under such a name is an error.
func MirrorFiles(ctx context.Context, mirror, commit string, names []string) (map[string][]byte, error) {
	if !model.ValidCommit(commit) || !filepath.IsAbs(mirror) {
		return nil, ErrMirror
	}
	listing := &limited{max: 64 << 10}
	cmd := gitcontrol.Command(ctx, mirror, append([]string{"ls-tree", "-z", "--full-tree", commit, "--"}, names...)...)
	cmd.Stdout = listing
	if err := gitcontrol.Run(ctx, cmd); err != nil {
		return nil, err
	}
	found := map[string][]byte{}
	for _, entry := range strings.Split(strings.TrimSuffix(listing.String(), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || fields[1] != "blob" || fields[0] != "100644" && fields[0] != "100755" {
			return nil, errors.New("a dependency file in the commit is not a regular file: " + name)
		}
		blob := &limited{max: payloadstore.MaxLockfile}
		show := gitcontrol.Command(ctx, mirror, "cat-file", "blob", fields[2])
		show.Stdout = blob
		if err := gitcontrol.Run(ctx, show); err != nil {
			return nil, err
		}
		found[name] = blob.Bytes()
	}
	return found, nil
}
