package payloadcache

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/registeredinspection/layout"
)

func TestCacheModesPreserveDefaultAndEverySharedLocalSelection(t *testing.T) {
	for n := 0; n < 32; n++ {
		flags := []bool{n&1 != 0, n&2 != 0, n&4 != 0, n&8 != 0, n&16 != 0}
		settings := cachepolicy.Settings{Pnpm: &flags[0], Npm: &flags[1], Bun: &flags[2], Playwright: &flags[3], Go: &flags[4]}
		modes := FromSettings(settings)
		raw, err := modes.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		var parsed Modes
		if err = json.Unmarshal(raw, &parsed); err != nil || parsed != modes {
			t.Fatal("modes changed", n, err)
		}
		paths, err := Paths("/bounded", Selection{Key: "card", Member: "api"}, modes)
		if err != nil {
			t.Fatal(err)
		}
		// No shared store yet: every selection, true or false, is the bench's own.
		base := "/bounded/benches/card/.superbench-runtime/api/home/.cache/superbench/"
		want := cachepolicy.Paths{Pnpm: base + "pnpm", Npm: base + "npm", Bun: base + "bun", Playwright: base + "playwright", GoBuild: base + "go-build", GoMod: base + "go-mod"}
		if !reflect.DeepEqual(paths, want) {
			t.Fatal("per-bench cache paths changed", n, paths, want)
		}
		legacy := cachepolicy.Select("/bounded", "/bounded/benches/card/api", settings)
		if legacy != cachepolicy.Select("/bounded", "/bounded/benches/card/api", settings) || strings.Contains(legacy.Pnpm, ".superbench-runtime") {
			t.Fatal("legacy selection changed")
		}
	}
	defaultModes := FromSettings(cachepolicy.Settings{})
	if !defaultModes.Pnpm || !defaultModes.Npm || !defaultModes.Bun || !defaultModes.Playwright || !defaultModes.Go {
		t.Fatal("nil settings ceased to mean shared")
	}
	raw, err := defaultModes.Bytes()
	if err != nil || string(raw) != `{"version":"superbench.payload-caches.v1","pnpm":true,"npm":true,"bun":true,"playwright":true,"go":true}` {
		t.Fatal("canonical modes changed", string(raw), err)
	}
}

func TestCacheModesRefuseUnknownAliasDuplicateNullTypeAndBounds(t *testing.T) {
	valid := `{"version":"superbench.payload-caches.v1","pnpm":true,"npm":true,"bun":true,"playwright":true,"go":true}`
	for _, raw := range []string{
		"null", strings.TrimSuffix(valid, "}") + strings.Repeat(" ", MaxModes+1) + "}",
		strings.Replace(valid, `"pnpm":true,`, "", 1),
		strings.Replace(valid, `"pnpm":true`, `"Pnpm":true`, 1),
		strings.Replace(valid, `"pnpm":true`, `"pnpm":true,"pnpm":true`, 1),
		strings.Replace(valid, `"pnpm":true`, `"pnpm":null`, 1),
		strings.Replace(valid, `"pnpm":true`, `"pnpm":1`, 1),
		strings.Replace(valid, `"pnpm":true`, `"pnpm":"shared"`, 1),
		strings.TrimSuffix(valid, "}") + `,"path":"/arbitrary"}`,
		strings.Replace(valid, Version, "future", 1),
	} {
		var m Modes
		if err := json.Unmarshal([]byte(raw), &m); !errors.Is(err, ErrModes) {
			t.Fatal("cache modes did not refuse precisely", raw, err)
		}
	}
}

func TestCacheEnvironmentDerivesOnlyFixedOverridesWithoutCreatingPaths(t *testing.T) {
	local := false
	m := FromSettings(cachepolicy.Settings{Go: &local})
	home, err := Selection{Key: "card", Scalar: true}.Home("/bounded")
	if err != nil || home != "/bounded/benches/card/.superbench-runtime/worktree/home" {
		t.Fatal("scalar home changed", home, err)
	}
	env, err := Environment(home, m, "")
	base := home + "/.cache/superbench/"
	want := []string{"npm_config_cache=" + base + "npm", "npm_config_store_dir=" + base + "pnpm", "npm_config_package_import_method=clone", "BUN_INSTALL_CACHE_DIR=" + base + "bun", "PLAYWRIGHT_BROWSERS_PATH=" + base + "playwright", "GOCACHE=" + base + "go-build", "GOMODCACHE=" + base + "go-mod"}
	if err != nil || !reflect.DeepEqual(env, want) {
		t.Fatal("fixed environment changed", env, err)
	}
	if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deriving paths touched the filesystem", err)
	}
	for _, s := range []Selection{{Key: "../card", Member: "api"}, {Key: "card"}, {Key: "card", Root: true, Member: "api"}, {Key: "card", Scalar: true, Member: "api"}, {Key: "card", Member: "../api"}} {
		if _, err := Paths("/bounded", s, m); !errors.Is(err, ErrModes) {
			t.Fatal("ambiguous selection accepted", s, err)
		}
	}
	root, err := Paths("/bounded", Selection{Key: "card", Root: true}, m)
	if err != nil || root.Npm != "/bounded/benches/card/.superbench-runtime/.root/home/.cache/superbench/npm" {
		t.Fatal("aggregate root cache is not its own runtime home's", root, err)
	}
	for _, bad := range []string{"", "relative", "/", "/a/../b"} {
		if _, err := Environment(bad, m, ""); !errors.Is(err, ErrModes) {
			t.Fatal("unbounded home accepted", bad, err)
		}
	}
	if _, err := Environment(home, Modes{}, ""); !errors.Is(err, ErrModes) {
		t.Fatal("unversioned modes accepted")
	}
	if legacy := cachepolicy.Select("/bounded", "", cachepolicy.Settings{}); legacy.Pnpm != "/bounded/store/pnpm" {
		t.Fatal("legacy cache root changed", legacy)
	}
}

// The daemon names a Fresh member's caches in its frozen command from the data
// root; the helper derives the same caches from the home it verified in the
// registered layout. Both must name the same runtime home.
func TestDaemonCacheHomeIsTheRegisteredLayoutsHome(t *testing.T) {
	p := layout.Policy{DaemonUID: 1001, DaemonGID: 1001, PayloadUID: 1002, PayloadGID: 1002, DataRoot: "/srv/superbench-data", StateRoot: "/var/lib/superbench", CgroupRoot: "/sys/fs/cgroup/superbench"}
	digest, err := layout.PolicyDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		scalar bool
		name   string
		sel    Selection
	}{
		{false, "api", Selection{Key: "card", Member: "api"}},
		{false, "", Selection{Key: "card", Root: true}},
		{true, "", Selection{Key: "card", Scalar: true}},
	} {
		member := "api"
		if c.scalar {
			member = ""
		}
		l := layout.Layout{Version: layout.LayoutVersion, Key: "card", ID: strings.Repeat("a", 32), PolicyDigest: digest, Scalar: c.scalar, Root: layout.Node{Device: 8, Inode: 42}, Members: []layout.LayoutMember{{Name: member, Checkout: layout.Node{Device: 8, Inode: 43}, Admin: layout.Node{Device: 8, Inode: 44}, Home: layout.Node{Device: 8, Inode: 45}, Temp: layout.Node{Device: 8, Inode: 46}}}}
		if !c.scalar {
			l.RootHome, l.RootTemp = layout.Node{Device: 8, Inode: 47}, layout.Node{Device: 8, Inode: 48}
		}
		_, _, home, _, err := l.Paths(p, c.name)
		if err != nil {
			t.Fatal(err)
		}
		derived, err := c.sel.Home(p.DataRoot)
		if err != nil || derived != home {
			t.Fatalf("%+v: daemon cache home %q, helper home %q: %v", c.sel, derived, home, err)
		}
	}
}

// With the shared store verified by the helper, Go reads it through a proxy
// chain; pnpm and npm keep the bench's own writable caches; Go false (or no
// verified store) keeps step 1's environment exactly.
func TestStoreGoProxyOnlyForSharedGo(t *testing.T) {
	home := "/bounded/benches/card/.superbench-runtime/api/home"
	proxy := "file:///bounded/payload-store/go-mod/cache/download,https://proxy.golang.org,direct"
	shared := FromSettings(cachepolicy.Settings{})
	env, err := Environment(home, shared, proxy)
	if err != nil {
		t.Fatal(err)
	}
	base := home + "/.cache/superbench/"
	want := []string{"npm_config_cache=" + base + "npm", "npm_config_store_dir=" + base + "pnpm", "npm_config_package_import_method=clone", "BUN_INSTALL_CACHE_DIR=" + base + "bun", "PLAYWRIGHT_BROWSERS_PATH=" + base + "playwright", "GOCACHE=" + base + "go-build", "GOMODCACHE=" + base + "go-mod", "GOPROXY=" + proxy, "GOFLAGS=-mod=readonly"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("store environment = %q", env)
	}
	local := false
	off, err := Environment(home, FromSettings(cachepolicy.Settings{Go: &local}), proxy)
	if err != nil || len(off) != 7 {
		t.Fatalf("go = false still read the store: %q %v", off, err)
	}
	for _, bad := range []string{"https://proxy.example", "file:///x y", "file:///x\n"} {
		if _, err := Environment(home, shared, bad); !errors.Is(err, ErrModes) {
			t.Fatalf("proxy %q accepted: %v", bad, err)
		}
	}
}
