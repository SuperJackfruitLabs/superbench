package remoteaccess

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacereclaim"
)

const principal = "agentpod:watcher"

// requireStock needs ssh, scp and sftp, as CI provides them.
func requireStock(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ssh", "scp", "sftp"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("CI") == "true" {
				t.Fatalf("%s is required in CI: %v", bin, err)
			}
			t.Skipf("%s not installed: %v", bin, err)
		}
	}
}

// result decodes a successful reply's result into out.
func result(t *testing.T, code int, body []byte, out any) {
	t.Helper()
	var reply struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &reply) != nil || !reply.OK || json.Unmarshal(reply.Result, out) != nil {
		t.Fatalf("reply %d %s", code, body)
	}
}

// grant adds an operator grant for the watcher on key, through Route.
func (f *fixture) grant(t *testing.T, key string) remoteproto.Grant {
	t.Helper()
	var g remoteproto.Grant
	code, body := f.route(t, operator, "/v2/remote/grants", remoteproto.GrantRequest{Version: remoteproto.Version, Operation: remoteproto.OperationGrantAdd, Principal: principal, Key: key})
	result(t, code, body, &g)
	return g
}

func (f *fixture) ungrant(t *testing.T, id string) {
	t.Helper()
	var g remoteproto.Grant
	code, body := f.route(t, operator, "/v2/remote/grants", remoteproto.GrantRequest{Version: remoteproto.Version, Operation: remoteproto.OperationGrantRemove, GrantID: id})
	result(t, code, body, &g)
}

func watchRequest(key string, c client) remoteproto.WatchRequest {
	return remoteproto.WatchRequest{Version: remoteproto.Version, Operation: remoteproto.OperationWatcher, Key: key, Principal: principal, PublicKey: c.authorized}
}

// watcher asks Route for a watcher certificate for c on key.
func (f *fixture) watcher(t *testing.T, key string, c client) remoteproto.WatchCredential {
	t.Helper()
	var w remoteproto.WatchCredential
	code, body := f.route(t, operator, "/v2/remote/watch", watchRequest(key, c))
	result(t, code, body, &w)
	return w
}

// watching is a stock client for a watcher credential.
func (f *fixture) watching(t *testing.T, c client, w remoteproto.WatchCredential) *stock {
	t.Helper()
	return f.stock(t, c, remoteproto.Credential{Certificate: w.Certificate, Address: w.Address, HostKey: w.HostKey})
}

// watched serves key with a watcher grant and a stock watcher client.
func watched(t *testing.T, key string) (*fixture, remoteproto.Grant, remoteproto.WatchCredential, *stock) {
	t.Helper()
	requireStock(t)
	f := newWatchFixture(t, key)
	f.serve(t)
	g := f.grant(t, key)
	c := newClient(t)
	w := f.watcher(t, key, c)
	return f, g, w, f.watching(t, c, w)
}

// placeSession starts a watcher command that prints its shell's PID and
// keeps running, and places that PID in the connection's watch scope, as the
// real launcher's cgroup holds it.
func (f *fixture) placeSession(t *testing.T, s *stock, user string) *live {
	t.Helper()
	l := s.start(t, user, nil, "echo $$; exec sleep 30")
	pid, err := strconv.Atoi(l.first)
	if err != nil {
		t.Fatalf("first line %q", l.first)
	}
	f.scopes.place(f.scopes.newest(t), pid)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return l
}

// raw sets one record field in the state database directly, as a transfer
// that began elsewhere in benchd would have.
func (f *fixture) raw(t *testing.T, key, path string, v any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.ops.Store.State, "bench.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	value, err := json.Marshal(v)
	if err == nil {
		_, err = db.Exec(`UPDATE benches SET record=json_set(record, ?, json(?)) WHERE key=?`, path, string(value), key)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) watchRows(t *testing.T) []remoteschema.WatchScope {
	t.Helper()
	m, err := remotestate.ForStore(f.ops.Store, f.scopes)
	if err != nil {
		t.Fatal(err)
	}
	var out []remoteschema.WatchScope
	err = m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		out, err = remoteschema.WatchScopes(tx, "")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// unsealOnCleanup lets the fixture's cleanup remove a tree an archive sealed.
func (f *fixture) unsealOnCleanup(t *testing.T) {
	t.Cleanup(func() {
		_ = filepath.WalkDir(f.ops.Store.Data, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return nil
		})
	})
}

func TestWatcherEndToEnd(t *testing.T) {
	f, g, w, s := watched(t, "card")
	if g.Mode != "read" || !strings.HasPrefix(g.Scope, "bench:") || w.GrantID != g.GrantID || w.Principal != principal || !strings.HasPrefix(w.User, "b-") || w.Address != f.addr {
		t.Fatalf("grant %+v credential %+v", g, w)
	}
	member := filepath.Join(w.WorkingDirectory, "api")
	subject, err := exec.Command("git", "-C", member, "log", "-1", "--format=%s").Output()
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, err := s.run(t, w.User, nil, "git -C api log -1 --format=%s; pwd")
	if err != nil || out != string(subject)+w.WorkingDirectory+"\n" {
		t.Fatalf("watcher ssh %q (want subject %q, %s): %v %s", out, subject, w.WorkingDirectory, err, errOut)
	}
}

func TestWatcherNeedsNoLease(t *testing.T) {
	f, _, w, s := watched(t, "card")
	f.op(t, "release", "card")
	if out, errOut, err := s.run(t, w.User, nil, "echo ok"); err != nil || out != "ok\n" {
		t.Fatalf("watcher of a released bench: %q %v %s", out, err, errOut)
	}
}

// alive5 runs a watcher command that ends by itself after five seconds.
func alive5(t *testing.T, s *stock, user string) *live {
	t.Helper()
	l := s.start(t, user, nil, "echo started; sleep 5; echo alive")
	if l.first != "started" {
		t.Fatalf("first line %q", l.first)
	}
	return l
}

// survived requires the watcher's command to have finished on its own.
func survived(t *testing.T, l *live, why string) {
	t.Helper()
	select {
	case <-l.done:
	case <-time.After(15 * time.Second):
		t.Fatalf("%s: watcher still running", why)
	}
	if l.err != nil {
		t.Fatalf("%s cut the watcher: %v %s", why, l.err, l.stderr.String())
	}
}

func TestReleaseDoesNotCutWatcher(t *testing.T) {
	f, _, w, s := watched(t, "card")
	c := newClient(t)
	cred, _ := f.credential(t, "card", c) // a writer with a live remote execution
	f.stock(t, c, cred).start(t, cred.User, nil)
	l := alive5(t, s, w.User)
	f.op(t, "release", "card")
	survived(t, l, "release")
	for deadline := time.Now().Add(5 * time.Second); len(f.watchRows(t)) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("watch scope rows after the watcher left: %+v", f.watchRows(t))
		}
	}
}

// F28: neither the writer's stop nor stop_admin cuts a watcher.
func TestStopDoesNotCutWatcher(t *testing.T) {
	f, _, w, s := watched(t, "card")
	l := alive5(t, s, w.User)
	f.op(t, "stop", "card")
	if _, err := f.ops.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: "stop_admin", Key: "card"}, operator); err != nil {
		t.Fatal("stop_admin", err)
	}
	survived(t, l, "stop and stop_admin")
}

func TestGrantRemovalCutsOpenSession(t *testing.T) {
	f, g, w, s := watched(t, "card")
	l := s.start(t, w.User, nil, "echo started; exec sleep 30")
	removed := time.Now()
	f.ungrant(t, g.GrantID)
	l.exitedBy(t, removed.Add(2*time.Second), "grant_remove")
	if l.err == nil {
		t.Fatal("watcher exited zero after its grant was removed")
	}
	rows := f.sessions(t, "card", 1, 5*time.Second)
	if rows[0].EndReason != "revoked" {
		t.Fatalf("audit %+v", rows[0])
	}
	s.refused(t, w.User, "removed grant")
}

// Review Focus 1: an idle watcher connection (no channel) closes too.
func TestGrantRemovalClosesIdleWatcher(t *testing.T) {
	f, g, w, s := watched(t, "card")
	l := s.start(t, w.User, nil)
	removed := time.Now()
	f.ungrant(t, g.GrantID)
	l.exitedBy(t, removed.Add(2*time.Second), "grant_remove (idle)")
	s.refused(t, w.User, "removed grant")
}

// Archive, and reclaim after release, fence the watch scope (killing what it
// holds) and cut the watcher within two seconds.
func TestArchiveAndReclaimCutWatcher(t *testing.T) {
	for _, op := range []string{"archive", "reclaim"} {
		t.Run(op, func(t *testing.T) {
			f, _, w, s := watched(t, "card")
			f.unsealOnCleanup(t)
			f.op(t, "release", "card")
			l := f.placeSession(t, s, w.User)
			scope := f.scopes.newest(t)
			_, err := f.ops.Execute(context.Background(), protocolv2.Request{Version: protocolv2.Version, Operation: op, Key: "card"}, operator)
			// The fixture's workspaces are not Fresh, so reclaim itself is
			// refused, after its fence.
			if op == "archive" && err != nil || op == "reclaim" && !errors.Is(err, workspacereclaim.ErrLegacy) {
				t.Fatal(op, err)
			}
			fenced, at := f.scopes.fences()
			if len(fenced) == 0 || fenced[len(fenced)-1] != scope {
				t.Fatalf("%s fenced %v, want the watch scope %s", op, fenced, scope)
			}
			l.exitedBy(t, at.Add(2*time.Second), op)
			if l.err == nil {
				t.Fatalf("%s: watcher exited zero", op)
			}
			if got := f.watchRows(t); len(got) != 0 {
				t.Fatalf("%s left watch scope rows %+v", op, got)
			}
		})
	}
}

// F28: the idle reclaim fences and cuts a watcher like the operator's.
func TestIdleReclaimCutsWatcher(t *testing.T) {
	f, _, w, s := watched(t, "card")
	f.op(t, "release", "card")
	l := f.placeSession(t, s, w.User)
	scope := f.scopes.newest(t)
	if _, err := f.ops.ReclaimIdle(context.Background(), "card", func(*model.Bench) error { return nil }); !errors.Is(err, workspacereclaim.ErrLegacy) {
		t.Fatal("idle reclaim", err)
	}
	fenced, at := f.scopes.fences()
	if len(fenced) == 0 || fenced[len(fenced)-1] != scope {
		t.Fatalf("idle reclaim fenced %v, want %s", fenced, scope)
	}
	l.exitedBy(t, at.Add(2*time.Second), "idle reclaim")
	if l.err == nil {
		t.Fatal("watcher exited zero")
	}
}

// F28: a transfer that begins under a live watcher cuts it ("revoked").
func TestTransferCutsLiveWatcher(t *testing.T) {
	f, _, w, s := watched(t, "card")
	f.op(t, "release", "card")
	l := s.start(t, w.User, nil, "echo started; exec sleep 30")
	began := time.Now()
	f.raw(t, "card", "$.Workspace.Transfer", model.WorkspaceTransfer{ID: "transfer1", Digest: strings.Repeat("1", 64), TargetKey: "target", TargetID: strings.Repeat("2", 32), CreationID: "creation1", Phase: "relinquishing"})
	l.exitedBy(t, began.Add(2*time.Second), "transfer")
	if l.err == nil {
		t.Fatal("watcher exited zero")
	}
	if rows := f.sessions(t, "card", 1, 5*time.Second); rows[0].EndReason != "revoked" {
		t.Fatalf("audit %+v", rows[0])
	}
}

func TestWrongBenchWatcherRefused(t *testing.T) {
	requireStock(t)
	f := newWatchFixture(t, "card", "other")
	f.serve(t)
	f.grant(t, "card")
	c := newClient(t)
	w := f.watcher(t, "card", c)
	s := f.watching(t, c, w)
	other, _ := f.credential(t, "other", newClient(t))
	s.refused(t, other.User, "bench A's watcher certificate as bench B's user")
	if code, body := f.route(t, operator, "/v2/remote/watch", watchRequest("other", c)); code != http.StatusForbidden {
		t.Fatalf("watch on an ungranted bench: %d %s", code, body)
	}
}

func TestExpiredWatcherRefused(t *testing.T) {
	requireStock(t)
	f := newWatchFixture(t, "card")
	var shift atomic.Int64
	f.access.now = func() time.Time { return time.Now().Add(time.Duration(shift.Load())) }
	f.serve(t)
	g := f.grant(t, "card")
	c := newClient(t)
	w := f.watcher(t, "card", c)
	s := f.watching(t, c, w)
	claims := remoteca.Claims{BenchID: strings.TrimPrefix(w.User, "b-"), Mode: remotegrant.ModeRead, GrantID: g.GrantID, Principal: principal}
	old, err := f.access.authority.IssueWatcher(c.authorized, claims, time.Now().Add(-20*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	s.certificate(t, old.Line)
	s.refused(t, w.User, "expired watcher certificate")
	// A certificate that ends four seconds from now closes its live
	// connection then, with its row "expired".
	shift.Store(int64(-remoteca.WatcherValidity + 4*time.Second))
	short := f.watcher(t, "card", c)
	until, err := time.Parse(time.RFC3339, short.ValidBefore)
	if err != nil || time.Until(until) > 5*time.Second {
		t.Fatalf("short certificate valid before %s (%v)", short.ValidBefore, err)
	}
	s.certificate(t, short.Certificate)
	l := s.start(t, w.User, nil, "echo started; exec sleep 30")
	l.exitedBy(t, until.Add(2*time.Second), "expiry")
	if rows := f.sessions(t, "card", 1, 5*time.Second); rows[0].EndReason != "expired" {
		t.Fatalf("audit %+v", rows[0])
	}
}

// Forwarding of every kind is refused for a watcher as for a writer.
func TestWatcherCannotForward(t *testing.T) {
	requireStock(t)
	f := newWatchFixture(t, "card")
	f.serve(t)
	f.grant(t, "card")
	c := newClient(t)
	w := f.watcher(t, "card", c)
	s := f.watching(t, c, w)
	for name, x := range map[string]struct {
		args    []string
		refusal string
	}{
		"stdio forward":  {[]string{"-W", "127.0.0.1:9"}, "administratively prohibited"},
		"remote forward": {[]string{"-N", "-o", "ExitOnForwardFailure=yes", "-R", "0:127.0.0.1:9"}, "remote port forwarding failed"},
	} {
		if _, errOut, err := s.run(t, w.User, x.args); err == nil || !strings.Contains(errOut, x.refusal) {
			t.Errorf("%s: %v %q", name, err, errOut)
		}
	}
	// -L and -D listen locally; the server refuses the channel a connection
	// opens, so the forwarded connection ends without a byte.
	for name, flag := range map[string][]string{"local forward": {"-L", "PORT:127.0.0.1:9"}, "dynamic forward": {"-D", "PORT"}} {
		port := freePort(t)
		flag[1] = strings.Replace(flag[1], "PORT", port, 1)
		l := s.start(t, w.User, flag)
		var conn net.Conn
		var err error
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if conn, err = net.Dial("tcp", "127.0.0.1:"+port); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never listened: %s", name, l.stderr.String())
			}
		}
		if name == "dynamic forward" { // SOCKS5: no auth, then CONNECT 127.0.0.1:9
			_, _ = conn.Write([]byte{5, 1, 0, 5, 1, 0, 1, 127, 0, 0, 1, 0, 9})
		}
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		raw := make([]byte, 64)
		n, _ := conn.Read(raw)
		for n < 4 && name == "dynamic forward" {
			m, err := conn.Read(raw[n:])
			if n += m; err != nil {
				break
			}
		}
		_ = conn.Close()
		if name == "local forward" && n != 0 || name == "dynamic forward" && n > 2 {
			t.Errorf("%s carried data: %q", name, raw[:n])
		}
		_ = l.cmd.Process.Kill()
		<-l.done
		if !strings.Contains(l.stderr.String(), "administratively prohibited") {
			t.Errorf("%s: %s", name, l.stderr.String())
		}
	}
	// Agent forwarding: the session's request is refused (OpenSSH sends it
	// without asking for a reply, so a client of our own asks for one).
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(w.Certificate))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewCertSigner(parsed.(*ssh.Certificate), c.signer)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ssh.Dial("tcp", w.Address, &ssh.ClientConfig{User: w.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.FixedHostKey(f.access.authority.HostSigner().PublicKey()), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := session.SendRequest("auth-agent-req@openssh.com", true, nil); ok || err != nil {
		t.Fatalf("agent forwarding accepted: %v %v", ok, err)
	}
	if out, err := session.Output("echo ${SSH_AUTH_SOCK:-none}"); err != nil || string(out) != "none\n" {
		t.Fatalf("after the refused agent request: %q %v", out, err)
	}
}

// Review Focus 5: Serve fences a watch scope a previous process recorded,
// and deletes its row, before it listens; a fence it cannot make refuses.
func TestServeFencesLeftoverWatchScopes(t *testing.T) {
	f := newWatchFixture(t, "card")
	m, err := remotestate.ForStore(f.ops.Store, f.scopes)
	if err != nil {
		t.Fatal(err)
	}
	m.Grants, m.Watchers = remotegrant.NewCache(nil), true
	if _, err := m.AddGrant(remotestate.Caller{UID: operator}, principal, "", "card", time.Time{}); err != nil {
		t.Fatal(err)
	}
	wg, err := m.WatchGrant(remotestate.Caller{UID: operator}, "card", principal)
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Admit(wg.Claims)
	if err == nil {
		a, err = m.OpenWatch(a, 1)
	}
	if err != nil {
		t.Fatal(err)
	}
	leftover := exec.Command("sleep", "600")
	if err := leftover.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = leftover.Process.Kill(); _ = leftover.Wait() })
	f.scopes.place(a.Execution.ID, leftover.Process.Pid)
	// A fence that fails refuses to serve, and keeps the row.
	f.scopes.refuse = errors.New("cgroup.kill refused")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.access.Serve(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("Serve with an unfenced leftover scope", err)
	}
	if got := f.watchRows(t); len(got) != 1 {
		t.Fatalf("rows after a failed fence %+v", got)
	}
	f.scopes.refuse = nil
	f.access.serving = false
	if f.access.listener, err = net.Listen("tcp", f.addr); err != nil {
		t.Fatal(err)
	}
	var listening atomic.Bool
	f.scopes.onFence = func(id string) {
		f.access.mu.Lock()
		listening.Store(f.access.authority != nil)
		f.access.mu.Unlock()
	}
	f.serve(t)
	if fenced, _ := f.scopes.fences(); len(fenced) != 1 || fenced[0] != a.Execution.ID || listening.Load() {
		t.Fatalf("fences %v (while serving: %v), want %s first", fenced, listening.Load(), a.Execution.ID)
	}
	if err := leftover.Wait(); err == nil {
		t.Fatal("the leftover exited zero; the fence did not kill it")
	}
	if got := f.watchRows(t); len(got) != 0 {
		t.Fatalf("leftover rows %+v", got)
	}
}

func TestWatchersOffRefusesReadCerts(t *testing.T) {
	requireStock(t)
	f := newFixture(t, "card")
	f.serve(t)
	c := newClient(t)
	cred, _ := f.credential(t, "card", c)
	if code, body := f.route(t, operator, "/v2/remote/watch", watchRequest("card", c)); code != http.StatusNotFound || !strings.Contains(string(body), `"watchers_off"`) {
		t.Fatalf("watch with watchers off: %d %s", code, body)
	}
	// The same CA signs a read certificate only while watchers are allowed:
	// allow them for the signature alone, then refuse the certificate.
	claims := remoteca.Claims{BenchID: strings.TrimPrefix(cred.User, "b-"), Mode: remotegrant.ModeRead, GrantID: strings.Repeat("a", 32), Principal: principal}
	f.access.authority.AllowWatchers(true)
	read, err := f.access.authority.IssueWatcher(c.authorized, claims, time.Now())
	f.access.authority.AllowWatchers(false)
	if err != nil {
		t.Fatal(err)
	}
	s := f.stock(t, c, cred)
	s.certificate(t, read.Line)
	s.refused(t, cred.User, "read certificate with watchers off")
	s.certificate(t, cred.Certificate)
	if out, errOut, err := s.run(t, cred.User, nil, "echo ok"); err != nil || out != "ok\n" {
		t.Fatalf("writer: %q %v %s", out, err, errOut)
	}
}

// F8: with watchers off the policy file is never read, even one that would
// refuse; with them on the same file refuses New.
func TestWatchersOffIgnoresPolicyFile(t *testing.T) {
	requireStock(t)
	usePolicy(t, badPolicy(t))
	f := newFixture(t, "card")
	f.serve(t)
	c := newClient(t)
	cred, _ := f.credential(t, "card", c)
	if out, errOut, err := f.stock(t, c, cred).run(t, cred.User, nil, "echo ok"); err != nil || out != "ok\n" {
		t.Fatalf("writer: %q %v %s", out, err, errOut)
	}
	on := activation.Switches{FreshPayload: true, RemoteAccess: true, RemoteWatchers: true, RemoteFleetAddress: netip.MustParseAddrPort(f.addr)}
	if a, err := New(f.ops.Store, on, nil, nil, 0); err == nil || a != nil {
		t.Fatal("New with watchers on accepted a bad policy file", err)
	}
}

func badPolicy(t *testing.T) string {
	t.Helper()
	bad := filepath.Join(t.TempDir(), "remote-policy.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	return bad
}

// The M1 off state, with remote_watchers and remote_keys also set:
// remote_access off opens no listener and no <state>/remote, and reads no
// policy.
func TestOffStateOpensNoPort(t *testing.T) {
	usePolicy(t, badPolicy(t))
	root := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	store := bench.Store{State: filepath.Join(root, "state"), Data: filepath.Join(root, "data")}
	off := activation.Switches{FreshPayload: true, RemoteWatchers: true, RemoteKeys: true, RemoteFleetAddress: netip.MustParseAddrPort(addr)}
	if a, err := New(store, off, nil, nil, 0); !errors.Is(err, ErrOff) || a != nil {
		t.Fatal("New with remote_access off", err)
	}
	if _, err := os.Lstat(filepath.Join(store.State, "remote")); !os.IsNotExist(err) {
		t.Fatal("<state>/remote with remote access off", err)
	}
	if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("a listener with remote access off")
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}
