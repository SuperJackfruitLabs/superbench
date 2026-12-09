package payloadcache

import (
	"path/filepath"
	"regexp"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
)

var logical = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)

// Selection is a logical current registration selection, not a physical proof.
// Scalar denotes the explicit fresh scalar layout; Root denotes an aggregate
// root command. The caller must separately match the actual registered layout.
type Selection struct {
	Key, Member  string
	Scalar, Root bool
}

// Home is the selection's registered runtime home beneath its bench root, the
// directory the helper sets as HOME after the credential drop.
func (s Selection) Home(data string) (string, error) {
	if !payloadpolicy.Directory(data) || !logical.MatchString(s.Key) || s.Member != "" && !logical.MatchString(s.Member) || s.Scalar && (s.Member != "" || s.Root) || !s.Scalar && s.Root != (s.Member == "") {
		return "", ErrModes
	}
	runtime := filepath.Join(data, "benches", s.Key, ".superbench-runtime")
	switch {
	case s.Scalar:
		return filepath.Join(runtime, "worktree", "home"), nil
	case s.Root:
		return filepath.Join(runtime, ".root", "home"), nil
	}
	return filepath.Join(runtime, s.Member, "home"), nil
}

// Dir is the fixed per-bench cache directory beneath a runtime home. It is
// inside the bench's own tree, so its bytes and inodes count against the
// bench's quota, and outside every member checkout, so it is never committed.
const Dir = ".cache/superbench"

// At derives the cache locations beneath a verified runtime home. A true mode
// asks for the shared read-only store; until that store exists every cache is
// per-bench, so a true, unset or false selection all resolve here. It never
// creates, inspects, adopts or changes permissions: the payload account makes
// the directories itself when a manager first writes them.
func At(home string, m Modes) (cachepolicy.Paths, error) {
	if !payloadpolicy.Directory(home) || m.Validate() != nil {
		return cachepolicy.Paths{}, ErrModes
	}
	path := func(name string) string { return filepath.Join(home, Dir, name) }
	return cachepolicy.Paths{Pnpm: path("pnpm"), Npm: path("npm"), Bun: path("bun"), Playwright: path("playwright"), GoBuild: path("go-build"), GoMod: path("go-mod")}, nil
}

// Paths derives a selection's cache locations from the data root, as the
// helper derives them from the home it verified. An old daemon store is never
// selected by this separate-identity path.
func Paths(data string, selection Selection, m Modes) (cachepolicy.Paths, error) {
	home, err := selection.Home(data)
	if err != nil {
		return cachepolicy.Paths{}, err
	}
	return At(home, m)
}

// Environment yields only cache overrides beneath a verified runtime home. The
// helper merges them with its own bounded environment after verifying the
// registered layout; deriving these strings alone never enables an execution.
// The pnpm and npm caches stay the bench's own: only a lockfile install's own
// command reads the shared store, so a later install can still write its cache.
// With Go shared and goProxy set (the helper verified the store), Go reads
// modules from the store first and checks them against go.sum, extracting
// them into the bench's own module cache.
func Environment(home string, m Modes, goProxy string) ([]string, error) {
	p, err := At(home, m)
	if err != nil {
		return nil, err
	}
	env := []string{"npm_config_cache=" + p.Npm, "npm_config_store_dir=" + p.Pnpm, "npm_config_package_import_method=clone", "BUN_INSTALL_CACHE_DIR=" + p.Bun, "PLAYWRIGHT_BROWSERS_PATH=" + p.Playwright, "GOCACHE=" + p.GoBuild, "GOMODCACHE=" + p.GoMod}
	if m.Go && goProxy != "" {
		if !strings.HasPrefix(goProxy, "file:///") || strings.ContainsAny(goProxy, " \t\n\x00") {
			return nil, ErrModes
		}
		env = append(env, "GOPROXY="+goProxy, "GOFLAGS=-mod=readonly")
	}
	return env, nil
}
