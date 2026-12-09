package payloadfetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadcache"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/setup"
)

const pkg = `{"name":"fixture","version":"1.0.0","dependencies":{"a":"1.0.0"}}` + "\n"
const lock = `{"lockfileVersion":3,"packages":{"":{},"node_modules/a":{"resolved":"https://registry.example/a.tgz","integrity":"sha512-AAAA"}}}` + "\n"
const goMod = "module example.com/m\n"
const goSum = "example.com/x v1.0.0 h1:AAAA=\n"

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type world struct {
	commit  map[string][]byte
	reads   [][]string
	fetches []payloadstore.Manager
	fail    map[payloadstore.Manager]error
	fetched bool
}

func (w *world) read(_ context.Context, names []string) (map[string][]byte, error) {
	w.reads = append(w.reads, names)
	found := map[string][]byte{}
	for _, name := range names {
		if raw, ok := w.commit[name]; ok {
			found[name] = raw
		}
	}
	return found, nil
}

func (w *world) fetch(_ context.Context, m payloadstore.Manager, files []payloadstore.File) (payloadstore.Result, error) {
	w.fetches = append(w.fetches, m)
	if err := w.fail[m]; err != nil {
		return payloadstore.Result{}, err
	}
	return payloadstore.Result{Version: payloadstore.ResultVersion, Manager: m, Digest: payloadstore.Digest(m, files), Fetched: w.fetched}, nil
}

func npmMember() Member {
	return Member{Data: "/srv/d", Modes: payloadcache.FromSettings(cachepolicy.Settings{}), Bench: map[string]string{"package.json": digest(pkg), "package-lock.json": digest(lock)}, Present: true}
}

func npmWorld() *world {
	return &world{commit: map[string][]byte{"package.json": []byte(pkg), "package-lock.json": []byte(lock)}, fetched: true}
}

func TestDecideUsesTheStoreForACommittedLockfile(t *testing.T) {
	w := npmWorld()
	use := Decide(context.Background(), npmMember(), w.read, w.fetch)
	if use.Store != "/srv/d" || use.GoOwn || len(w.fetches) != 1 || w.fetches[0] != payloadstore.Npm {
		t.Fatalf("use %+v, fetches %v", use, w.fetches)
	}
	if len(use.Lines) != 1 || !strings.Contains(use.Lines[0], "npm: the host's shared package store (fetched for this lockfile, offline)") {
		t.Fatalf("lines %q", use.Lines)
	}
	w.fetched = false
	if use := Decide(context.Background(), npmMember(), w.read, w.fetch); use.Store == "" || !strings.Contains(use.Lines[0], "already in the store") {
		t.Fatalf("second bench %+v", use)
	}
}

func TestDecideFallsBackAndSaysWhy(t *testing.T) {
	off := false
	for name, c := range map[string]struct {
		member func(*Member)
		world  func(*world)
		why    string
	}{
		"false":    {func(m *Member) { m.Modes = payloadcache.FromSettings(cachepolicy.Settings{Npm: &off}) }, nil, "[caches] npm = false"},
		"no store": {func(m *Member) { m.Present = false }, nil, "this host has no shared package store"},
		"failed": {nil, func(w *world) {
			w.fail = map[payloadstore.Manager]error{payloadstore.Npm: errors.New("exit status 1:\nnetwork down")}
		}, "the store's fetch failed: exit status 1: network down"},
		"changed":     {func(m *Member) { m.Bench["package-lock.json"] = digest("other") }, nil, "the bench's package-lock.json differs from the member's commit"},
		"manifest":    {func(m *Member) { delete(m.Bench, "package.json") }, nil, "the bench's package.json differs from the member's commit"},
		"uncommitted": {nil, func(w *world) { delete(w.commit, "package-lock.json") }, "the bench's package-lock.json differs from the member's commit"},
		"git dep": {nil, func(w *world) {
			w.commit["package-lock.json"] = []byte(strings.Replace(lock, "https://registry.example/a.tgz", "git+ssh://x/a.git", 1))
		}, "Git, file or Git-hosted dependency"},
	} {
		m, w := npmMember(), npmWorld()
		if c.member != nil {
			c.member(&m)
		}
		if c.world != nil {
			c.world(w)
		}
		if name == "git dep" {
			m.Bench["package-lock.json"] = digest(string(w.commit["package-lock.json"]))
		}
		use := Decide(context.Background(), m, w.read, w.fetch)
		if use.Store != "" || len(use.Lines) != 1 || !strings.Contains(use.Lines[0], "npm: this bench's own cache, online") || !strings.Contains(use.Lines[0], c.why) {
			t.Fatalf("%s: %+v", name, use)
		}
		if name == "no store" && len(w.reads) != 0 {
			t.Fatalf("a host without a store read the mirror: %v", w.reads)
		}
		if name == "false" && (len(w.reads) != 1 || strings.Join(w.reads[0], " ") != "go.mod go.sum") {
			t.Fatalf("npm = false read the npm files: %v", w.reads)
		}
		if name != "failed" && len(w.fetches) != 0 {
			t.Fatalf("%s fetched", name)
		}
	}
}

func TestDecideLeavesHooksAndUnlistedManagersAlone(t *testing.T) {
	m, w := npmMember(), npmWorld()
	m.Hooks = true
	if use := Decide(context.Background(), m, w.read, w.fetch); use.Store != "" || len(use.Lines) != 0 || len(w.fetches) != 0 {
		t.Fatalf("hooks %+v %v", use, w.fetches)
	}
	both := npmMember()
	both.Bench["pnpm-lock.yaml"] = digest("x")
	if use := Decide(context.Background(), both, w.read, w.fetch); use.Store != "" || len(w.fetches) != 0 {
		t.Fatalf("two lockfiles %+v", use)
	}
}

func TestDecideFetchesGoModules(t *testing.T) {
	m, w := npmMember(), npmWorld()
	w.commit["go.mod"], w.commit["go.sum"] = []byte(goMod), []byte(goSum)
	use := Decide(context.Background(), m, w.read, w.fetch)
	if use.Store == "" || use.GoOwn || len(w.fetches) != 2 || w.fetches[1] != payloadstore.Go || !strings.Contains(use.Lines[1], "go: the host's shared package store (fetched for this lockfile, read first)") {
		t.Fatalf("go %+v %v", use, w.fetches)
	}
	w.fail = map[payloadstore.Manager]error{payloadstore.Go: errors.New("no network")}
	use = Decide(context.Background(), m, w.read, w.fetch)
	if !use.GoOwn || !strings.Contains(use.Lines[1], "go: this bench's own cache, online (the store's fetch failed: no network)") {
		t.Fatalf("go failure %+v", use)
	}
	modes := payloadcache.FromSettings(cachepolicy.Settings{})
	if got := use.Caches(&modes); got.Go || !got.Npm || !modes.Go {
		t.Fatalf("a failed Go fetch did not fall back for the stage only: %+v %+v", got, modes)
	}
	if got := (Use{}).Caches(&modes); got != &modes {
		t.Fatal("a stage without a failed fetch changed its modes")
	}
	off := false
	m.Modes = payloadcache.FromSettings(cachepolicy.Settings{Go: &off})
	w.fetches = nil
	if use := Decide(context.Background(), m, w.read, w.fetch); len(w.fetches) != 1 || len(use.Lines) != 1 {
		t.Fatalf("go = false still fetched: %v", w.fetches)
	}
	hooks := Member{Data: "/srv/d", Hooks: true, Modes: payloadcache.FromSettings(cachepolicy.Settings{}), Present: true}
	w.fetches, w.fail = nil, nil
	if use := Decide(context.Background(), hooks, w.read, w.fetch); len(w.fetches) != 1 || w.fetches[0] != payloadstore.Go || use.Store != "" {
		t.Fatalf("a hook member's Go modules were not fetched: %v", w.fetches)
	}
}

func TestStoreFuncAndPlannerRefuseWithoutRecords(t *testing.T) {
	var f StoreFunc
	if use := f.For(context.Background(), nil, "k", model.WorkspaceMember{}, nil); use.Store != "" {
		t.Fatal("a nil store func used the store")
	}
	called := false
	f = func(context.Context, *model.Bench, model.WorkspaceMember, *setup.Config) Use {
		called = true
		return Use{Store: "x"}
	}
	if use := f.For(context.Background(), func(string) (*model.Bench, error) { return nil, errors.New("gone") }, "k", model.WorkspaceMember{}, nil); called || use.Store != "" {
		t.Fatal("an unreadable record still decided")
	}
	if use := (Planner{Data: "/srv/d"}).Use(context.Background(), &model.Bench{Key: "k", Path: "/elsewhere/k"}, model.WorkspaceMember{}, nil); use.Store != "" || len(use.Lines) != 0 {
		t.Fatal("a bench outside the data root was planned")
	}
}

func TestMirrorFilesReadsOnlyCommittedRegularFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required")
	}
	base := t.TempDir()
	seed, mirror := filepath.Join(base, "seed"), filepath.Join(base, "mirror.git")
	run := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	run(seed, "init", "-q", "-b", "main")
	for name, data := range map[string]string{"package.json": pkg, "package-lock.json": lock + "  \n\n"} {
		if err := os.WriteFile(filepath.Join(seed, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("package.json", filepath.Join(seed, "go.mod")); err != nil {
		t.Fatal(err)
	}
	run(seed, "add", "-A")
	run(seed, "commit", "-q", "-m", "seed")
	commit := run(seed, "rev-parse", "HEAD")
	run(base, "clone", "-q", "--bare", seed, mirror)
	got, err := MirrorFiles(context.Background(), mirror, commit, []string{"package.json", "package-lock.json", "pnpm-lock.yaml"})
	if err != nil || string(got["package.json"]) != pkg || string(got["package-lock.json"]) != lock+"  \n\n" || len(got) != 2 {
		t.Fatalf("mirror files %q %v", got, err)
	}
	if _, err := MirrorFiles(context.Background(), mirror, commit, []string{"go.mod"}); err == nil {
		t.Fatal("a committed symlink was read as a dependency file")
	}
	if _, err := MirrorFiles(context.Background(), mirror, "main", []string{"package.json"}); !errors.Is(err, ErrMirror) {
		t.Fatalf("a ref name was accepted for a commit: %v", err)
	}
}

func TestOpenWritesTheDecisionFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	use := Use{Lines: []string{"superbench: caches: npm: one", "superbench: caches: go: two"}}
	c, err := use.Open(func() (*output.Capture, error) { return output.Open(path, 1<<20) })()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Writer.WriteString("payload output\n"); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "superbench: caches: npm: one\nsuperbench: caches: go: two\npayload output\n" {
		t.Fatalf("log %q %v", raw, err)
	}
	if _, err := use.Open(func() (*output.Capture, error) { return nil, errors.New("refused") })(); err == nil {
		t.Fatal("a refused capture opened")
	}
}
