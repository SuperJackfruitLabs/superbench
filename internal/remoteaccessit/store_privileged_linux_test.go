//go:build linux && serviceidentityfixture

package remoteaccessit

// Opt-in root fixture: the shared read-only package store through the real
// installed helper, the real cache account and the real payload account. The
// daemon uid stages and prepares Fresh workspaces with the real execution
// backend and the real store planner: it reads each member's committed
// lockfile from its own mirror, the helper fetches it as the cache account
// with npm from a registry on loopback, and the payload installs it offline.
import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/history"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadfetch"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/retention"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspaceprep"
)

const (
	storeDaemonMode = "SUPERBENCH_STORE_FIXTURE_DAEMON"
	storeProbeMode  = "SUPERBENCH_STORE_FIXTURE_PROBE"
	cacheAccountUID = 61025
	cacheAccountGID = 61026
)

type storeMessage struct {
	Op, Error           string
	State, Data, Scopes string
	Key                 string
	Origins             map[string]string // member to origin, sorted by name
	ID, Root            string            // a layout request
	Members             []cachesMember
	Phase               string
}

// storeDaemon is benchd's side: for each request it stages a workspace,
// prepares every member with the shared store planner, then initializes it.
func storeDaemon() int {
	syscall.Umask(0o077)
	in := bufio.NewReader(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	ask := func(m storeMessage) (storeMessage, error) {
		if err := out.Encode(m); err != nil {
			return m, err
		}
		line, err := in.ReadBytes('\n')
		var reply storeMessage
		if err == nil {
			err = json.Unmarshal(line, &reply)
		}
		if err == nil && reply.Error != "" {
			err = errors.New(reply.Error)
		}
		return reply, err
	}
	line, err := in.ReadBytes('\n')
	var c storeMessage
	if err != nil || json.Unmarshal(line, &c) != nil {
		_ = out.Encode(storeMessage{Op: "failed", Error: "no configuration"})
		return 1
	}
	ctx := context.Background()
	within := fixtureWithin(c.State)
	update := func(change func(benchstate.Database, *sql.Tx) error) error {
		return within(func(u workspace.Update) error { return u(change) })
	}
	project := uint32(10000)
	freshQuota := func(b *model.Bench) error {
		if b.ProjectID < 10000 || b.QuotaBytes != 1<<30 || b.QuotaInodes != 100000 {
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
		ReserveLog: func(benchstate.Database) (uint64, error) { return 1 << 20, nil },
		// The daemon's own planner: committed files from its mirrors, the installed helper's fetch.
		Store: payloadfetch.Planner{Data: c.Data, State: c.State}.Use}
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
		request := storeMessage{Op: "layout", Key: b.Key, ID: b.Workspace.ID, Root: b.Path}
		for _, member := range b.Workspace.Members {
			request.Members = append(request.Members, cachesMember{Name: member.Name, Mirror: member.Mirror, Branch: member.Branch, Source: member.Source})
		}
		if _, err := ask(request); err != nil {
			return err
		}
		b.ProjectID, b.QuotaBytes, b.QuotaInodes = project, 1<<30, 100000
		project++
		return nil
	}
	for {
		line, err := in.ReadBytes('\n')
		var r storeMessage
		if err != nil || json.Unmarshal(line, &r) != nil || r.Op != "prepare" {
			return 0 // done
		}
		names := make([]string, 0, len(r.Origins))
		for name := range r.Origins {
			names = append(names, name)
		}
		sort.Strings(names)
		spec := workspace.Spec{Key: r.Key, CheckpointRepository: names[0]}
		for _, name := range names {
			spec.Repositories = append(spec.Repositories, workspace.Repository{Name: name, Repository: r.Origins[name]})
		}
		phase, failure := "", ""
		staged, err := m.Stage(ctx, "create-"+r.Key, spec)
		if err == nil {
			var prepared *model.Bench
			if prepared, err = prep.PrepareAcquired(ctx, staged, "", false); err == nil {
				var ready *model.Bench
				if ready, err = l.FinishInitialization(ctx, r.Key, prepared.Lease.Token); err == nil {
					phase = ready.Workspace.Phase
				}
			}
		}
		if err != nil {
			failure = err.Error()
		}
		if failure != "" {
			fmt.Fprintln(os.Stderr, "prepare", r.Key+":", failure) // the root side reads it in the daemon log
		}
		if _, err := ask(storeMessage{Op: "prepared", Key: r.Key, Phase: phase}); err != nil {
			return 1
		}
	}
}

// storeProbe runs as the payload or cache account and must be refused every
// write (or, for "read", every read) under its argument. It prints what it
// checked; exit 0 only when the kernel refused everything.
func storeProbe() int {
	mode, root := os.Getenv(storeProbeMode), os.Args[len(os.Args)-1]
	if mode == "read" {
		_, listErr := os.ReadDir(root)
		_, readErr := os.ReadFile(filepath.Join(root, "api", "package.json"))
		if !errors.Is(listErr, fs.ErrPermission) || !errors.Is(readErr, fs.ErrPermission) {
			fmt.Printf("read %s: %v %v\n", root, listErr, readErr)
			return 1
		}
		fmt.Printf("refused: list and read of %s\n", root)
		return 0
	}
	dirs, files, refused := 0, 0, true
	try := func(what string, err error) {
		if err == nil || !errors.Is(err, fs.ErrPermission) {
			fmt.Printf("not refused: %s: %v\n", what, err)
			refused = false
		}
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrPermission) && filepath.Base(path) == payloadstore.State {
				return fs.SkipDir // the account's own state: not even listable
			}
			return err
		}
		if d.IsDir() {
			dirs++
			try("create in "+path, os.WriteFile(filepath.Join(path, "planted"), []byte("x"), 0o644))
			try("mkdir in "+path, os.Mkdir(filepath.Join(path, "planted-dir"), 0o755))
			try("chmod "+path, os.Chmod(path, 0o777))
			return nil
		}
		files++
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err == nil {
			f.Close()
		}
		try("write "+path, err)
		try("remove "+path, os.Remove(path))
		try("rename "+path, os.Rename(path, path+".moved"))
		try("chmod "+path, os.Chmod(path, 0o666))
		return nil
	})
	if err != nil || files == 0 || !refused {
		fmt.Printf("walk %s: %v (%d files)\n", root, err, files)
		return 1
	}
	fmt.Printf("refused: every write to %d directories and %d files\n", dirs, files)
	return 0
}

// registry serves tarballs on loopback and counts requests. A path in fail
// answers 404 to its first request only.
type registry struct {
	mu     sync.Mutex
	files  map[string][]byte
	counts map[string]int
	fail   map[string]bool
	url    string
}

func (r *registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts[req.URL.Path]++
	data, ok := r.files[req.URL.Path]
	if !ok || r.fail[req.URL.Path] && r.counts[req.URL.Path] == 1 {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

func (r *registry) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[path]
}

// tarball is an npm package tarball and its integrity, with extra bytes of
// incompressible content when size is set.
func tarball(t *testing.T, name string, size int) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(path string, data []byte) {
		must(t, tw.WriteHeader(&tar.Header{Name: path, Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(1700000000, 0)}))
		_, err := tw.Write(data)
		must(t, err)
	}
	add("package/package.json", []byte(`{"name":"`+name+`","version":"1.0.0"}`))
	add("package/index.js", []byte("module.exports = '"+name+"'\n"))
	if size > 0 {
		blob := make([]byte, size)
		_, err := rand.Read(blob)
		must(t, err)
		add("package/blob.bin", blob)
	}
	must(t, tw.Close())
	must(t, gz.Close())
	sum := sha512.Sum512(buf.Bytes())
	return buf.Bytes(), "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func TestInstalledSharedPackageStore(t *testing.T) {
	f, base, _ := installedWorld(t)
	p := f.p
	daemon, payload, cache := [2]uint32{p.DaemonUID, p.DaemonGID}, [2]uint32{p.PayloadUID, p.PayloadGID}, [2]uint32{cacheAccountUID, cacheAccountGID}
	for _, dir := range []string{p.DataRoot, filepath.Join(p.DataRoot, "benches")} {
		must(t, os.Chmod(dir, 0755))
	}
	payloadNode(t, base)
	// The cache account as the installer's sysusers file makes it, and the
	// store as the quota helper leaves it: root's, empty and private.
	appendLine(t, "/etc/passwd", fmt.Sprintf("%s:x:%d:%d:SuperBench package store:/nonexistent:/usr/sbin/nologin", payloadstore.Account, cache[0], cache[1]))
	appendLine(t, "/etc/group", fmt.Sprintf("%s:x:%d:", payloadstore.Account, cache[1]))
	store := filepath.Join(p.DataRoot, payloadstore.Dir)
	mkdir(t, store, 0, 0, 0700)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	reg := &registry{files: map[string][]byte{}, counts: map[string]int{}, fail: map[string]bool{"/flaky-1.0.0.tgz": true}, url: "http://" + listener.Addr().String()}
	server := &http.Server{Handler: reg, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	locks := map[string]string{}
	for name, size := range map[string]int{"dep": 0, "flaky": 0, "big": 512 << 10} {
		data, sum := tarball(t, name, size)
		reg.files["/"+name+"-1.0.0.tgz"] = data
		locks[name] = fmt.Sprintf(`{"name":"fixture","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"fixture","version":"1.0.0","dependencies":{%q:"1.0.0"}},"node_modules/%s":{"version":"1.0.0","resolved":"%s/%s-1.0.0.tgz","integrity":%q}}}`+"\n", name, name, reg.url, name, sum)
	}
	manifest := func(dep string) string {
		return fmt.Sprintf(`{"name":"fixture","version":"1.0.0","private":true,"dependencies":{%q:"1.0.0"}}`+"\n", dep)
	}
	ignore := "node_modules/\n"
	hook := "[setup]\nonce = 'env > \"$HOME/stage-env\"'\n"
	sources := map[string]map[string]string{
		"api":     {"package.json": manifest("dep"), "package-lock.json": locks["dep"], ".gitignore": ignore},
		"nostore": {"package.json": manifest("dep"), "package-lock.json": locks["dep"], ".gitignore": ignore, ".bench/config.toml": "[caches]\nnpm = false\n"},
		"flaky":   {"package.json": manifest("flaky"), "package-lock.json": locks["flaky"], ".gitignore": ignore},
		"big":     {"package.json": manifest("big"), "package-lock.json": locks["big"], ".gitignore": ignore},
		"gofail":  {".bench/config.toml": hook, "go.mod": "module example.com/gofail\n\ngo 1.22\n\nrequire example.com/x v1.0.0\n", "go.sum": "example.com/x v1.0.0 h1:AAAA=\nexample.com/x v1.0.0/go.mod h1:BBBB=\n"},
		"gohook":  {".bench/config.toml": hook},
	}
	rootGit := func(dir string, args ...string) string {
		return runAs(t, 0, 0, dir, append([]string{"/usr/bin/git", "--no-optional-locks", "-c", "safe.directory=*"}, args...)...)
	}
	origins := map[string]string{}
	for name, files := range sources {
		seed := filepath.Join(base, "seed-"+name)
		must(t, os.MkdirAll(filepath.Join(seed, ".bench"), 0755))
		rootGit(seed, "init", "-q", "-b", "main")
		for file, data := range files {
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
			t.Errorf("store daemon cgroup: %v", err)
		}
	})
	stderr := &lockedBuffer{}
	cmd := exec.Command("/proc/self/exe")
	cmd.Dir, cmd.Env, cmd.Stderr = "/", []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", storeDaemonMode + "=1"}, stderr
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
				t.Errorf("store daemon exit: %v", err)
			}
		case <-time.After(30 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			t.Errorf("store daemon did not stop")
		}
		t.Logf("store daemon log:\n%s", stderr.String())
	})
	requests := json.NewDecoder(stdout)
	send := func(m storeMessage) {
		raw, err := json.Marshal(m)
		must(t, err)
		_, err = in.Write(append(raw, '\n'))
		must(t, err)
	}
	send(storeMessage{State: p.StateRoot, Data: p.DataRoot, Scopes: p.CgroupRoot})
	seen := map[string]bool{}
	// prepare stages and prepares one workspace of the named members, and
	// returns its phase and the logs of the runs it started, in order.
	prepare := func(key string, members ...string) (string, string) {
		t.Helper()
		request := storeMessage{Op: "prepare", Key: key, Origins: map[string]string{}}
		for _, name := range members {
			request.Origins[name] = origins[name]
		}
		send(request)
		for {
			var m storeMessage
			if err := requests.Decode(&m); err != nil {
				t.Fatalf("store daemon stopped: %v\n%s", err, stderr.String())
			}
			switch m.Op {
			case "failed":
				t.Fatalf("store daemon: %s\n%s", m.Error, stderr.String())
			case "layout":
				byName := map[string]string{}
				for _, name := range members {
					byName[name] = origins[name]
				}
				freshLayout(t, p, m.Key, m.ID, m.Root, m.Members, byName)
				send(storeMessage{})
			case "prepared":
				send(storeMessage{})
				logs, err := filepath.Glob(filepath.Join(p.StateRoot, "run-*.log"))
				must(t, err)
				sort.Slice(logs, func(i, j int) bool {
					a, _ := os.Stat(logs[i])
					b, _ := os.Stat(logs[j])
					return a.ModTime().Before(b.ModTime())
				})
				var text strings.Builder
				for _, path := range logs {
					if !seen[path] {
						seen[path] = true
						raw, err := os.ReadFile(path)
						must(t, err)
						text.Write(raw)
					}
				}
				return m.Phase, text.String()
			default:
				t.Fatalf("unknown daemon request %q", m.Op)
			}
		}
	}
	installed := func(key, member, dep string) bool {
		_, err := os.Stat(filepath.Join(p.DataRoot, "benches", key, member, "node_modules", dep, "index.js"))
		return err == nil
	}
	expect := func(log, want string) {
		t.Helper()
		if !strings.Contains(log, want) {
			t.Fatalf("the setup log does not say %q:\n%s", want, log)
		}
	}
	probe := func(uid, gid uint32, mode, path string) string {
		t.Helper()
		c := exec.Command("/proc/self/exe", path)
		c.Dir, c.Env = "/", []string{"PATH=/usr/bin:/bin", storeProbeMode + "=" + mode}
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("probe %s %s as %d: %v\n%s", mode, path, uid, err, out)
		}
		return string(out)
	}

	// Two benches on one lockfile: the first fetches it into the store as
	// the cache account and installs offline from it; the second fetches nothing.
	phase, log := prepare("store-a", "api")
	if phase != "ready" || !installed("store-a", "api", "dep") {
		t.Fatalf("store-a %q\n%s\n%s", phase, log, stderr.String())
	}
	expect(log, "superbench: caches: npm: the host's shared package store (fetched for this lockfile, offline)")
	info, err := os.Stat(store)
	must(t, err)
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != cache[0] || st.Gid != payload[1] || info.Mode() != os.ModeDir|os.ModeSetgid|0o750 || reg.count("/dep-1.0.0.tgz") != 1 {
		t.Fatalf("store %v %d:%d, %d downloads", info.Mode(), st.Uid, st.Gid, reg.count("/dep-1.0.0.tgz"))
	}
	if _, err := os.Stat(filepath.Join(p.DataRoot, "benches", "store-a", ".superbench-runtime", "api", "home", ".cache", "superbench", "npm", "_cacache")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the store install also filled the bench's own cache: %v", err)
	}
	phase, log = prepare("store-b", "api")
	if phase != "ready" || !installed("store-b", "api", "dep") || reg.count("/dep-1.0.0.tgz") != 1 {
		t.Fatalf("store-b %q, %d downloads\n%s", phase, reg.count("/dep-1.0.0.tgz"), log)
	}
	expect(log, "superbench: caches: npm: the host's shared package store (already in the store, offline)")
	t.Log("STORE_SECOND_BENCH_FETCHES_NOTHING")

	// The payload account can read the store but write nothing in it, and
	// cannot even list the cache account's own state.
	t.Log(probe(payload[0], payload[1], "write", store))
	t.Log("STORE_PAYLOAD_CANNOT_WRITE")
	// The cache account cannot read a bench's tree.
	t.Log(probe(cache[0], cache[1], "read", filepath.Join(p.DataRoot, "benches", "store-a")))
	t.Log("STORE_CACHE_ACCOUNT_CANNOT_READ_BENCH")

	// [caches] npm = false: the bench's own cache, online.
	phase, log = prepare("store-c", "nostore")
	if phase != "ready" || !installed("store-c", "nostore", "dep") || reg.count("/dep-1.0.0.tgz") != 2 {
		t.Fatalf("store-c %q\n%s", phase, log)
	}
	expect(log, "superbench: caches: npm: this bench's own cache, online ([caches] npm = false)")
	t.Log("STORE_FALLBACK_FALSE_SETTING")

	// A failed fetch records nothing and falls back, online.
	phase, log = prepare("store-d", "flaky")
	if phase != "ready" || !installed("store-d", "flaky", "flaky") || reg.count("/flaky-1.0.0.tgz") != 2 {
		t.Fatalf("store-d %q, %d requests\n%s", phase, reg.count("/flaky-1.0.0.tgz"), log)
	}
	expect(log, "superbench: caches: npm: this bench's own cache, online (the store's fetch failed:")
	records, err := os.ReadDir(filepath.Join(store, payloadstore.State, "records"))
	if err != nil || len(records) != 1 {
		t.Fatalf("store records after a failed fetch: %v %v", records, err)
	}
	t.Log("STORE_FALLBACK_FAILED_FETCH")

	// A full store: the fetch runs out of room and the bench installs
	// online from its own cache. A tiny tmpfs stands in for the full quota.
	must(t, syscall.Mount("tmpfs", store, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0700,uid=0,gid=0,size=128k"))
	phase, log = prepare("store-e", "big")
	must(t, syscall.Unmount(store, syscall.MNT_DETACH))
	if phase != "ready" || !installed("store-e", "big", "big") {
		t.Fatalf("store-e %q\n%s", phase, log)
	}
	expect(log, "superbench: caches: npm: this bench's own cache, online (the store's fetch failed:")
	t.Log("STORE_FALLBACK_FULL_STORE")

	// Go: the helper sets the store's proxy chain only when the store's
	// module cache is the account's, and a member whose Go fetch failed
	// (no network here) keeps its own module cache for its stage.
	runAs(t, cache[0], cache[1], "/", "/bin/mkdir", "-m", "0750", filepath.Join(store, "go-mod", "cache"))
	runAs(t, cache[0], cache[1], "/", "/bin/mkdir", "-m", "0750", filepath.Join(store, "go-mod", "cache", "download"))
	phase, log = prepare("store-f", "gofail", "gohook")
	if phase != "ready" {
		t.Fatalf("store-f %q\n%s", phase, log)
	}
	expect(log, "superbench: caches: go: this bench's own cache, online (the store's fetch failed:")
	stageEnv := func(member string) string {
		raw, err := os.ReadFile(filepath.Join(p.DataRoot, "benches", "store-f", ".superbench-runtime", member, "home", "stage-env"))
		must(t, err)
		return string(raw)
	}
	proxy := "GOPROXY=" + payloadstore.GoProxy(p.DataRoot) + "\n"
	if strings.Contains(stageEnv("gofail"), "GOPROXY=") || !strings.Contains(stageEnv("gohook"), proxy) || !strings.Contains(stageEnv("gohook"), "GOFLAGS=-mod=readonly\n") {
		t.Fatalf("Go store variables: gofail\n%s\ngohook\n%s", stageEnv("gofail"), stageEnv("gohook"))
	}
	t.Log("STORE_GO_PROXY_FROM_HELPER")

	// A tampered store entry: npm's integrity check refuses it and the
	// install fails; nothing of it lands in the bench.
	content := filepath.Join(store, "npm", "_cacache", "content-v2")
	tampered := 0
	must(t, filepath.WalkDir(content, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			raw, err := os.ReadFile(path)
			must(t, err)
			if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
				must(t, os.WriteFile(path, append(raw, 'x'), 0))
				tampered++
			}
		}
		return err
	}))
	if tampered == 0 {
		t.Fatal("no store entry to tamper with")
	}
	phase, log = prepare("store-g", "api")
	if phase == "ready" || installed("store-g", "api", "dep") || reg.count("/dep-1.0.0.tgz") != 2 {
		t.Fatalf("a tampered store entry installed: %q\n%s", phase, log)
	}
	expect(log, "superbench: caches: npm: the host's shared package store (already in the store, offline)")
	if !strings.Contains(log, "EINTEGRITY") && !strings.Contains(log, "EACCES") {
		t.Fatalf("npm did not refuse the tampered entry:\n%s", log)
	}
	t.Log("STORE_TAMPERED_ENTRY_FAILS_INSTALL")
}
