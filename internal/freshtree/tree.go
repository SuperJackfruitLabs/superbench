// Package freshtree is the daemon's only route into a Fresh workspace's
// payload-private member tree. The daemon never opens those files itself:
// the fixed payload helper observes them, or runs Git or a held stage in them,
// as the payload account. A legacy workspace selects no tree and is unchanged.
package freshtree

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadcache"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/registeredinspection"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/setup"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/stageexec"
)

// ErrUnavailable refuses a daemon operation that would need to read or change
// a payload-private tree and has no payload-side route yet. It touches nothing.
var ErrUnavailable = errors.New("fresh workspace tree is private to the payload account; this operation has no payload-side route")

// MaxExport bounds one member's exported checkpoint bundle held in memory.
const MaxExport = 64 << 20

// ErrExportCap refuses a checkpoint whose new objects for one member exceed
// MaxExport. Retrying cannot succeed; the work must be split or made smaller.
var ErrExportCap = errors.New("fresh checkpoint export exceeds the 64 MiB per-member bundle cap")

// Tree routes every access to one Fresh workspace's members through the
// payload helper. Each call names a registered member of b; none takes a path.
type Tree interface {
	// Root proves the registered physical layout. Clean also refuses any
	// aggregate-root entry outside it.
	Root(ctx context.Context, b *model.Bench, clean bool) error
	// Git runs one fixed read-only observation in a member checkout.
	Git(ctx context.Context, b *model.Bench, member string, args ...string) (string, error)
	// Inputs returns the member's fixed preparation inputs as the helper read them.
	Inputs(ctx context.Context, b *model.Bench, member string) (registeredinspection.Inputs, error)
	// Transport launches b's held starting execution in a member, or in the
	// aggregate root for an empty member, through the payload helper. Caches,
	// when set, is the typed selection the helper derives cache variables from.
	Transport(b *model.Bench, member string, caches *payloadcache.Modes) (stageexec.PrepareTransport, error)
	// Export returns a Git bundle of the member's HEAD without the excluded
	// commits, bounded by MaxExport. It requires b's held owner.
	Export(ctx context.Context, b *model.Bench, member string, exclude []string) ([]byte, error)
}

// Discarder is a Fresh tree's discard route: the fixed capture and reset
// vectors of payloadgit.Discard in one member, bound to that member's
// checkpoint commit, accepted under a lease fenced by stop or stop_admin.
// Output past limit fails with io.ErrShortBuffer.
type Discarder interface {
	Discard(ctx context.Context, b *model.Bench, member, checkpoint string, args []string, input []byte, limit uint64) ([]byte, error)
}

// Selector chooses the tree for a workspace record; nil uses Select.
type Selector func(*model.Bench) (Tree, error)

// Resolve applies s, or Select with state when s is nil. A nil Tree is legacy.
func Resolve(s Selector, state string, b *model.Bench) (Tree, error) {
	if s == nil {
		return Select(state, b)
	}
	return s(b)
}

// Select decides from the workspace's own registration in daemon state, never
// from ownership: a registration selects the helper route and fails closed
// when that route is unavailable. Only a workspace with no registration, or a
// caller with no state root, takes the unchanged legacy path.
func Select(state string, b *model.Bench) (Tree, error) {
	registered, err := Registered(state, b)
	if err != nil || !registered {
		return nil, err
	}
	tree, err := installed(b)
	if err != nil || tree == nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	return tree, nil
}

// MaxRegistration bounds the registration read; it is a payload layout record.
const MaxRegistration = 256 << 10

// Registered reports whether the daemon-owned payload layout registry holds
// b's layout. A registration under b's key for another workspace refuses.
func Registered(state string, b *model.Bench) (bool, error) {
	if state == "" || b == nil || b.Workspace == nil {
		return false, nil
	}
	path := filepath.Join(state, "payload-layouts", b.Key+".json")
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, errors.Join(ErrUnavailable, err)
	}
	if !info.Mode().IsRegular() || info.Size() > MaxRegistration {
		return true, ErrUnavailable
	}
	raw, err := os.ReadFile(path)
	var named struct{ Key, ID string }
	if err != nil || json.Unmarshal(raw, &named) != nil || named.Key != b.Key || named.ID != b.Workspace.ID {
		return true, errors.Join(ErrUnavailable, errors.New("payload layout registration does not name this workspace"), err)
	}
	return true, nil
}

// Admin is the member's registered independent Git directory.
func Admin(b *model.Bench, member string) string {
	return filepath.Join(b.Path, ".superbench-git", member)
}

// Config parses observed inputs exactly as prepinput.Read parses a checkout,
// with the same preparation digest.
func Config(in registeredinspection.Inputs) (*setup.Config, string, error) {
	if err := in.Validate(); err != nil {
		return nil, "", err
	}
	var c *setup.Config
	configDigest := ""
	if in.Config.Present {
		parsed, err := setup.Parse(in.Config.Data)
		if err != nil {
			return nil, "", err
		}
		c, configDigest = parsed, parsed.Digest
	}
	digest, err := in.PreparationDigest(configDigest)
	if err != nil {
		return nil, "", err
	}
	return c, digest, nil
}

// Frozen selects lockfile-driven setup for a Fresh member from the lockfiles
// the helper observed: the legacy command, with the member's own caches. No
// lockfile is setup.ErrNoLockfile, as before.
func Frozen(in registeredinspection.Inputs, paths cachepolicy.Paths, offline bool) ([]string, error) {
	return setup.FrozenCommandFrom(func(lock string) (bool, error) {
		for _, f := range in.Manifests {
			if f.Name == lock {
				return f.Present, nil
			}
		}
		return false, nil
	}, paths, offline)
}

// FrozenFromStore is Frozen for a lockfile the shared store holds: pnpm and
// npm install offline from the store, which the payload can read but not
// write. pnpm copies (or clones) packages out of it, and npm's logs go to the
// member's own cache. Lockfile selection and its refusals are Frozen's.
func FrozenFromStore(in registeredinspection.Inputs, paths cachepolicy.Paths, store string) ([]string, error) {
	pnpm, npm := payloadstore.Path(store, payloadstore.Pnpm), payloadstore.Path(store, payloadstore.Npm)
	if pnpm == "" || !filepath.IsAbs(paths.Npm) {
		return nil, ErrUnavailable
	}
	args, err := Frozen(in, cachepolicy.Paths{Pnpm: pnpm, Npm: npm}, true)
	if err != nil {
		return nil, err
	}
	if args[0] == "pnpm" {
		return []string{"pnpm", "install", "--frozen-lockfile", "--offline", "--store-dir", pnpm, "--package-import-method", "clone-or-copy"}, nil
	}
	return []string{"npm", "ci", "--offline", "--cache", npm, "--no-audit", "--no-fund", "--no-update-notifier", "--logs-dir", filepath.Join(paths.Npm, "_logs")}, nil
}

// Caches is a Fresh member's cache selection as the typed modes the helper
// carries. Every selection is the bench's own until the shared store exists.
func Caches(c *setup.Config) *payloadcache.Modes {
	m := payloadcache.FromSettings(c.CacheSettings())
	return &m
}

// CachePaths are the member's cache locations, as the helper derives them from
// the registered home it verifies: inside the bench, outside every checkout.
func CachePaths(b *model.Bench, member string, c *setup.Config) (cachepolicy.Paths, error) {
	if b == nil {
		return cachepolicy.Paths{}, ErrUnavailable
	}
	data := filepath.Dir(filepath.Dir(b.Path))
	if b.Path != filepath.Join(data, "benches", b.Key) {
		return cachepolicy.Paths{}, ErrUnavailable
	}
	return payloadcache.Paths(data, payloadcache.Selection{Key: b.Key, Member: member, Root: member == ""}, *Caches(c))
}

// Environment is the daemon-supplied environment of a Fresh stage: none. The
// helper builds the payload's own fixed environment and home, and derives the
// cache variables from the returned typed modes. A selection error passes
// through.
func Environment(c *setup.Config, selection error) (*payloadcache.Modes, error) {
	if selection != nil {
		return nil, selection
	}
	return Caches(c), nil
}
