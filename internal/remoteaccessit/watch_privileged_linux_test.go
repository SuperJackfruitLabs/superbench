//go:build linux && serviceidentityfixture

package remoteaccessit

// Opt-in root fixture (F10), run by scripts/check-identity-ci.py in private
// mount and network namespaces under a bounded cgroup. A watcher's stock ssh,
// sftp and scp reach a bench through the real door: remotessh, run by an
// unprivileged daemon uid with remotesession.Installed, which starts the
// installed helper through sudo in the connection's own watch scope (a
// delegated cgroup). This test binary is that helper and bench-sftp, copied
// to their fixed paths. Every write refusal below is the kernel's.
import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadexec"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotesession"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotesftp"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/serviceidentity"
)

const (
	installedHelper = "/usr/local/libexec/bench-payload"
	daemonMode      = "SUPERBENCH_WATCHER_FIXTURE_DAEMON"
	daemonAccount   = "sbwatchfixture"
	overlayMagic    = 0x794c7630
	fixtureKey      = "example"
)

var watcherPolicy = payloadpolicy.Policy{DaemonUID: 61021, DaemonGID: 61023, PayloadUID: 61022, PayloadGID: 61024}

// TestMain is also the installed helper (sudo runs it by its fixed path;
// its session's PID 1 stage re-executes it as "bench-payload"), the fixed
// bench-sftp, and the unprivileged daemon.
func TestMain(m *testing.M) {
	switch {
	case len(os.Args) == 1 && (os.Args[0] == installedHelper || os.Args[0] == "bench-payload"):
		os.Exit(benchPayload())
	case len(os.Args) == 1 && os.Args[0] == "bench-sftp":
		os.Exit(benchSFTP())
	case os.Getenv(daemonMode) == "1":
		os.Exit(watchDaemon())
	case os.Getenv(webDaemonMode) == "1":
		os.Exit(webDaemon())
	case os.Getenv(discardDaemonMode) == "1":
		os.Exit(discardDaemon())
	case os.Getenv(cachesDaemonMode) == "1":
		os.Exit(cachesDaemon())
	case os.Getenv(storeDaemonMode) == "1":
		os.Exit(storeDaemon())
	case os.Getenv(storeProbeMode) != "":
		os.Exit(storeProbe())
	}
	os.Exit(m.Run())
}

// benchPayload is cmd/bench-payload's main.
func benchPayload() int {
	var err error
	if os.Getpid() == 1 {
		err = payloadexec.SessionInit()
	} else if payloadexec.SessionStdin() {
		err = payloadexec.Session()
	} else {
		err = payloadexec.Exec() // Git and inspection frames, as the shipped helper
	}
	if err == nil {
		return 0
	}
	fmt.Fprintf(os.Stderr, "managed payload refused: %s\n", payloadexec.RefusalCode(err))
	return 1
}

// benchSFTP is cmd/bench-sftp's main.
func benchSFTP() int {
	if remotesftp.RefuseRoot(os.Getuid()) != nil || remotesftp.RefuseRoot(os.Geteuid()) != nil {
		return 1
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return 1
	}
	defer root.Close()
	if err := remotesftp.Serve(stdio{os.Stdin, os.Stdout}, root); err != nil {
		fmt.Fprintln(os.Stderr, "bench-sftp:", err)
		return 1
	}
	return 0
}

type stdio struct {
	io.Reader
	io.WriteCloser
}

// daemonConfig is what the root test hands the daemon on its stdin.
type daemonConfig struct {
	CA, Scopes, Root, LayoutID, PublicKey string
	Claims                                remoteca.Claims
	Policy                                []byte // a key list or issuers: also serve the credential user
}

type daemonReply struct {
	Certificate, HostKey, Address, Error string
	Sessions                             int64 // session rows, for a key-list fixture
}

// watchDaemon is benchd's door for one watcher, as the daemon uid: the real
// remotessh server and installed launcher, a fixed read admission and real
// watch scopes. It serves until its stdin closes.
func watchDaemon() int {
	syscall.Umask(0o077) // superbench.service's UMask
	in := bufio.NewReader(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	fail := func(err error) int { _ = out.Encode(daemonReply{Error: err.Error()}); return 1 }
	line, err := in.ReadBytes('\n')
	var c daemonConfig
	if err != nil || json.Unmarshal(line, &c) != nil {
		return fail(errors.New("no daemon configuration"))
	}
	auth, err := remoteca.Open(c.CA)
	if err != nil {
		return fail(err)
	}
	auth.AllowWatchers(true)
	issued, err := auth.IssueWatcher(c.PublicKey, c.Claims, time.Now())
	if err != nil {
		return fail(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail(err)
	}
	admit := func(got remoteca.Claims) (remotestate.Admission, error) {
		if got != c.Claims {
			return remotestate.Admission{}, remotestate.ErrRevoked
		}
		return remotestate.Admission{Key: fixtureKey, BenchID: got.BenchID, LayoutID: c.LayoutID, Root: c.Root, Claims: got, Access: "read"}, nil
	}
	audit := &memoryAudit{}
	cfg := remotessh.Config{Authority: auth, Admit: admit, Launcher: logged{remotesession.Installed{}}, Audit: audit, Registry: remotessh.NewRegistry(), Watch: &hostWatch{root: c.Scopes, open: map[string]execution.Execution{}}}
	keys, err := keyDoor(&cfg, auth, c)
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- remotessh.Serve(ctx, l, cfg) }()
	_ = out.Encode(daemonReply{Certificate: issued.Line, HostKey: auth.HostKeyLine(), Address: l.Addr().String()})
	daemonCommands(in, out, keys, audit)
	cancel()
	if err := <-done; err != nil {
		fmt.Fprintln(os.Stderr, "serve:", err)
		return 1
	}
	return 0
}

// logged reports why a session did not start, for the fixture's log.
type logged struct{ remotessh.Launcher }

func (l logged) Start(ctx context.Context, a remotestate.Admission, spec remotessh.SessionSpec, fds []*os.File) (remotessh.Process, error) {
	p, err := l.Launcher.Start(ctx, a, spec, fds)
	if err != nil {
		fmt.Fprintf(os.Stderr, "launch %s (%s in %s): %v\n", spec.Mode, a.Access, a.Execution.Kind, err)
	}
	return p, err
}

type memoryAudit struct {
	mu sync.Mutex
	n  int64
}

func (m *memoryAudit) SessionStarted(a remotestate.Admission, r remoteschema.SessionRecord) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.Access != a.Access {
		return 0, errors.New("a session without its admission's access")
	}
	m.n++
	return m.n, nil
}

func (m *memoryAudit) SessionEnded(int64, uint64, uint64, string) error { return nil }

// hostWatch opens real watch scopes in the delegated cgroup root.
type hostWatch struct {
	root string
	mu   sync.Mutex
	open map[string]execution.Execution
}

func (h *hostWatch) OpenWatch(a remotestate.Admission, _ uint64) (remotestate.Admission, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return remotestate.Admission{}, err
	}
	id := hex.EncodeToString(raw)
	identity, err := execution.Host{}.Create(h.root, id)
	if err != nil {
		return remotestate.Admission{}, err
	}
	a.Execution = execution.Execution{ID: id, Root: h.root, BootID: identity.BootID, HostID: identity.HostID, Phase: "running", Kind: remotestate.KindWatch}
	h.mu.Lock()
	h.open[id] = a.Execution
	h.mu.Unlock()
	return a, nil
}

func (h *hostWatch) CloseWatch(id string) error {
	h.mu.Lock()
	e, ok := h.open[id]
	delete(h.open, id)
	h.mu.Unlock()
	if !ok {
		return nil
	}
	return execution.Host{}.Fence(&e)
}

func guardNamespaces(t *testing.T) {
	t.Helper()
	if os.Getuid() != 0 || os.Geteuid() != 0 || os.Getenv("SUPERBENCH_IDENTITY_FIXTURE") != "1" {
		t.Fatal("explicit root identity fixture required")
	}
	pid, err := os.Readlink("/proc/self/ns/pid")
	initial, initialErr := os.Readlink("/proc/1/ns/pid")
	if err != nil || initialErr != nil || pid != initial {
		t.Fatal("fixture requires original PID namespace")
	}
	for _, kind := range []string{"mnt", "net"} {
		expected := os.Getenv("SUPERBENCH_IDENTITY_ORIGINAL_" + strings.ToUpper(kind))
		original, err := os.Readlink("/proc/1/ns/" + kind)
		current, currentErr := os.Readlink("/proc/self/ns/" + kind)
		if err != nil || currentErr != nil || expected != original || !strings.HasPrefix(original, kind+":[") || current == original {
			t.Fatalf("private %s namespace not proven", kind)
		}
	}
}

type watcherFixture struct {
	t                    *testing.T
	p                    payloadpolicy.Policy
	bench, admin, client string
	head                 string
	user, host, port     string
	daemon               *exec.Cmd
	daemonIn             io.WriteCloser
	daemonErr            *lockedBuffer
	daemonOut            *json.Decoder
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func randomHex(t *testing.T) string {
	raw := make([]byte, 16)
	_, err := rand.Read(raw)
	must(t, err)
	return hex.EncodeToString(raw)
}

func node(t *testing.T, path string) payloadexec.Node {
	var st syscall.Stat_t
	must(t, syscall.Stat(path, &st))
	return payloadexec.Node{Device: uint64(st.Dev), Inode: st.Ino}
}

// mkdir makes path owned by uid:gid with mode. Everything the fixture
// makes is on its private tmpfs mounts, which its cleanups unmount.
func mkdir(t *testing.T, path string, uid, gid uint32, mode os.FileMode) {
	t.Helper()
	must(t, os.Mkdir(path, mode))
	must(t, os.Chown(path, int(uid), int(gid)))
	must(t, os.Chmod(path, mode))
}

func write(t *testing.T, path string, raw []byte, uid, gid uint32, mode os.FileMode) {
	t.Helper()
	must(t, os.WriteFile(path, raw, mode))
	must(t, os.Chown(path, int(uid), int(gid)))
	must(t, os.Chmod(path, mode))
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	must(t, err)
	_, err = file.WriteString(line + "\n")
	must(t, errors.Join(err, file.Close()))
}

// installedWatcher lays out the installed world in this test's private
// namespaces: a private /etc overlay (fixed policy and registry, the daemon
// account and its sudo rule), the fixed helper and bench-sftp, one bench
// whose member is a Git repository as bootstrap makes it, a delegated cgroup
// root, and the daemon serving the watcher's door, and the credential user
// under remote's policy for the client key and bench when it is set.
func installedWatcher(t *testing.T, remote func(publicKey, benchID string) []byte) *watcherFixture {
	f, base, layoutID := installedWorld(t)
	f.startDaemon(filepath.Join(base, "daemon"), layoutID, remote)
	return f
}

// installedWorld is installedWatcher without the daemon: the installed
// world, its base directory and the bench's layout ID.
func installedWorld(t *testing.T) (*watcherFixture, string, string) {
	guardNamespaces(t) // Before any mount, file or child.
	cgroupRoot := os.Getenv("SUPERBENCH_EXECUTION_CGROUP_ROOT")
	if !strings.HasPrefix(cgroupRoot, "/sys/fs/cgroup/superbench-identity-ci-") {
		t.Fatal("the identity CI cgroup is required")
	}
	for _, tool := range []string{"/usr/bin/sudo", "/usr/bin/git", "ssh", "scp", "sftp", "ssh-keygen", "ip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required: %v", tool, err)
		}
	}
	must(t, syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""))
	// Roots may not live under shared scratch, which every session covers.
	must(t, syscall.Mount("tmpfs", "/mnt", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0755,size=64m"))
	t.Cleanup(func() { must(t, syscall.Unmount("/mnt", syscall.MNT_DETACH)) })
	base, err := os.MkdirTemp("/mnt", "superbench-watcher-fixture-")
	must(t, err)
	must(t, os.Chmod(base, 0755))
	f := &watcherFixture{t: t, p: watcherPolicy, client: filepath.Join(base, "client")}
	p := &f.p
	daemon, payload := [2]uint32{p.DaemonUID, p.DaemonGID}, [2]uint32{p.PayloadUID, p.PayloadGID}
	delegated := filepath.Join(cgroupRoot, randomHex(t))
	p.DataRoot, p.StateRoot, p.CgroupRoot = filepath.Join(base, "data"), filepath.Join(base, "state"), delegated

	// A private /etc: every write below lands in the overlay's tmpfs upper,
	// never the host's /etc. Refuse to write unless the overlay is in place.
	mkdir(t, filepath.Join(base, "etc-upper"), 0, 0, 0755)
	mkdir(t, filepath.Join(base, "etc-work"), 0, 0, 0755)
	must(t, syscall.Mount("overlay", "/etc", "overlay", 0, "lowerdir=/etc,upperdir="+filepath.Join(base, "etc-upper")+",workdir="+filepath.Join(base, "etc-work")))
	t.Cleanup(func() { must(t, syscall.Unmount("/etc", syscall.MNT_DETACH)) })
	var sfs syscall.Statfs_t
	if err := syscall.Statfs("/etc", &sfs); err != nil || sfs.Type != overlayMagic {
		t.Fatalf("/etc is not the private overlay (%v, type %#x)", err, sfs.Type)
	}
	must(t, os.MkdirAll("/etc/superbench", 0755))
	must(t, syscall.Mount("tmpfs", "/etc/superbench", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0755,size=1m"))
	t.Cleanup(func() { must(t, syscall.Unmount("/etc/superbench", syscall.MNT_DETACH)) })
	appendLine(t, "/etc/passwd", fmt.Sprintf("%s:x:%d:%d::/nonexistent:/usr/sbin/nologin", daemonAccount, p.DaemonUID, p.DaemonGID))
	appendLine(t, "/etc/group", fmt.Sprintf("%s:x:%d:", daemonAccount, p.DaemonGID))
	// sudo's PAM account check needs a shadow entry: a fixture-only shadow
	// file with only this account (no password) is bound over /etc/shadow.
	shadow := filepath.Join(base, "shadow")
	write(t, shadow, []byte(fmt.Sprintf("%s:!:%d::::::\n", daemonAccount, time.Now().Unix()/86400)), 0, 0, 0600)
	must(t, syscall.Mount(shadow, "/etc/shadow", "", syscall.MS_BIND, ""))
	t.Cleanup(func() { must(t, syscall.Unmount("/etc/shadow", syscall.MNT_DETACH)) })
	// The shipped rule (deploy/linux/superbench.sudoers) for the fixture's account.
	write(t, "/etc/sudoers.d/zz-superbench-watcher-fixture", []byte("Defaults!"+installedHelper+" !use_pty\n"+daemonAccount+" ALL=(root) NOPASSWD: "+installedHelper+" \"\"\n"), 0, 0, 0440)

	must(t, syscall.Mount("tmpfs", "/usr/local/libexec", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0755,size=256m"))
	t.Cleanup(func() { must(t, syscall.Unmount("/usr/local/libexec", syscall.MNT_DETACH)) })
	self, err := os.ReadFile("/proc/self/exe")
	must(t, err)
	write(t, installedHelper, self, 0, 0, 0755)
	write(t, "/usr/local/libexec/bench-sftp", self, 0, 0, 0755)

	// The bench, as install and bootstrap leave it.
	mkdir(t, p.DataRoot, daemon[0], daemon[1], 0700)
	mkdir(t, p.StateRoot, daemon[0], daemon[1], 0700)
	benches := filepath.Join(p.DataRoot, "benches")
	mkdir(t, benches, daemon[0], daemon[1], 0700)
	f.bench = filepath.Join(benches, fixtureKey)
	mkdir(t, f.bench, payload[0], payload[1], 0700)
	for _, name := range []string{".superbench-git", ".superbench-runtime", ".superbench-runtime/.root", ".superbench-runtime/.root/home", ".superbench-runtime/.root/tmp", "api", ".superbench-git/api", ".superbench-runtime/api", ".superbench-runtime/api/home", ".superbench-runtime/api/tmp"} {
		mkdir(t, filepath.Join(f.bench, name), payload[0], payload[1], 0700)
	}
	write(t, filepath.Join(f.bench, "hello"), []byte("visible\n"), payload[0], payload[1], 0644)
	f.admin = filepath.Join(f.bench, ".superbench-git", "api")
	f.head = f.repository()
	registry, err := serviceidentity.ForPolicy(*p)
	must(t, err)
	layoutID := randomHex(t)
	l := payloadexec.Layout{Version: payloadexec.LayoutVersion, Key: fixtureKey, ID: layoutID, PolicyDigest: registry.PolicySHA256, Root: node(t, f.bench),
		RootHome: node(t, filepath.Join(f.bench, ".superbench-runtime/.root/home")), RootTemp: node(t, filepath.Join(f.bench, ".superbench-runtime/.root/tmp")),
		Members: []payloadexec.LayoutMember{{Name: "api", Checkout: node(t, filepath.Join(f.bench, "api")), Admin: node(t, f.admin), Home: node(t, filepath.Join(f.bench, ".superbench-runtime/api/home")), Temp: node(t, filepath.Join(f.bench, ".superbench-runtime/api/tmp"))}}}
	raw, err := l.Bytes(*p)
	must(t, err)
	layouts := filepath.Join(p.StateRoot, "payload-layouts")
	mkdir(t, layouts, daemon[0], daemon[1], 0700)
	write(t, filepath.Join(layouts, fixtureKey+".json"), raw, daemon[0], daemon[1], 0600)

	// The delegated cgroup root: the daemon owns it, as systemd delegates
	// superbench.service's, and runs in its own child of it.
	must(t, os.Mkdir(delegated, 0755))
	t.Cleanup(func() {
		if err := os.Remove(delegated); err != nil {
			t.Errorf("delegated cgroup root: %v (a watch scope left?)", err)
		}
	})
	for _, name := range []string{"", "cgroup.procs", "cgroup.threads", "cgroup.subtree_control"} {
		must(t, os.Chown(filepath.Join(delegated, name), int(daemon[0]), int(daemon[1])))
	}
	policy, err := p.Bytes()
	must(t, err)
	public, err := registry.Bytes()
	must(t, err)
	write(t, payloadpolicy.FixedPolicy, policy, 0, 0, 0600)
	write(t, serviceidentity.FixedRegistry, public, 0, 0, 0644)
	syscall.Umask(0o077)

	// sudo admits the daemon uid to the helper, and the helper is reached.
	probe := exec.Command("/usr/bin/sudo", "-n", "--", installedHelper)
	probe.Dir, probe.Env = "/", []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	probe.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: p.DaemonUID, Gid: p.DaemonGID, Groups: []uint32{}}}
	if out, _ := probe.CombinedOutput(); !strings.Contains(string(out), "managed payload refused: ") {
		t.Fatalf("sudo did not reach the helper as the daemon uid: %s", out)
	}
	if out, err := exec.Command("ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
		t.Fatalf("ip link set lo up: %v %s", err, out)
	}
	return f, base, layoutID
}

// repository makes the member a Git repository as bootstrap does: Git above
// the payload (root), the checkout's .git a gitfile naming its admin
// directory, then the tree handed to the payload user.
func (f *watcherFixture) repository() string {
	t, checkout, p := f.t, filepath.Join(f.bench, "api"), f.p
	write(t, filepath.Join(checkout, "f"), []byte("member file\n"), p.PayloadUID, p.PayloadGID, 0644)
	git := func(args ...string) string {
		cmd := exec.Command("/usr/bin/git", append([]string{"-c", "safe.directory=*", "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		cmd.Dir = checkout
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "LANG=C.UTF-8"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--template=", "--separate-git-dir", f.admin, checkout)
	git("add", "f")
	git("commit", "-q", "-m", "fixture")
	head := git("rev-parse", "HEAD")
	for _, dir := range []string{checkout, f.admin} {
		must(t, filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Lchown(path, int(p.PayloadUID), int(p.PayloadGID))
		}))
	}
	// Stale stat data: a status that took the optional index lock would
	// refresh and rewrite the index.
	info, err := os.Stat(filepath.Join(checkout, "f"))
	must(t, err)
	must(t, os.Chtimes(filepath.Join(checkout, "f"), info.ModTime().Add(-time.Hour), info.ModTime().Add(-time.Hour)))
	return head
}

// startDaemon runs this binary as the daemon uid in its own child of the
// delegated root, and takes the watcher certificate it issues.
func (f *watcherFixture) startDaemon(state, layoutID string, remote func(publicKey, benchID string) []byte) {
	t, p := f.t, f.p
	mkdir(t, state, p.DaemonUID, p.DaemonGID, 0700)
	mkdir(t, f.client, 0, 0, 0700)
	key := filepath.Join(f.client, "key")
	keygen := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "watcher", "-f", key)
	if out, err := keygen.CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	public, err := os.ReadFile(key + ".pub")
	must(t, err)
	group := execution.Execution{Root: p.CgroupRoot, ID: randomHex(t)}
	must(t, os.Mkdir(filepath.Join(group.Root, group.ID), 0755))
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(group.Root, group.ID)); err != nil {
			t.Errorf("daemon cgroup: %v", err)
		}
	})
	f.daemonErr = &lockedBuffer{}
	cmd := exec.Command("/proc/self/exe")
	cmd.Dir, cmd.Env, cmd.Stderr = "/", []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", daemonMode + "=1"}, f.daemonErr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: p.DaemonUID, Gid: p.DaemonGID, Groups: []uint32{}}, Setpgid: true}
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, execution.Host{}.Start(cmd, &group))
	f.daemon, f.daemonIn = cmd, in
	t.Cleanup(f.stopDaemon)
	claims := remoteca.Claims{BenchID: randomHex(t), Mode: "read", GrantID: randomHex(t), Principal: "agentpod:watcher"}
	c := daemonConfig{CA: filepath.Join(state, "remote"), Scopes: p.CgroupRoot, Root: f.bench, LayoutID: layoutID, PublicKey: strings.TrimSpace(string(public)), Claims: claims}
	if remote != nil {
		c.Policy = remote(c.PublicKey, claims.BenchID)
	}
	config, err := json.Marshal(c)
	must(t, err)
	_, err = in.Write(append(config, '\n'))
	must(t, err)
	var reply daemonReply
	f.daemonOut = json.NewDecoder(out)
	if err := f.daemonOut.Decode(&reply); err != nil || reply.Error != "" {
		t.Fatalf("daemon: %v %s %s", err, reply.Error, f.daemonErr.String())
	}
	f.user = remoteca.Principal(claims.BenchID)
	f.host, f.port, err = net.SplitHostPort(reply.Address)
	must(t, err)
	write(t, key+"-cert.pub", []byte(reply.Certificate+"\n"), 0, 0, 0600)
	write(t, filepath.Join(f.client, "known_hosts"), []byte("["+f.host+"]:"+f.port+" "+reply.HostKey+"\n"), 0, 0, 0600)
}

func (f *watcherFixture) stopDaemon() {
	_ = f.daemonIn.Close()
	done := make(chan error, 1)
	go func() { done <- f.daemon.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			f.t.Errorf("daemon exit: %v %s", err, f.daemonErr.String())
		}
	case <-time.After(20 * time.Second):
		_ = syscall.Kill(-f.daemon.Process.Pid, syscall.SIGKILL)
		<-done
		f.t.Errorf("daemon did not stop: %s", f.daemonErr.String())
	}
	f.t.Logf("daemon log:\n%s", f.daemonErr.String())
}

func (f *watcherFixture) options() []string {
	return []string{"-F", "/dev/null", "-i", filepath.Join(f.client, "key"), "-o", "CertificateFile=" + filepath.Join(f.client, "key-cert.pub"), "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none",
		"-o", "UserKnownHostsFile=" + filepath.Join(f.client, "known_hosts"), "-o", "StrictHostKeyChecking=yes", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}
}

// run runs a stock client to completion: its output and exit code.
func (f *watcherFixture) run(stdin string, bin string, args ...string) (string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = f.client, []string{"HOME=" + f.client, "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}, strings.NewReader(stdin)
	out, _ := cmd.CombinedOutput()
	if ctx.Err() != nil {
		f.t.Fatalf("%s %v timed out: %s", bin, args, out)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func (f *watcherFixture) ssh(command string) (string, int) {
	return f.run("", "ssh", append(f.options(), "-p", f.port, f.user+"@"+f.host, command)...)
}

// digest hashes every name, type, mode, owner, size, mtime, ctime, link
// target and content under the bench (never atime, which reads change).
func (f *watcherFixture) digest() string {
	h := sha256.New()
	must(f.t, filepath.WalkDir(f.bench, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st syscall.Stat_t
		if err := syscall.Lstat(path, &st); err != nil {
			return err
		}
		rel, _ := filepath.Rel(f.bench, path)
		fmt.Fprintf(h, "%q %o %d %d %d %d.%d %d.%d\n", rel, st.Mode, st.Uid, st.Gid, st.Size, st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec)
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFREG:
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			h.Write(raw)
		case syscall.S_IFLNK:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "-> %q\n", target)
		}
		return nil
	}))
	return hex.EncodeToString(h.Sum(nil))
}

func (f *watcherFixture) unchanged(before, what string) {
	f.t.Helper()
	if after := f.digest(); after != before {
		f.t.Fatalf("%s changed the bench: %s -> %s\ndaemon: %s", what, before, after, f.daemonErr.String())
	}
}

func TestInstalledWatcherWritesRefused(t *testing.T) {
	f := installedWatcher(t, nil)
	before := f.digest()

	// ssh: every write is the kernel's EROFS.
	script := strings.Join([]string{
		`w() { "$@" </dev/null 2>&1 | sed "s/^/WRITE $1 /"; echo "WRITE_EXIT $1 ${PIPESTATUS[0]}"; }`,
		`w touch x`, `w rm api/f`, `w mv hello hello2`, `w mkdir d`, `w chmod 600 hello`,
		`w git -C api -c user.name=w -c user.email=w@example.invalid commit --allow-empty -q -m watcher`,
		`echo "UID=$(id -u)"`,
	}, "\n")
	out, code := f.ssh(script)
	t.Logf("watcher ssh (exit %d):\n%s", code, out)
	for _, command := range []string{"touch", "rm", "mv", "mkdir", "chmod", "git"} {
		refused := false
		for _, line := range strings.Split(out, "\n") {
			refused = refused || strings.HasPrefix(line, "WRITE "+command+" ") && strings.Contains(line, "Read-only file system")
		}
		if !refused || strings.Contains(out, "WRITE_EXIT "+command+" 0\n") {
			t.Fatalf("%s was not refused by the kernel:\n%s\ndaemon: %s", command, out, f.daemonErr.String())
		}
	}
	if code != 0 || !strings.Contains(out, "UID="+strconv.Itoa(int(f.p.PayloadUID))+"\n") {
		t.Fatalf("the watcher's session (exit %d) did not run as the payload uid:\n%s", code, out)
	}
	f.unchanged(before, "the watcher's ssh")
	t.Log("WATCHER_SSH_WRITES_EROFS")

	// sftp: put, mkdir and rename fail; get works.
	local := filepath.Join(f.client, "local")
	write(t, local, []byte("from the watcher\n"), 0, 0, 0600)
	sftp := func(batch string) (string, int) {
		return f.run(batch+"\n", "sftp", append(f.options(), "-P", f.port, "-b", "-", f.user+"@"+f.host)...)
	}
	for _, batch := range []string{"put " + local + " put-new", "mkdir d", "rename hello hello2"} {
		if out, code := sftp(batch); code == 0 {
			t.Fatalf("sftp %q succeeded:\n%s", batch, out)
		} else {
			t.Logf("sftp %q (exit %d): %s", batch, code, out)
		}
	}
	got := filepath.Join(f.client, "got")
	if out, code := sftp("get hello " + got); code != 0 {
		t.Fatalf("sftp get (exit %d): %s\ndaemon: %s", code, out, f.daemonErr.String())
	}
	if raw, err := os.ReadFile(got); err != nil || string(raw) != "visible\n" {
		t.Fatalf("sftp get read %q: %v", raw, err)
	}
	f.unchanged(before, "the watcher's sftp")
	t.Log("WATCHER_SFTP_WRITES_REFUSED")

	// scp to the bench fails and leaves nothing.
	if out, code := f.run("", "scp", append(f.options(), "-P", f.port, local, f.user+"@"+f.host+":api/uploaded")...); code == 0 {
		t.Fatalf("scp to the bench succeeded:\n%s", out)
	} else {
		t.Logf("scp (exit %d): %s", code, out)
	}
	if _, err := os.Lstat(filepath.Join(f.bench, "api", "uploaded")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scp left a file: %v", err)
	}
	f.unchanged(before, "the watcher's scp")
	t.Log("WATCHER_SCP_REFUSED")

	// Git reads work and take no lock.
	out, code = f.ssh(`git -C api status --porcelain; echo "STATUS_EXIT=$?"; echo "HEAD=$(git -C api log -1 --format=%H)"; git -C api log -1 >/dev/null; echo "LOG_EXIT=$?"; echo "LOCKS=$GIT_OPTIONAL_LOCKS"`)
	t.Logf("watcher git (exit %d):\n%s", code, out)
	for _, want := range []string{"STATUS_EXIT=0\n", "HEAD=" + f.head + "\n", "LOG_EXIT=0\n", "LOCKS=0\n"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("watcher git reads: missing %q:\n%s", want, out)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.admin, "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("git status left an index lock: %v", err)
	}
	f.unchanged(before, "the watcher's git reads")
	t.Log("WATCHER_GIT_READS_WORK")
}
