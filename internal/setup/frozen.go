package setup

import (
	"errors"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"os"
	"path/filepath"
)

var ErrNoLockfile = errors.New("no supported frozen lockfile; use bench run with the repository's explicit setup command")

// Lockfiles are the supported frozen lockfiles, in a fixed order.
var Lockfiles = [...]string{"pnpm-lock.yaml", "package-lock.json"}

func FrozenCommand(path, data string, offline bool) ([]string, error) {
	config, e := Read(path)
	if e != nil {
		return nil, e
	}
	return FrozenCommandFor(path, cachepolicy.Select(data, path, config.CacheSettings()), offline)
}

// FrozenCommandFor selects from the lockfiles present in a checkout the
// daemon can read directly.
func FrozenCommandFor(path string, paths cachepolicy.Paths, offline bool) ([]string, error) {
	return FrozenCommandFrom(func(lock string) (bool, error) {
		_, e := os.Stat(filepath.Join(path, lock))
		if e == nil {
			return true, nil
		}
		if os.IsNotExist(e) {
			return false, nil
		}
		return false, e
	}, paths, offline)
}

// FrozenCommandFrom selects from lockfile presence however it was observed:
// read directly, or reported by the payload helper for a Fresh member.
func FrozenCommandFrom(present func(lock string) (bool, error), paths cachepolicy.Paths, offline bool) ([]string, error) {
	candidates := map[string][]string{
		"pnpm-lock.yaml":    {"pnpm", "install", "--frozen-lockfile", "--store-dir", paths.Pnpm, "--package-import-method", "clone"},
		"package-lock.json": {"npm", "ci", "--cache", paths.Npm, "--no-audit", "--no-fund"},
	}
	var selected []string
	for _, lock := range Lockfiles {
		found, e := present(lock)
		if e != nil {
			return nil, e
		}
		if !found {
			continue
		}
		if selected != nil {
			return nil, errors.New("multiple supported lockfiles; choose an explicit bench run setup command")
		}
		selected = candidates[lock]
	}
	if selected == nil {
		return nil, ErrNoLockfile
	}
	if offline {
		selected = append(selected, "--offline")
	}
	return selected, nil
}
