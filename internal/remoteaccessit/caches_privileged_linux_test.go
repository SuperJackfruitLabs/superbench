//go:build linux && serviceidentityfixture

package remoteaccessit

// Opt-in root fixture: lockfile-driven setup and [caches] on a Fresh
// workspace through the real installed helper. The daemon uid stages a Fresh
// workspace of three members (root builds the payload layout, as bootstrap
// does) and prepares it with the real execution backend: npm ci runs as the
// payload account under the helper, offline, with no daemon environment.
// Root then checks where the caches landed and what the helper set.
import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/history"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadcache"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadexec"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/retention"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/serviceidentity"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspaceprep"
)

const (
	cachesDaemonMode = "SUPERBENCH_CACHES_FIXTURE_DAEMON"
	cachesKey        = "caches"
	// cachesNode names the Node toolchain the workflow provides; the fixture
	// shows it to the payload account on the helper's fixed PATH.
	cachesNode = "SUPERBENCH_FIXTURE_NODE"
)

// cachesMembers: api has a lockfile and no settings, web a lockfile and
// [caches] npm = false, hook an explicit setup hook that records its env.
var cachesMembers = []string{"api", "hook", "web"} // sorted, as a workspace spec requires

type cachesMember struct{ Name, Mirror, Branch, Source string }

type cachesMessage struct {
	Op, Error           string
	State, Data, Scopes string            // the daemon's configuration
	Origins             map[string]string // member name to origin
	ID, Root            string            // a layout request
	Members             []cachesMember
	Phase               string
	Runs                map[string]string // member to its preparation run
}

// cachesDaemon is benchd's side, as the daemon uid, with the real execution
// backend: stage, prepare every member through the helper, then initialize.
func cachesDaemon() int {
	syscall.Umask(0o077)
	in := bufio.NewReader(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	ask := func(m cachesMessage) (cachesMessage, error) {
		if err := out.Encode(m); err != nil {
			return m, err
		}
		line, err := in.ReadBytes('\n')
		var reply cachesMessage
		if err == nil {
			err = json.Unmarshal(line, &reply)
		}
		if err == nil && reply.Error != "" {
			err = errors.New(reply.Error)
		}
		return reply, err
	}
	fail := func(step string, err error) int {
		_ = out.Encode(cachesMessage{Op: "failed", Error: step + ": " + err.Error()})
		return 1
	}
	line, err := in.ReadBytes('\n')
	var c cachesMessage
	if err != nil || json.Unmarshal(line, &c) != nil {
		return fail("configuration", errors.New("none"))
	}
	ctx := context.Background()
	within := fixtureWithin(c.State)
	update := func(change func(benchstate.Database, *sql.Tx) error) error {
		return within(func(u workspace.Update) error { return u(change) })
	}
	freshQuota := func(b *model.Bench) error {
		if b.ProjectID != 10000 || b.QuotaBytes != 1<<30 || b.QuotaInodes != 1000 {
			return errors.New("another allocation")
		}
		return nil
	}
	prep := workspaceprep.Manager{State: c.State, Data: c.Data, CgroupRoot: c.Scopes, Backend: execution.Host{}, Update: update,
		Read: func(fn func(benchstate.Database) error) error {
			return statestore.Read(c.State, func(db *sql.DB) error {
				rows, err := benchstate.Load(db)
				if err != nil {
					return err
				}
				return fn(rows)
			})
		},
		Gate: func(_ string, fn func() error) error { return fn() }, Git: discardGit, Admit: func() error { return nil },
		Quota: func(*model.Bench) error { return errors.New("a Fresh allocation is never applied") }, FreshQuota: freshQuota,
		ReserveLog: func(benchstate.Database) (uint64, error) { return 1 << 20, nil }}
	prep.Seal = func(id string, capture *output.Capture, exit *int, truncated bool) error {
		entry, err := retention.Snapshot(c.State, id)
		if err != nil {
			return err
		}
		info, err := capture.File.Stat()
		if err != nil {
			return err
		}
		return update(func(_ benchstate.Database, tx *sql.Tx) error {
			return history.Seal(tx, id, entry, info.Size(), exit, truncated)
		})
	}
	l := workspace.Lifecycle{State: c.State, Data: c.Data, Git: discardGit, Within: within, Prepared: prep.Prepared,
		Released: workspaceprep.ReleaseHistory, Admit: func() error { return nil },
		Allocate: func(*model.Bench) error { return errors.New("a Fresh allocation is never applied") }, FreshQuota: freshQuota,
		Stopped: func(*model.Bench) error { return nil }}

	m := workspace.Manager{State: c.State, Data: c.Data, Git: discardGit, Within: within, Admit: func() error { return nil },
		Allocate: func(*model.Bench) error { return errors.New("fresh staging never allocates through the legacy worker") }}
	m.Fresh = func(_ context.Context, b *model.Bench) error {
		request := cachesMessage{Op: "layout", ID: b.Workspace.ID, Root: b.Path}
		for _, member := range b.Workspace.Members {
			request.Members = append(request.Members, cachesMember{Name: member.Name, Mirror: member.Mirror, Branch: member.Branch, Source: member.Source})
		}
		if _, err := ask(request); err != nil {
			return err
		}
		b.ProjectID, b.QuotaBytes, b.QuotaInodes = 10000, 1<<30, 1000
		return nil
	}
	spec := workspace.Spec{Key: cachesKey, CheckpointRepository: "api"}
	for _, name := range cachesMembers {
		spec.Repositories = append(spec.Repositories, workspace.Repository{Name: name, Repository: c.Origins[name]})
	}
	staged, err := m.Stage(ctx, "create-caches", spec)
	if err != nil {
		return fail("stage", err)
	}
	prepared, err := prep.PrepareAcquired(ctx, staged, "", false)
	if err != nil {
		return fail("prepare", err)
	}
	ready, err := l.FinishInitialization(ctx, cachesKey, prepared.Lease.Token)
	if err != nil {
		return fail("initialize", err)
	}
	runs := map[string]string{}
	for _, p := range ready.Workspace.Preparation {
		runs[p.Name] = p.RunID
	}
	if _, err = ask(cachesMessage{Op: "result", Phase: ready.Workspace.Phase, Runs: runs}); err != nil {
		return fail("result", err)
	}
	return 0
}

// payloadNode shows the workflow's Node toolchain to the payload account on
// the helper's fixed PATH: a read-only bind of its install prefix, and node
// and npm in a private /usr/local/bin. Both mounts live in this fixture's
// private mount namespace only.
func payloadNode(t *testing.T, base string) {
	t.Helper()
	given := os.Getenv(cachesNode)
	if !filepath.IsAbs(given) {
		t.Fatalf("%s must name the workflow's node", cachesNode)
	}
	real, err := filepath.EvalSymlinks(given)
	must(t, err)
	prefix := filepath.Dir(filepath.Dir(real))
	if _, err := os.Stat(filepath.Join(prefix, "bin", "npm")); err != nil {
		t.Fatalf("npm is not beside node: %v", err)
	}
	bound := filepath.Join(base, "node")
	mkdir(t, bound, 0, 0, 0755)
	must(t, syscall.Mount(prefix, bound, "", syscall.MS_BIND|syscall.MS_REC, ""))
	t.Cleanup(func() { must(t, syscall.Unmount(bound, syscall.MNT_DETACH)) })
	must(t, syscall.Mount("", bound, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY, ""))
	must(t, syscall.Mount("tmpfs", "/usr/local/bin", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0755,size=1m"))
	t.Cleanup(func() { must(t, syscall.Unmount("/usr/local/bin", syscall.MNT_DETACH)) })
	must(t, os.Symlink(filepath.Join(bound, "bin", "node"), "/usr/local/bin/node"))
	must(t, os.Symlink(filepath.Join(bound, "bin", "npm"), "/usr/local/bin/npm"))
}

// freshLayout builds a staged Fresh workspace's payload layout as bootstrap
// does (root clones each member from its daemon mirror, then hands the tree
// to the payload account) and writes its registration for the helper.
func freshLayout(t *testing.T, p payloadpolicy.Policy, key, id, root string, members []cachesMember, origins map[string]string) {
	t.Helper()
	daemon, payload := [2]uint32{p.DaemonUID, p.DaemonGID}, [2]uint32{p.PayloadUID, p.PayloadGID}
	rootGit := func(dir string, args ...string) string {
		return runAs(t, 0, 0, dir, append([]string{"/usr/bin/git", "--no-optional-locks", "-c", "safe.directory=*"}, args...)...)
	}
	dirs := []string{"", ".superbench-git", ".superbench-runtime", ".superbench-runtime/.root", ".superbench-runtime/.root/home", ".superbench-runtime/.root/tmp"}
	for _, member := range members {
		dirs = append(dirs, ".superbench-runtime/"+member.Name, ".superbench-runtime/"+member.Name+"/home", ".superbench-runtime/"+member.Name+"/tmp")
	}
	for _, name := range dirs {
		mkdir(t, filepath.Join(root, name), payload[0], payload[1], 0700)
	}
	registry, err := serviceidentity.ForPolicy(p)
	must(t, err)
	l := payloadexec.Layout{Version: payloadexec.LayoutVersion, Key: key, ID: id, PolicyDigest: registry.PolicySHA256,
		RootHome: node(t, filepath.Join(root, ".superbench-runtime/.root/home")), RootTemp: node(t, filepath.Join(root, ".superbench-runtime/.root/tmp"))}
	for _, member := range members {
		checkout, admin := filepath.Join(root, member.Name), filepath.Join(root, ".superbench-git", member.Name)
		rootGit(root, "clone", "-q", "--template=", "--no-local", "--no-hardlinks", "--no-checkout", "--separate-git-dir", admin, "--", member.Mirror, checkout)
		rootGit(checkout, "config", "--local", "remote.origin.url", origins[member.Name])
		rootGit(checkout, "checkout", "-q", "--no-guess", "-b", member.Branch, member.Source, "--")
	}
	chownTree(t, root, payload[0], payload[1])
	l.Root = node(t, root)
	for _, member := range members {
		checkout, admin := filepath.Join(root, member.Name), filepath.Join(root, ".superbench-git", member.Name)
		for _, dir := range []string{checkout, admin} {
			must(t, os.Chmod(dir, 0700))
		}
		runtime := filepath.Join(root, ".superbench-runtime", member.Name)
		l.Members = append(l.Members, payloadexec.LayoutMember{Name: member.Name, Checkout: node(t, checkout), Admin: node(t, admin), Home: node(t, filepath.Join(runtime, "home")), Temp: node(t, filepath.Join(runtime, "tmp"))})
	}
	raw, err := l.Bytes(p)
	must(t, err)
	write(t, filepath.Join(p.StateRoot, "payload-layouts", key+".json"), raw, daemon[0], daemon[1], 0600)
}

func TestInstalledFreshLockfileSetup(t *testing.T) {
	f, base, _ := installedWorld(t)
	p := f.p
	daemon, payload := [2]uint32{p.DaemonUID, p.DaemonGID}, [2]uint32{p.PayloadUID, p.PayloadGID}
	for _, dir := range []string{p.DataRoot, filepath.Join(p.DataRoot, "benches")} {
		must(t, os.Chmod(dir, 0755))
	}
	payloadNode(t, base)
	check := exec.Command("/usr/local/bin/npm", "--version")
	check.Dir, check.Env = "/", []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/nonexistent"}
	check.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: payload[0], Gid: payload[1], Groups: []uint32{}}}
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("the payload account cannot run npm: %v %s", err, out)
	}
	root := filepath.Join(p.DataRoot, "benches", cachesKey)
	rootGit := func(dir string, args ...string) string {
		return runAs(t, 0, 0, dir, append([]string{"/usr/bin/git", "--no-optional-locks", "-c", "safe.directory=*"}, args...)...)
	}

	// Each origin is a bare repository the daemon owns. A lockfile with no
	// dependencies installs offline; npm still writes its cache (its logs).
	pkg := `{"name":"fixture","version":"1.0.0","private":true}` + "\n"
	lock := `{"name":"fixture","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"fixture","version":"1.0.0"}}}` + "\n"
	files := map[string]map[string]string{
		"api":  {"package.json": pkg, "package-lock.json": lock, ".gitignore": "node_modules/\n"},
		"web":  {"package.json": pkg, "package-lock.json": lock, ".gitignore": "node_modules/\n", ".bench/config.toml": "[caches]\nnpm = false\n"},
		"hook": {"package.json": pkg, ".bench/config.toml": "[setup]\nonce = 'env > \"$HOME/stage-env\"'\n"},
	}
	origins := map[string]string{}
	for _, name := range cachesMembers {
		seed := filepath.Join(base, "seed-"+name)
		must(t, os.MkdirAll(filepath.Join(seed, ".bench"), 0755))
		rootGit(seed, "init", "-q", "-b", "main")
		for file, data := range files[name] {
			must(t, os.WriteFile(filepath.Join(seed, file), []byte(data), 0644))
			rootGit(seed, "add", file)
		}
		rootGit(seed, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "-q", "-m", "seed")
		origins[name] = filepath.Join(base, name+".git")
		rootGit(base, "clone", "-q", "--bare", seed, origins[name])
		chownTree(t, origins[name], daemon[0], daemon[1])
	}

	group := execution.Execution{Root: p.CgroupRoot, ID: randomHex(t)}
	must(t, os.Mkdir(filepath.Join(group.Root, group.ID), 0755))
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(group.Root, group.ID)); err != nil {
			t.Errorf("caches daemon cgroup: %v", err)
		}
	})
	stderr := &lockedBuffer{}
	cmd := exec.Command("/proc/self/exe")
	cmd.Dir, cmd.Env, cmd.Stderr = "/", []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", cachesDaemonMode + "=1"}, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: daemon[0], Gid: daemon[1], Groups: []uint32{}}, Setpgid: true}
	in, err := cmd.StdinPipe()
	must(t, err)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	must(t, execution.Host{}.Start(cmd, &group))
	done := make(chan error, 1)
	t.Cleanup(func() {
		_ = in.Close()
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("caches daemon exit: %v", err)
			}
		case <-time.After(30 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			t.Errorf("caches daemon did not stop")
		}
		t.Logf("caches daemon log:\n%s", stderr.String())
	})
	requests := json.NewDecoder(stdout)
	reply := func(m cachesMessage) {
		raw, err := json.Marshal(m)
		must(t, err)
		_, err = in.Write(append(raw, '\n'))
		must(t, err)
	}
	reply(cachesMessage{State: p.StateRoot, Data: p.DataRoot, Scopes: p.CgroupRoot, Origins: origins})
	var result cachesMessage
	for result.Op == "" {
		var m cachesMessage
		if err := requests.Decode(&m); err != nil {
			t.Fatalf("caches daemon stopped: %v\n%s", err, stderr.String())
		}
		switch m.Op {
		case "failed":
			t.Fatalf("caches daemon: %s\n%s", m.Error, stderr.String())
		case "layout":
			freshLayout(t, p, cachesKey, m.ID, m.Root, m.Members, origins)
			reply(cachesMessage{})
		case "result":
			result = m
			reply(cachesMessage{})
		default:
			t.Fatalf("unknown daemon request %q", m.Op)
		}
	}

	// Every member prepared through a real run: the lockfile members ran npm
	// ci, the hook member its hook. The workspace initialized: each checkout
	// was clean for its genesis checkpoint.
	if result.Phase != "ready" || len(result.Runs) != len(cachesMembers) {
		t.Fatalf("workspace %q with runs %v", result.Phase, result.Runs)
	}
	for _, name := range cachesMembers {
		if result.Runs[name] == "" {
			t.Fatalf("member %s prepared without a run", name)
		}
	}
	rootInfo, err := os.Stat(root)
	must(t, err)
	for _, name := range []string{"api", "web"} {
		home := filepath.Join(root, ".superbench-runtime", name, "home")
		cache := filepath.Join(home, payloadcache.Dir, "npm")
		logs, err := os.ReadDir(filepath.Join(cache, "_logs"))
		if err != nil || len(logs) == 0 {
			t.Fatalf("%s: npm wrote no cache in the bench's runtime home: %v", name, err)
		}
		info, err := os.Stat(cache)
		must(t, err)
		if info.Sys().(*syscall.Stat_t).Uid != payload[0] || info.Sys().(*syscall.Stat_t).Dev != rootInfo.Sys().(*syscall.Stat_t).Dev {
			t.Fatalf("%s: the cache is not the payload's, inside the bench's filesystem", name)
		}
		checkout := filepath.Join(root, name)
		if status := rootGit(checkout, "status", "--porcelain", "--untracked-files=all", "--ignored"); status != "" {
			t.Fatalf("%s: the checkout holds setup output: %q", name, status)
		}
		if _, err := os.Lstat(filepath.Join(checkout, ".bench", "cache")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: a cache landed in the checkout: %v", name, err)
		}
	}
	for _, other := range []string{p.DataRoot + "/store", p.DataRoot + "/payload-store"} {
		if _, err := os.Lstat(other); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a shared cache was created at %s: %v", other, err)
		}
	}
	t.Log("CACHES_FRESH_NPM_LOCKFILE_PREPARED")
	t.Log("CACHES_FRESH_NPM_FALSE_PREPARED")
	t.Log("CACHES_IN_BENCH_RUNTIME_HOME_NOT_CHECKOUT")

	// The hook's environment: the helper's own, with cache variables it
	// derived from the home it verified, and nothing from the daemon.
	home := filepath.Join(root, ".superbench-runtime", "hook", "home")
	raw, err := os.ReadFile(filepath.Join(home, "stage-env"))
	must(t, err)
	env := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		key, value, _ := strings.Cut(line, "=")
		env[key] = value
	}
	paths, err := payloadcache.At(home, payloadcache.FromSettings(cachepolicy.Settings{}))
	must(t, err)
	want := map[string]string{"HOME": home, "npm_config_cache": paths.Npm, "npm_config_store_dir": paths.Pnpm, "GOMODCACHE": paths.GoMod, "GOCACHE": paths.GoBuild, "BUN_INSTALL_CACHE_DIR": paths.Bun, "PLAYWRIGHT_BROWSERS_PATH": paths.Playwright}
	for key, value := range want {
		if env[key] != value {
			t.Fatalf("hook %s = %q, want %q", key, env[key], value)
		}
	}
	for key := range env {
		if strings.HasPrefix(key, "SUPERBENCH") || strings.HasPrefix(key, "SUDO_") {
			t.Fatalf("the hook inherited %s", key)
		}
	}
	t.Log("CACHES_HELPER_DERIVED_ENVIRONMENT")
}
