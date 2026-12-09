package freshtree_test

import (
	"errors"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/freshtree"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/registeredinspection"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/setup"
)

func lockInputs(present ...string) registeredinspection.Inputs {
	in := registeredinspection.Inputs{Version: registeredinspection.InputsVersion, Member: "api", Config: registeredinspection.InputFile{Name: ".bench/config.toml"}}
	for _, name := range []string{"package.json", "pnpm-lock.yaml", "package-lock.json"} {
		f := registeredinspection.InputFile{Name: name}
		for _, p := range present {
			if p == name {
				f = registeredinspection.InputFile{Name: name, Present: true, Bytes: 2, SHA256: strings.Repeat("a", 64)}
			}
		}
		in.Manifests = append(in.Manifests, f)
	}
	return in
}

// The store's install reads the shared store offline and never writes it:
// pnpm copies or clones out of it, npm keeps its logs in the bench's cache.
func TestFrozenFromStoreInstallsOfflineFromTheStore(t *testing.T) {
	paths := cachepolicy.Paths{Pnpm: "/srv/d/benches/k/.superbench-runtime/api/home/.cache/superbench/pnpm", Npm: "/srv/d/benches/k/.superbench-runtime/api/home/.cache/superbench/npm"}
	pnpm, err := freshtree.FrozenFromStore(lockInputs("package.json", "pnpm-lock.yaml"), paths, "/srv/d")
	if err != nil || strings.Join(pnpm, " ") != "pnpm install --frozen-lockfile --offline --store-dir /srv/d/payload-store/pnpm --package-import-method clone-or-copy" {
		t.Fatalf("pnpm %q %v", pnpm, err)
	}
	npm, err := freshtree.FrozenFromStore(lockInputs("package.json", "package-lock.json"), paths, "/srv/d")
	if err != nil || strings.Join(npm, " ") != "npm ci --offline --cache /srv/d/payload-store/npm --no-audit --no-fund --no-update-notifier --logs-dir "+paths.Npm+"/_logs" {
		t.Fatalf("npm %q %v", npm, err)
	}
	if _, err := freshtree.FrozenFromStore(lockInputs("package.json"), paths, "/srv/d"); !errors.Is(err, setup.ErrNoLockfile) {
		t.Fatalf("no lockfile: %v", err)
	}
	if _, err := freshtree.FrozenFromStore(lockInputs("pnpm-lock.yaml", "package-lock.json"), paths, "/srv/d"); err == nil {
		t.Fatal("two lockfiles were not refused")
	}
	if _, err := freshtree.FrozenFromStore(lockInputs("package-lock.json"), paths, "relative"); err == nil {
		t.Fatal("an invalid data root named a store")
	}
}
