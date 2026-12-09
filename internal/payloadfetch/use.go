// Package payloadfetch is the daemon's side of the shared package store for
// Fresh workspaces: before a member's setup stage it reads the member's
// committed lockfile from the daemon's own mirror, asks the payload helper to
// fill the store as the store's account, and decides, per manager, whether the
// stage reads the store or falls back to the bench's own cache. It never reads
// a bench's tree; the helper's observation of it arrives as digests only.
package payloadfetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadcache"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
)

// Use is one member stage's decision. Store is the data root whose store the
// lockfile install reads, or empty for the bench's own cache. GoOwn keeps Go
// on the bench's own module cache for this stage after its fetch failed.
// Lines say, per manager, which path the stage takes and why; they open the
// stage's log.
type Use struct {
	Store string
	GoOwn bool
	Lines []string
}

// Caches applies the decision to the stage's typed modes: Go falls back to
// the bench's own cache when its fetch failed. Nothing else changes.
func (u Use) Caches(m *payloadcache.Modes) *payloadcache.Modes {
	if m == nil || !u.GoOwn {
		return m
	}
	own := *m
	own.Go = false
	return &own
}

// Open writes the decision's lines at the head of the stage's log.
func (u Use) Open(open func() (*output.Capture, error)) func() (*output.Capture, error) {
	return func() (*output.Capture, error) {
		c, err := open()
		if err == nil && len(u.Lines) != 0 {
			// Best effort: the capture's own pump bounds and records it.
			_, _ = io.WriteString(c.Writer, strings.Join(u.Lines, "\n")+"\n")
		}
		return c, err
	}
}

// Member is what the decision needs: never a path into the bench.
type Member struct {
	Data    string
	Hooks   bool               // the member's setup is its own hooks, not a lockfile install
	Modes   payloadcache.Modes // its [caches] selection
	Bench   map[string]string  // SHA-256 of each dependency file the helper saw in the bench
	Present bool               // the host has a payload store
}

// Reader returns the named files present in the member's commit, read from
// the daemon's own mirror.
type Reader func(ctx context.Context, names []string) (map[string][]byte, error)

// Fetcher fills the store for one manager's committed files.
type Fetcher func(ctx context.Context, m payloadstore.Manager, files []payloadstore.File) (payloadstore.Result, error)

func line(m payloadstore.Manager, shared bool, why string) string {
	if shared {
		return "superbench: caches: " + string(m) + ": the host's shared package store (" + why + ")"
	}
	return "superbench: caches: " + string(m) + ": this bench's own cache, online (" + why + ")"
}

func enabled(modes payloadcache.Modes, m payloadstore.Manager) bool {
	switch m {
	case payloadstore.Pnpm:
		return modes.Pnpm
	case payloadstore.Npm:
		return modes.Npm
	}
	return modes.Go
}

// short keeps a reason to one bounded line.
func short(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	if len(text) > 240 {
		text = text[:240] + "..."
	}
	return text
}

// Decide is the decision. A lockfile install uses the store only when the
// [caches] setting allows it, the host has the store, the bench's lockfile and
// package.json are exactly the commit's, the store's policy takes them and the
// fetch succeeded (or the store already held them). Go modules are fetched for
// any member with a committed go.sum. Every other case is the bench's own
// cache, online, and says why.
func Decide(ctx context.Context, in Member, read Reader, fetch Fetcher) Use {
	var use Use
	var lock payloadstore.Manager
	_, pnpm := in.Bench["pnpm-lock.yaml"]
	_, npm := in.Bench["package-lock.json"]
	if !in.Hooks && pnpm != npm {
		lock = payloadstore.Npm
		if pnpm {
			lock = payloadstore.Pnpm
		}
	}
	names := []string{"go.mod", "go.sum"}
	if lock != "" {
		if !enabled(in.Modes, lock) {
			use.Lines = append(use.Lines, line(lock, false, "[caches] "+string(lock)+" = false"))
			lock = ""
		} else if !in.Present {
			use.Lines = append(use.Lines, line(lock, false, "this host has no shared package store"))
			lock = ""
		} else {
			names = append([]string{lockfile(lock), "package.json"}, names...)
		}
	}
	if lock == "" && (!in.Modes.Go || !in.Present) {
		return use
	}
	committed, err := read(ctx, names)
	if err != nil {
		if lock != "" {
			use.Lines = append(use.Lines, line(lock, false, "the member's commit could not be read from its mirror: "+short(err)))
		}
		return use
	}
	from := func(name string) ([]byte, bool, error) {
		raw, ok := committed[name]
		return raw, ok, nil
	}
	fill := func(m payloadstore.Manager) (string, error) {
		files, err := payloadstore.Files(m, from)
		if err != nil {
			return "", err
		}
		result, err := fetch(ctx, m, files)
		if err != nil {
			return "", errors.New("the store's fetch failed: " + short(err))
		}
		if result.Fetched {
			return "fetched for this lockfile, offline", nil
		}
		return "already in the store, offline", nil
	}
	if lock != "" {
		if name := differs(in.Bench, committed, lockfile(lock), "package.json"); name != "" {
			use.Lines = append(use.Lines, line(lock, false, "the bench's "+name+" differs from the member's commit"))
		} else if why, err := fill(lock); err != nil {
			use.Lines = append(use.Lines, line(lock, false, short(err)))
		} else {
			use.Store = in.Data
			use.Lines = append(use.Lines, line(lock, true, why))
		}
	}
	if in.Modes.Go && in.Present {
		if why, err := fill(payloadstore.Go); errors.Is(err, payloadstore.ErrAbsent) {
			// No committed go.sum: nothing to fetch, nothing to say.
		} else if err != nil {
			use.GoOwn = true
			use.Lines = append(use.Lines, line(payloadstore.Go, false, short(err)))
		} else {
			use.Lines = append(use.Lines, line(payloadstore.Go, true, strings.Replace(why, "offline", "read first", 1)))
		}
	}
	return use
}

func lockfile(m payloadstore.Manager) string {
	if m == payloadstore.Pnpm {
		return "pnpm-lock.yaml"
	}
	return "package-lock.json"
}

// differs names the first file whose bench copy is not the commit's.
func differs(bench map[string]string, committed map[string][]byte, names ...string) string {
	for _, name := range names {
		digest, inBench := bench[name]
		raw, inCommit := committed[name]
		if inBench != inCommit {
			return name
		}
		if inCommit {
			sum := sha256.Sum256(raw)
			if hex.EncodeToString(sum[:]) != digest {
				return name
			}
		}
	}
	return ""
}
