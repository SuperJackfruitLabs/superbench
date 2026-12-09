//go:build linux

package payloadfill

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
)

func fetchRequest(t *testing.T, lock string) payloadstore.Request {
	t.Helper()
	files, err := payloadstore.Files(payloadstore.Npm, func(name string) ([]byte, bool, error) {
		return map[string][]byte{"package.json": []byte(`{"name":"x"}`), "package-lock.json": []byte(lock)}[name], true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return payloadstore.Request{Version: payloadstore.Version, PolicyDigest: strings.Repeat("a", 64), Scope: payloadstore.Scope{ID: strings.Repeat("b", 32), HostID: strings.Repeat("c", 64), BootID: "01234567-89ab-cdef-0123-456789abcdef"}, Manager: payloadstore.Npm, Files: files}
}

const testLock = `{"lockfileVersion":3,"packages":{"":{},"node_modules/a":{"resolved":"https://registry.example/a.tgz","integrity":"sha512-AAAA"}}}`

// storeWorld is a store this unprivileged test user owns, as the cache
// account owns the real one: mode 2750, the "payload" group its own.
func storeWorld(t *testing.T) (string, Account, uint32) {
	t.Helper()
	data := t.TempDir()
	root := filepath.Join(data, payloadstore.Dir)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Chmod(root, syscall.S_ISGID|0o750); err != nil {
		t.Fatal(err)
	}
	a := Account{UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
	return data, a, uint32(os.Getgid())
}

func stubFetch(t *testing.T, script string) *int {
	t.Helper()
	calls := new(int)
	var mu sync.Mutex
	previous := fetchCommand
	t.Cleanup(func() { fetchCommand = previous })
	fetchCommand = func(data string, m payloadstore.Manager, scratch string) ([]string, []string) {
		mu.Lock()
		*calls++
		mu.Unlock()
		_, env := FetchCommand(data, m, scratch)
		return []string{"/bin/sh", "-c", script, "fetch", payloadstore.Path(data, m), scratch}, env
	}
	return calls
}

func TestFillFetchesOnceAndRecordsTheDigest(t *testing.T) {
	data, a, group := storeWorld(t)
	// The stand-in fetch writes a group-writable file: the store hardens it.
	calls := stubFetch(t, `test -f "$2/package-lock.json" && test ! -e "$2/../../records/x" && umask 000 && echo pkg > "$1/entry" && chmod 0666 "$1/entry"`)
	r := fetchRequest(t, testLock)
	var wg sync.WaitGroup
	results := make([]payloadstore.Result, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = Fill(context.Background(), data, a, group, r, os.Stderr)
		}(i)
	}
	wg.Wait()
	fetched := 0
	for i := range results {
		if errs[i] != nil || results[i].Digest != r.Digest() {
			t.Fatalf("fill %d: %+v %v", i, results[i], errs[i])
		}
		if results[i].Fetched {
			fetched++
		}
	}
	if *calls != 1 || fetched != 1 {
		t.Fatalf("concurrent fills of one digest fetched %d times (%d reported)", *calls, fetched)
	}
	info, err := os.Stat(filepath.Join(payloadstore.Path(data, payloadstore.Npm), "entry"))
	if err != nil || info.Mode().Perm()&0o022 != 0 {
		t.Fatalf("store entry %v %v", info.Mode(), err)
	}
	scratch, err := os.ReadDir(filepath.Join(data, payloadstore.Dir, payloadstore.State, "scratch"))
	if err != nil || len(scratch) != 0 {
		t.Fatalf("scratch left: %v %v", scratch, err)
	}
	for _, m := range payloadstore.Managers {
		info, err := os.Lstat(payloadstore.Path(data, m))
		if err != nil || !StoreDirectory(info, a, group) {
			t.Fatalf("%s directory: %v %v", m, info.Mode(), err)
		}
	}
	state, err := os.Lstat(filepath.Join(data, payloadstore.Dir, payloadstore.State))
	if err != nil || state.Mode() != os.ModeDir|0o700 {
		t.Fatalf("private state %v %v", state.Mode(), err)
	}
	// Another lockfile is another digest: it fetches.
	if result, err := Fill(context.Background(), data, a, group, fetchRequest(t, strings.Replace(testLock, "AAAA", "AAAB", 1)), os.Stderr); err != nil || !result.Fetched || *calls != 2 {
		t.Fatalf("another lockfile: %+v %v (%d calls)", result, err, *calls)
	}
}

func TestFailedFillRecordsNothing(t *testing.T) {
	data, a, group := storeWorld(t)
	calls := stubFetch(t, `echo partial > "$1/partial"; exit 3`)
	r := fetchRequest(t, testLock)
	if _, err := Fill(context.Background(), data, a, group, r, os.Stderr); !errors.Is(err, ErrFetch) {
		t.Fatalf("failed fetch: %v", err)
	}
	records, _ := os.ReadDir(filepath.Join(data, payloadstore.Dir, payloadstore.State, "records"))
	scratch, _ := os.ReadDir(filepath.Join(data, payloadstore.Dir, payloadstore.State, "scratch"))
	if len(records) != 0 || len(scratch) != 0 {
		t.Fatalf("a failed fetch left %v and %v", records, scratch)
	}
	if _, err := Fill(context.Background(), data, a, group, r, os.Stderr); !errors.Is(err, ErrFetch) || *calls != 2 {
		t.Fatalf("a failed digest was not fetched again: %v (%d calls)", err, *calls)
	}
}

func TestFillRefusesAnotherAccountsOrModesStore(t *testing.T) {
	data, a, group := storeWorld(t)
	stubFetch(t, "true")
	r := fetchRequest(t, testLock)
	other := a
	other.UID++
	if _, err := Fill(context.Background(), data, other, group, r, os.Stderr); !errors.Is(err, ErrStore) {
		t.Fatalf("fill as another account: %v", err)
	}
	if err := os.Mkdir(payloadstore.Path(data, payloadstore.Pnpm), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(payloadstore.Path(data, payloadstore.Pnpm), 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Fill(context.Background(), data, a, group, r, os.Stderr); !errors.Is(err, ErrStore) {
		t.Fatalf("a world-writable manager directory was used: %v", err)
	}
}

func TestFetchCommandIsFixed(t *testing.T) {
	data, scratch := "/srv/superbench-data", "/srv/superbench-data/payload-store/.fetch/scratch/x"
	env := func(list []string) map[string]string {
		m := map[string]string{}
		for _, item := range list {
			k, v, _ := strings.Cut(item, "=")
			m[k] = v
		}
		return m
	}
	args, e := FetchCommand(data, payloadstore.Pnpm, scratch)
	if strings.Join(args, " ") != "pnpm fetch --store-dir /srv/superbench-data/payload-store/pnpm" {
		t.Fatalf("pnpm %q", args)
	}
	common := env(e)
	for k, v := range map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": scratch + "/home", "npm_config_ignore_scripts": "true", "npm_config_userconfig": scratch + "/home/.npmrc", "COREPACK_HOME": scratch + "/home/corepack"} {
		if common[k] != v {
			t.Fatalf("%s = %q, want %q", k, common[k], v)
		}
	}
	args, _ = FetchCommand(data, payloadstore.Npm, scratch)
	if strings.Join(args, " ") != "npm ci --ignore-scripts --cache /srv/superbench-data/payload-store/npm --no-audit --no-fund --no-update-notifier --logs-dir "+scratch+"/home/npm-logs" {
		t.Fatalf("npm %q", args)
	}
	args, e = FetchCommand(data, payloadstore.Go, scratch)
	g := env(e)
	if strings.Join(args, " ") != "go mod download" || g["GOMODCACHE"] != "/srv/superbench-data/payload-store/go-mod" || g["GOPROXY"] != "https://proxy.golang.org" || g["GOVCS"] != "*:off" || g["GOTOOLCHAIN"] != "local" || g["GOFLAGS"] != "-mod=mod" {
		t.Fatalf("go %q %v", args, g)
	}
	for _, list := range [][]string{e, func() []string { _, e := FetchCommand(data, payloadstore.Npm, scratch); return e }()} {
		for _, item := range list {
			if strings.HasPrefix(item, "SUDO_") || strings.HasPrefix(item, "SUPERBENCH") || strings.HasPrefix(item, "LD_") {
				t.Fatalf("fetch environment carries %s", item)
			}
		}
	}
}
