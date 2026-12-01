package remoteaccess

import (
	"bufio"
	"bytes"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// publicFixture is a fixture with remote_public on at public ("" leaves it
// off) and remote_watchers as asked. Serve binds the fleet address itself,
// as benchd does, so the test sees every socket it opens.
func publicFixture(t *testing.T, public string, watchers bool, keys ...string) *fixture {
	t.Helper()
	on := activation.Switches{RemoteWatchers: watchers}
	if public != "" {
		on.RemotePublic, on.RemotePublicAddress = true, netip.MustParseAddrPort(public)
	}
	if watchers {
		usePolicy(t, filepath.Join(t.TempDir(), "absent-remote-policy.json"))
	}
	f := buildFixture(t, on, keys...)
	f.access.listener.Close()
	f.access.listener = nil
	return f
}

// listeningPorts is the ports of this process's TCP sockets in LISTEN state:
// entries of /proc/self/net/tcp{,6} whose inode is one of /proc/self/fd's.
func listeningPorts(t *testing.T) []int {
	t.Helper()
	inodes := map[string]bool{}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && strings.HasPrefix(target, "socket:[") {
			inodes[strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")] = true
		}
	}
	var ports []int
	for _, table := range []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} {
		raw, err := os.ReadFile(table)
		if err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(bytes.NewReader(raw))
		for lines.Scan() {
			fields := strings.Fields(lines.Text())
			if len(fields) > 9 && fields[3] == "0A" && inodes[fields[9]] {
				_, hex, _ := strings.Cut(fields[1], ":")
				port, err := strconv.ParseInt(hex, 16, 32)
				if err != nil {
					t.Fatal(err)
				}
				ports = append(ports, int(port))
			}
		}
	}
	return ports
}

// opened serves f and returns the ports of the listeners Serve opened.
func opened(t *testing.T, f *fixture) []int {
	t.Helper()
	before := listeningPorts(t)
	f.serve(t)
	var out []int
	for _, p := range listeningPorts(t) {
		if i := slices.Index(before, p); i >= 0 {
			before = slices.Delete(before, i, i+1)
			continue
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	return int(netip.MustParseAddrPort(addr).Port())
}

// at is a stock client for cred dialing addr, the fleet or public address.
func (f *fixture) at(t *testing.T, c client, cred remoteproto.Credential, addr string) *stock {
	t.Helper()
	cred.Address = addr
	return f.stock(t, c, cred)
}

// Off costs nothing: one listener, the fleet's, and no "public" anywhere.
func TestPublicOffOpensOnePort(t *testing.T) {
	f := publicFixture(t, "", false, "card")
	if got := opened(t, f); !slices.Equal(got, []int{portOf(t, f.addr)}) {
		t.Fatalf("listeners opened %v, want only the fleet's %s", got, f.addr)
	}
	s, body := f.status(t, "card")
	if slices.Contains(s.Features, "public") || bytes.Contains(body, []byte("public_address")) {
		t.Fatalf("status with remote_public off: %s", body)
	}
	if _, body := f.credential(t, "card", newClient(t)); bytes.Contains(body, []byte("public_address")) {
		t.Fatalf("credential with remote_public off: %s", body)
	}
}

func TestPublicOnOpensTwo(t *testing.T) {
	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	public := "127.0.0.1:" + freePort(t)
	f := publicFixture(t, public, false, "card")
	want := []int{portOf(t, f.addr), portOf(t, public)}
	slices.Sort(want)
	if got := opened(t, f); !slices.Equal(got, want) {
		t.Fatalf("listeners opened %v, want %v", got, want)
	}
	// Serve logs after it publishes the authority that serve waits for.
	line := "remote access: public listener on " + public + ", host key " + f.access.authority.HostFingerprint() + "\n"
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logged.String(), line); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("log %q lacks %q", logged.String(), line)
		}
	}
	s, body := f.status(t, "card")
	if !slices.Contains(s.Features, "public") || s.PublicAddress != public || s.Address != f.addr {
		t.Fatalf("status with remote_public on: %s", body)
	}
	if cred, body := f.credential(t, "card", newClient(t)); cred.PublicAddress != public || cred.Address != f.addr {
		t.Fatalf("credential with remote_public on: %s", body)
	}
}

// A public address another socket holds: logged, and the fleet listener and
// Serve carry on without the public feature.
func TestPublicBindFailureDegrades(t *testing.T) {
	requireStock(t)
	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	f := publicFixture(t, occupied.Addr().String(), true, "card")
	f.serve(t)
	if out := logged.String(); !strings.Contains(out, "remote access: public listener stopped: ") || strings.Contains(out, "public listener on") {
		t.Fatalf("log %q", out)
	}
	if s, body := f.status(t, "card"); slices.Contains(s.Features, "public") || s.PublicAddress != "" || !slices.Contains(s.Features, "watchers") {
		t.Fatalf("status after the public bind failed: %s", body)
	}
	f.grant(t, "card")
	c := newClient(t)
	w := f.watcher(t, "card", c)
	if w.PublicAddress != "" || w.Address != f.addr {
		t.Fatalf("watcher credential %+v", w)
	}
	if out, errOut, err := f.watching(t, c, w).run(t, w.User, nil, "echo ok"); err != nil || out != "ok\n" {
		t.Fatalf("fleet watcher: %q %v %s", out, err, errOut)
	}
	select {
	case err := <-f.done:
		t.Fatal("serve returned", err)
	default:
	}
}

// Same CA, host key and admission on both: one certificate serves on each.
func TestCertificateWorksOnBothListeners(t *testing.T) {
	requireSSH(t)
	public := "127.0.0.1:" + freePort(t)
	f := publicFixture(t, public, false, "card")
	f.serve(t)
	c := newClient(t)
	cred, _ := f.credential(t, "card", c)
	for _, addr := range []string{cred.Address, cred.PublicAddress} {
		if out, errOut, err := f.at(t, c, cred, addr).run(t, cred.User, nil, "echo ok"); err != nil || out != "ok\n" {
			t.Fatalf("%s: %q %v %s", addr, out, err, errOut)
		}
	}
	if rows := f.sessions(t, "card", 2, 5*time.Second); rows[0].EndReason != "exit" || rows[1].EndReason != "exit" {
		t.Fatalf("audit %+v", rows)
	}
}

// One registry: a release fences the writer sessions on both listeners.
func TestReleaseCutsBothListeners(t *testing.T) {
	requireSSH(t)
	public := "127.0.0.1:" + freePort(t)
	f := publicFixture(t, public, false, "card")
	f.serve(t)
	c := newClient(t)
	cred, _ := f.credential(t, "card", c)
	var lives []*live
	for _, addr := range []string{cred.Address, cred.PublicAddress} {
		l := f.at(t, c, cred, addr).start(t, cred.User, nil, "echo started; exec sleep 30")
		if l.first != "started" {
			t.Fatalf("%s: first line %q", addr, l.first)
		}
		lives = append(lives, l)
	}
	f.op(t, "release", "card")
	_, at := f.scopes.fences()
	for _, l := range lives {
		l.exitedBy(t, at.Add(2*time.Second), "release")
	}
	rows := f.sessions(t, "card", 2, 5*time.Second)
	for _, r := range rows[:2] {
		if r.EndReason != "fenced" {
			t.Fatalf("audit %+v", rows)
		}
	}
}

// greeted dials addr and reports whether the server sent its SSH banner; a
// greeted connection then ends without a client version, a failed
// authentication on the public listener.
func greeted(t *testing.T, addr string) bool {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	line, _ := bufio.NewReader(c).ReadString('\n')
	if !strings.HasPrefix(line, "SSH-2.0-SuperBench") {
		return false
	}
	_ = c.(*net.TCPConn).CloseWrite()
	_, _ = c.Read(make([]byte, 1)) // the server closes once it counted the failure
	return true
}

// The public port runs in public mode: a source that fails MaxFailures
// times there is then closed before the banner, while the same source never
// is on the fleet port.
func TestPublicListenerBlocksFailingSource(t *testing.T) {
	public := "127.0.0.1:" + freePort(t)
	f := publicFixture(t, public, false, "card")
	f.serve(t)
	for i := 0; i < remotelimit.MaxFailures+3; i++ {
		if !greeted(t, f.addr) {
			t.Fatalf("fleet listener refused attempt %d", i+1)
		}
	}
	// The server closes a connection just before it counts the failure, so
	// the block may land up to a few attempts late, never early.
	tries := 1
	for ; greeted(t, public); tries++ {
		if tries >= remotelimit.MaxFailures+3 {
			t.Fatalf("public listener still greets the failing source at attempt %d", tries)
		}
	}
	if tries <= remotelimit.MaxFailures {
		t.Fatalf("public blocked at attempt %d, before %d failures", tries, remotelimit.MaxFailures)
	}
	if !greeted(t, f.addr) {
		t.Fatal("fleet listener refused the source the public listener blocked")
	}
}
