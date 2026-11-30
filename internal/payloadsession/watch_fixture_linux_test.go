//go:build linux && serviceidentityfixture

package payloadsession_test

// Opt-in root fixture for a watcher's session (Access "read"), run by
// scripts/check-identity-ci.py like TestInstalledRemoteSessionFixture. The
// real payloadexec.Session runs with a read frame; every proof below is the
// kernel's: the bench is a read-only bind the payload cannot remount.
import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadsession"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadwire"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotesftp"
)

// serveSFTP is the real bench-sftp, as cmd/bench-sftp runs it.
func serveSFTP() int {
	if remotesftp.RefuseRoot(os.Getuid()) != nil || remotesftp.RefuseRoot(os.Geteuid()) != nil {
		return 1
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return 1
	}
	defer root.Close()
	if err := remotesftp.Serve(sftpStdio{os.Stdin, os.Stdout}, root); err != nil {
		fmt.Fprintln(os.Stderr, "bench-sftp:", err)
		return 1
	}
	return 0
}

type sftpStdio struct {
	io.Reader
	io.WriteCloser
}

func TestInstalledWatchSessionFixture(t *testing.T) {
	f := installedFixture(t)
	head := f.watchedRepository()
	before := f.treeDigest()
	f.proveWatchSession(head)
	if after := f.treeDigest(); after != before {
		t.Fatalf("the watcher changed the bench: %s -> %s", before, after)
	}
	t.Log("WATCH_WRITES_REFUSED_BY_KERNEL")
	f.proveWatchSFTP()
	if after := f.treeDigest(); after != before {
		t.Fatalf("the watcher's SFTP changed the bench: %s -> %s", before, after)
	}
	t.Log("WATCH_SFTP_WRITE_FAILS")
	f.proveWriterStillWritable()
	f.proveWatcherNoNetwork()
}

func (f *fixture) benchRoot() string { return filepath.Join(f.p.DataRoot, "benches", "example") }

// watchedRepository makes the member a Git repository the way bootstrap
// materializes one: the checkout's .git is a gitfile naming its own admin
// directory, <bench>/.superbench-git/<member>, by absolute path. Like bootstrap
// (the daemon, which alone can reach the data root) the fixture's Git runs
// above the payload, here as root, and the tree is then handed to the payload
// user, as the handoff does. The commit is one file, and the index's stat
// data is stale, so a status without GIT_OPTIONAL_LOCKS=0 would want to
// refresh and rewrite it.
func (f *fixture) watchedRepository() string {
	t, root := f.t, f.benchRoot()
	checkout, admin := filepath.Join(root, "api"), f.memberAdmin()
	f.write(filepath.Join(checkout, "f"), []byte("member file\n"), int(f.p.PayloadUID), int(f.p.PayloadGID), 0644)
	// Before the exact cleanup, which removes the checkout and admin dirs.
	t.Cleanup(func() {
		_ = os.Remove(filepath.Join(checkout, ".git"))
		entries, _ := os.ReadDir(admin)
		for _, e := range entries {
			_ = os.RemoveAll(filepath.Join(admin, e.Name()))
		}
	})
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
	git("init", "-q", "--template=", "--separate-git-dir", admin, checkout)
	git("add", "f")
	git("commit", "-q", "-m", "fixture")
	head := git("rev-parse", "HEAD")
	if gitfile, err := os.ReadFile(filepath.Join(checkout, ".git")); err != nil || string(gitfile) != "gitdir: "+admin+"\n" {
		t.Fatalf("the member's gitfile is %q: %v", gitfile, err)
	}
	if common := git("rev-parse", "--path-format=absolute", "--git-common-dir"); common != admin {
		t.Fatalf("the member's admin is %s, want %s", common, admin)
	}
	// The handoff: every node bootstrap made is the payload user's.
	for _, dir := range []string{checkout, admin} {
		must(t, filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Lchown(path, int(f.p.PayloadUID), int(f.p.PayloadGID))
		}))
	}
	stale := filepath.Join(checkout, "f")
	info, err := os.Stat(stale)
	must(t, err)
	must(t, os.Chtimes(stale, info.ModTime().Add(-3600e9), info.ModTime().Add(-3600e9)))
	return head
}

// memberAdmin is the member's own Git admin directory, as bootstrap places it.
func (f *fixture) memberAdmin() string {
	return filepath.Join(f.benchRoot(), ".superbench-git", "api")
}

// treeDigest hashes every name, type, mode, owner, size, mtime, ctime, link
// target and file content under the bench (never atime, which reads change).
func (f *fixture) treeDigest() string {
	t, root := f.t, f.benchRoot()
	h := sha256.New()
	must(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st syscall.Stat_t
		if err := syscall.Lstat(path, &st); err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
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

// proveWatchSession runs a read exec session over pipes and observes it from
// inside (its shell) and outside (root, while it waits on stdin).
func (f *fixture) proveWatchSession(head string) {
	t, data, state := f.t, f.p.DataRoot, f.p.StateRoot
	script := strings.Join([]string{
		`w() { "$@" </dev/null 2>&1 | sed "s/^/WRITE $1 /"; echo "WRITE_EXIT $1 ${PIPESTATUS[0]}"; }`,
		`echo "MOUNT_OPTIONS=$(findmnt -no OPTIONS "$PWD")"`,
		`w touch x`,
		`w rm api/f`,
		`w mv hello hello2`,
		`w chmod 600 hello`,
		`w mkdir d`,
		`w git -C api -c user.name=w -c user.email=w@example.invalid commit --allow-empty -q -m watcher`,
		`echo "LOCKS=$GIT_OPTIONAL_LOCKS"`,
		`echo "HEAD=$(git -C api log -1 --format=%H)"`,
		`git -C api status --porcelain 2>&1 | sed 's/^/STATUS /'; echo "STATUS_EXIT=${PIPESTATUS[0]}"`,
		`test -e ` + f.memberAdmin() + `/index.lock && echo INDEX_LOCK_LEFT`,
		`mount -o remount,rw "$PWD" 2>&1 | sed 's/^/REMOUNT /'; echo "REMOUNT_EXIT=${PIPESTATUS[0]}"`,
		`mount -o remount,bind,rw "$PWD" 2>&1 | sed 's/^/REMOUNT /'; echo "REMOUNT_BIND_EXIT=${PIPESTATUS[0]}"`,
		`unshare -Urm mount -o remount,rw "$PWD" 2>&1 | sed 's/^/REMOUNT_NS /'; echo "REMOUNT_NS_EXIT=${PIPESTATUS[0]}"`,
		`touch after-remount 2>&1 | sed 's/^/AFTER_REMOUNT /'`,
		`echo "MOUNT_AFTER=$(findmnt -no OPTIONS "$PWD")"`,
		`echo "DATA=$(ls -A ` + data + ` | tr '\n' ' ')"`,
		`echo "BENCHES=$(ls -A ` + data + `/benches | tr '\n' ' ')"`,
		`echo "STATE=$(ls -A ` + state + ` | tr '\n' ' ')"`,
		`test -e ` + data + `/benches/other/secret && echo OTHER_VISIBLE`,
		`echo "HELLO=$(cat hello)"`,
		`echo "CWD=$(stat -c '%d:%i' .)"`,
		`echo "HOME=$HOME TMPDIR=$TMPDIR"`,
		`touch "$HOME/x" && echo HOME_WRITABLE`,
		`test -e x && echo HOME_IN_BENCH`,
		`echo READY`,
		`read -r line`,
		`echo DONE`,
	}, "\n")
	in, out, errOut := f.pipe(), f.pipe(), f.pipe()
	s := f.launch(payloadwire.SessionRequest{Mode: "exec", Command: script, Access: "read"}, []*os.File{in[0], out[1], errOut[1]})
	closeFiles(in[0], out[1], errOut[1])
	stderr := make(chan string, 1)
	go func() { raw, _ := io.ReadAll(errOut[0]); stderr <- string(raw) }()
	lines := bufio.NewReader(out[0])
	var seen []string
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatalf("watch session ended before READY: %v %q\ncontrol: %q\nhelper: %s\nsession stderr: %s", err, seen, s.controlOutput(), s.helperErr(), <-stderr)
		}
		if line = strings.TrimSuffix(line, "\n"); line == "READY" {
			break
		}
		seen = append(seen, line)
	}
	if control := s.controlOutput(); control != payloadwire.ExecReached {
		t.Fatalf("control socket: %q", control)
	}
	// Outside: the shell's bench, through its own cwd in its namespace, is a
	// read-only mount (statfs ST_RDONLY), and its environment is the watcher's.
	procs, err := os.ReadFile(filepath.Join(f.scope.Root, f.scope.ID, "cgroup.procs"))
	must(t, err)
	pid := ""
	for _, candidate := range strings.Fields(string(procs)) {
		if comm, _ := os.ReadFile("/proc/" + candidate + "/comm"); string(comm) == "bash\n" {
			pid = candidate
		}
	}
	if pid == "" {
		t.Fatalf("no shell in the scope: %s", procs)
	}
	cwd, err := os.Open("/proc/" + pid + "/cwd")
	must(t, err)
	var sfs syscall.Statfs_t
	must(t, syscall.Fstatfs(int(cwd.Fd()), &sfs))
	var cst syscall.Stat_t
	must(t, syscall.Fstat(int(cwd.Fd()), &cst))
	closeFiles(cwd)
	environ, err := os.ReadFile("/proc/" + pid + "/environ")
	must(t, err)
	env := strings.Split(strings.TrimSuffix(string(environ), "\x00"), "\x00")
	slices.Sort(env)
	closeFiles(in[1])
	if rest, _ := io.ReadAll(lines); !strings.Contains(string(rest), "DONE") {
		t.Fatalf("watch session did not finish: %q", rest)
	}
	if err := s.wait(); err != nil {
		t.Fatalf("watch session exit: %v\nstderr: %s", err, <-stderr)
	}
	observed := strings.Join(seen, "\n")
	t.Logf("watch session observed:\n%s\nstderr: %s\nenv: %v", observed, <-stderr, env)
	has := func(line string) bool { return slices.Contains(seen, line) }
	options := func(prefix string) []string {
		for _, line := range seen {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				return strings.Split(rest, ",")
			}
		}
		return nil
	}
	if !slices.Contains(options("MOUNT_OPTIONS="), "ro") || sfs.Flags&1 == 0 /* ST_RDONLY */ || cst.Dev != f.bench.Dev || cst.Ino != f.bench.Ino {
		t.Fatalf("the watcher's bench is not a read-only mount (statfs flags %#x):\n%s", sfs.Flags, observed)
	}
	t.Log("WATCH_ROOT_MOUNT_READ_ONLY")
	for _, command := range []string{"touch", "rm", "mv", "chmod", "mkdir", "git"} {
		refused := false
		for _, line := range seen {
			if strings.HasPrefix(line, "WRITE "+command+" ") && strings.Contains(line, "Read-only file system") {
				refused = true
			}
		}
		if !refused || has("WRITE_EXIT "+command+" 0") {
			t.Fatalf("%s was not refused by the kernel:\n%s", command, observed)
		}
	}
	// WATCH_WRITES_REFUSED_BY_KERNEL is logged once the tree digest matches.
	if !has("LOCKS=0") || !has("HEAD="+head) || !has("STATUS_EXIT=0") || has("INDEX_LOCK_LEFT") {
		t.Fatalf("Git reads failed in the watcher's session:\n%s", observed)
	}
	if _, err := os.Lstat(filepath.Join(f.memberAdmin(), "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("git status left an index lock: %v", err)
	}
	t.Log("WATCH_GIT_READS_WORK")
	if has("REMOUNT_EXIT=0") || has("REMOUNT_BIND_EXIT=0") || has("REMOUNT_NS_EXIT=0") || !has("AFTER_REMOUNT touch: cannot touch 'after-remount': Read-only file system") || !slices.Contains(options("MOUNT_AFTER="), "ro") {
		t.Fatalf("the watcher remounted its bench writable:\n%s", observed)
	}
	t.Log("WATCH_CANNOT_REMOUNT_WRITABLE")
	if !has("DATA=benches ") || !has("BENCHES=example ") || !has("STATE=") || has("OTHER_VISIBLE") || !has("HELLO=visible") || !has(fmt.Sprintf("CWD=%d:%d", f.bench.Dev, f.bench.Ino)) {
		t.Fatalf("the watcher's namespace showed more than its bench:\n%s", observed)
	}
	t.Log("WATCH_SHOWS_ONLY_ITS_BENCH")
	want := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0", "HOME=/tmp", "LANG=C.UTF-8", "PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=/tmp"}
	if !has("HOME=/tmp TMPDIR=/tmp") || !has("HOME_WRITABLE") || has("HOME_IN_BENCH") || !slices.Equal(env, want) {
		t.Fatalf("the watcher's home is not its private /tmp (env %v):\n%s", env, observed)
	}
	if _, err := os.Lstat(filepath.Join(f.benchRoot(), "x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the watcher's home write reached the bench: %v", err)
	}
	t.Log("WATCH_HOME_IS_PRIVATE_TMP")
}

// proveWatchSFTP drives the real bench-sftp in a read session: every write
// gets an SFTP failure status (the kernel's EROFS), and a get still works.
func (f *fixture) proveWatchSFTP() {
	t := f.t
	in, out, errOut := f.pipe(), f.pipe(), f.pipe()
	s := f.launch(payloadwire.SessionRequest{Mode: "sftp", Access: "read"}, []*os.File{in[0], out[1], errOut[1]})
	closeFiles(in[0], out[1], errOut[1])
	go func() { _, _ = io.Copy(io.Discard, errOut[0]) }()
	if control := s.controlOutput(); control != payloadwire.ExecReached {
		t.Fatalf("sftp control socket: %q\nhelper: %s", control, s.helperErr())
	}
	client, err := sftp.NewClientPipe(out[0], in[1])
	if err != nil {
		t.Fatalf("sftp client: %v", err)
	}
	refused := func(name string, err error) {
		var status *sftp.StatusError
		if !errors.As(err, &status) {
			t.Fatalf("sftp %s was not refused with a failure status: %v", name, err)
		}
		t.Logf("sftp %s: %v", name, err)
	}
	_, err = client.Create("put")
	refused("put (create)", err)
	_, err = client.OpenFile("hello", os.O_WRONLY|os.O_TRUNC)
	refused("put (overwrite)", err)
	refused("mkdir", client.Mkdir("d"))
	refused("rename", client.Rename("hello", "hello2"))
	refused("posix-rename", client.PosixRename("hello", "hello2"))
	refused("remove", client.Remove("hello"))
	refused("chmod", client.Chmod("hello", 0600))
	file, err := client.Open("hello")
	if err != nil {
		t.Fatalf("sftp get: %v", err)
	}
	raw, err := io.ReadAll(file)
	if err != nil || string(raw) != "visible\n" {
		t.Fatalf("sftp get read %q: %v", raw, err)
	}
	_ = file.Close()
	_ = client.Close()
	closeFiles(in[1])
	if err := s.wait(); err != nil {
		t.Fatalf("sftp exit: %v", err)
	}
}

// proveWriterStillWritable: an Access "write" frame keeps a writable bench.
func (f *fixture) proveWriterStillWritable() {
	t := f.t
	in, out, errOut := f.pipe(), f.pipe(), f.pipe()
	s := f.launch(payloadwire.SessionRequest{Mode: "exec", Command: `echo "MOUNT_OPTIONS=$(findmnt -no OPTIONS "$PWD")"; touch written && echo WRITER_TOUCH_OK`, Access: "write"}, []*os.File{in[0], out[1], errOut[1]})
	closeFiles(in[0], out[1], errOut[1], in[1])
	raw, _ := io.ReadAll(out[0])
	if control := s.controlOutput(); control != payloadwire.ExecReached {
		t.Fatalf("writer control socket: %q\nhelper: %s", control, s.helperErr())
	}
	if err := s.wait(); err != nil {
		t.Fatalf("writer exit: %v", err)
	}
	text := string(raw)
	options := ""
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(line, "MOUNT_OPTIONS="); ok {
			options = rest
		}
	}
	if !strings.Contains(text, "WRITER_TOUCH_OK\n") || !slices.Contains(strings.Split(options, ","), "rw") {
		t.Fatalf("the writer's bench is not writable: %q", text)
	}
	if _, err := os.Lstat(filepath.Join(f.benchRoot(), "written")); err != nil {
		t.Fatalf("the writer's file is missing: %v", err)
	}
	t.Log("WRITER_SESSION_STILL_WRITABLE")
}

// networkProbe reports, from inside a session, its network namespace, whether
// it reaches this test's TCP listener on 127.0.0.1, its abstract Unix socket,
// a Unix socket file in the bench and one under /run, whether a datagram
// socketpair can send by name to a datagram socket in the bench and to
// /dev/log, which links are up, whether its own loopback and a stream
// socketpair work, and who it is.
const networkProbe = `echo "NETNS=$(readlink /proc/self/ns/net)"
id >/dev/null && echo "ID=$(id -u)"
python3 -I -c '
import fcntl, socket, struct, sys
def reach(family, address):
    try:
        s = socket.socket(family, socket.SOCK_STREAM)
    except OSError as e:
        return "refused " + (e.strerror or type(e).__name__)
    s.settimeout(5)
    try:
        s.connect(address)
        return "reached " + s.recv(16).decode().strip()
    except OSError as e:
        return "refused " + (e.strerror or type(e).__name__)
    finally:
        s.close()
print("TCP=" + reach(socket.AF_INET, ("127.0.0.1", int(sys.argv[1]))))
print("ABSTRACT=" + reach(socket.AF_UNIX, "\0" + sys.argv[2]))
print("PATH_SOCKET=" + reach(socket.AF_UNIX, sys.argv[3]))
print("RUN_SOCKET=" + reach(socket.AF_UNIX, "/run/superbench-watch-probe.sock"))
def send(path):
    try:
        s, _ = socket.socketpair(socket.AF_UNIX, socket.SOCK_DGRAM)
    except OSError as e:
        return "refused " + (e.strerror or type(e).__name__)
    try:
        s.sendto(b"PROBE", path)
        return "sent"
    except OSError as e:
        return "refused " + (e.strerror or type(e).__name__)
print("DGRAM_BENCH=" + send("probe-dgram.sock"))
print("DGRAM_DEVLOG=" + send("/dev/log"))
a, b = socket.socketpair()
a.sendall(b"x")
print("SOCKETPAIR=" + ("works" if b.recv(1) == b"x" else "broken"))
d = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
flags = lambda n: struct.unpack("16sH", fcntl.ioctl(d, 0x8913, struct.pack("16sH22x", n.encode(), 0))[:18])[1]
print("UP=" + ",".join(sorted(n for _, n in socket.if_nameindex() if flags(n) & 1)))
l = socket.socket()
l.bind(("127.0.0.1", 0))
l.listen(1)
socket.create_connection(l.getsockname(), timeout=5).close()
print("LOOPBACK=works")
' PORT NAME probe.sock 2>&1`

// proveWatcherNoNetwork: a read session has a network namespace of its own
// with only loopback up, so a TCP listener on this test's 127.0.0.1 and an
// abstract Unix socket bound here are out of its reach (WATCHER_NO_NETWORK).
// Its filter refuses AF_UNIX sockets, so neither a socket file in its bench
// nor a world-connectable one under /run is reachable either, which a
// read-only mount alone does not stop (WATCHER_NO_UNIX_CONNECT). A writer
// session on the same bench reaches all four.
func (f *fixture) proveWatcherNoNetwork() {
	t := f.t
	own, err := os.Readlink("/proc/self/ns/net")
	must(t, err)
	must(t, payloadsession.LoopbackUp()) // This test's private namespace (namespaceGuard).
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	abstract := "superbench-watch-probe-" + randomID(t)
	unix, err := net.Listen("unix", "@"+abstract)
	must(t, err)
	socketFile := filepath.Join(f.benchRoot(), "probe.sock")
	file, err := net.Listen("unix", socketFile)
	must(t, err)
	must(t, os.Chmod(socketFile, 0777))
	// A private /run (this test's mount namespace) with a world-connectable
	// socket, as a host service's would be.
	must(t, syscall.Mount("tmpfs", "/run", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0755,size=1m"))
	defer func() {
		if err := syscall.Unmount("/run", syscall.MNT_DETACH); err != nil {
			t.Error(err)
		}
	}()
	runSocket, err := net.Listen("unix", "/run/superbench-watch-probe.sock")
	must(t, err)
	must(t, os.Chmod("/run/superbench-watch-probe.sock", 0777))
	defer runSocket.Close()
	// Datagram sockets with files: one in the bench, and /dev/log, which
	// here resolves into this test's private /run (or is overmounted).
	dgramFile := filepath.Join(f.benchRoot(), "probe-dgram.sock")
	benchDgram, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: dgramFile, Net: "unixgram"})
	must(t, err)
	must(t, os.Chmod(dgramFile, 0777))
	defer func() { _ = benchDgram.Close(); _ = os.Remove(dgramFile) }()
	devLog := f.standInDevLog()
	defer devLog.Close()
	received := func(c *net.UnixConn) int {
		n := 0
		buf := make([]byte, 64)
		for {
			_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			if _, _, err := c.ReadFromUnix(buf); err != nil {
				return n
			}
			n++
		}
	}
	defer func() {
		closeListeners(tcp, unix, file) // Closing the file listener removes probe.sock.
		if _, err := os.Lstat(socketFile); !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(socketFile)
		}
	}()
	for _, l := range []net.Listener{tcp, unix, file, runSocket} {
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_, _ = c.Write([]byte("HOSTNET\n"))
				_ = c.Close()
			}
		}()
	}
	port := fmt.Sprint(tcp.Addr().(*net.TCPAddr).Port)
	probe := func(access string) map[string]string {
		in, out, errOut := f.pipe(), f.pipe(), f.pipe()
		command := strings.Replace(networkProbe, "' PORT NAME ", "' "+port+" "+abstract+" ", 1)
		s := f.launch(payloadwire.SessionRequest{Mode: "exec", Command: command, Access: access}, []*os.File{in[0], out[1], errOut[1]})
		closeFiles(in[0], out[1], errOut[1], in[1])
		go func() { _, _ = io.Copy(io.Discard, errOut[0]) }()
		raw, _ := io.ReadAll(out[0])
		if control := s.controlOutput(); control != payloadwire.ExecReached {
			t.Fatalf("%s probe control socket: %q\nhelper: %s", access, control, s.helperErr())
		}
		if err := s.wait(); err != nil {
			t.Fatalf("%s probe exit: %v\n%s", access, err, raw)
		}
		t.Logf("%s session network:\n%s", access, raw)
		seen := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			if key, value, ok := strings.Cut(line, "="); ok {
				seen[key] = value
			}
		}
		return seen
	}
	watcher := probe("read")
	watcherDgrams := received(benchDgram) + received(devLog)
	writer := probe("write")
	writerBench, writerLog := received(benchDgram), received(devLog)
	if watcher["NETNS"] == "" || watcher["NETNS"] == own || !strings.HasPrefix(watcher["TCP"], "refused ") || !strings.HasPrefix(watcher["ABSTRACT"], "refused ") || watcher["UP"] != "lo" || watcher["LOOPBACK"] != "works" {
		t.Fatalf("the watcher's session shares a network (test namespace %s): %v", own, watcher)
	}
	if writer["NETNS"] != own || writer["TCP"] != "reached HOSTNET" || writer["ABSTRACT"] != "reached HOSTNET" {
		t.Fatalf("the writer's session lost the host network (test namespace %s): %v", own, writer)
	}
	t.Log("WATCHER_NO_NETWORK")
	payload := fmt.Sprint(f.p.PayloadUID)
	if !strings.HasPrefix(watcher["PATH_SOCKET"], "refused ") || !strings.HasPrefix(watcher["RUN_SOCKET"], "refused ") || !strings.HasPrefix(watcher["DGRAM_BENCH"], "refused ") || !strings.HasPrefix(watcher["DGRAM_DEVLOG"], "refused ") || watcherDgrams != 0 || watcher["SOCKETPAIR"] != "works" || watcher["ID"] != payload {
		t.Fatalf("the watcher's session reached a Unix socket file (%d datagrams arrived): %v", watcherDgrams, watcher)
	}
	if writer["PATH_SOCKET"] != "reached HOSTNET" || writer["RUN_SOCKET"] != "reached HOSTNET" || writer["DGRAM_BENCH"] != "sent" || writer["DGRAM_DEVLOG"] != "sent" || writerBench != 1 || writerLog != 1 || writer["SOCKETPAIR"] != "works" || writer["ID"] != payload {
		t.Fatalf("the writer's session lost a Unix socket file (datagrams: bench %d, /dev/log %d): %v", writerBench, writerLog, writer)
	}
	t.Log("WATCHER_NO_UNIX_CONNECT")
}

// standInDevLog binds a world-writable datagram socket where the session's
// /dev/log leads, without touching the host's: through a /dev/log symlink
// into /run (systemd's), inside this test's private /run; over a /dev/log
// socket, by a bind mount in this test's mount namespace.
func (f *fixture) standInDevLog() *net.UnixConn {
	t := f.t
	listen := func(path string) *net.UnixConn {
		c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
		must(t, err)
		must(t, os.Chmod(path, 0777))
		return c
	}
	target, err := filepath.EvalSymlinks("/dev/log")
	if link, lerr := os.Readlink("/dev/log"); lerr == nil {
		if !filepath.IsAbs(link) || !strings.HasPrefix(link, "/run/") {
			t.Fatalf("/dev/log leads to %s, outside /run", link)
		}
		// In the private /run, traversable despite the fixture's umask 0077.
		for dir := filepath.Dir(link); dir != "/run"; dir = filepath.Dir(dir) {
			defer func(dir string) { must(t, os.Chmod(dir, 0755)) }(dir)
		}
		must(t, os.MkdirAll(filepath.Dir(link), 0755))
		return listen(link)
	}
	if info, serr := os.Lstat("/dev/log"); err == nil && serr == nil && info.Mode()&os.ModeSocket != 0 {
		c := listen("/run/superbench-watch-devlog.sock")
		must(t, syscall.Mount("/run/superbench-watch-devlog.sock", target, "", syscall.MS_BIND, ""))
		t.Cleanup(func() { _ = syscall.Unmount(target, syscall.MNT_DETACH) })
		return c
	}
	t.Fatal("no /dev/log to stand in for")
	return nil
}

func closeListeners(ls ...net.Listener) {
	for _, l := range ls {
		_ = l.Close()
	}
}
