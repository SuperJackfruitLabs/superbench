package remoteaccess

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
)

// writeKeyPolicy lists each named client as itself, reading and writing board=brd_1.
func writeKeyPolicy(t *testing.T, path string, keys map[string]client, names ...string) {
	t.Helper()
	writePolicy(t, path, keys, "", names...)
}

// writePolicy is writeKeyPolicy beside issuers, the members of a JSON array
// ("" for no issuers field).
func writePolicy(t *testing.T, path string, keys map[string]client, issuers string, names ...string) {
	t.Helper()
	var entries []string
	for _, name := range names {
		entries = append(entries, `{"name":"`+name+`","principal":"`+name+`","public_key":"`+keys[name].authorized+`","grants":[{"mode":"read","scope":"label:board=brd_1"},{"mode":"write","scope":"label:board=brd_1"}]}`)
	}
	raw := `{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[` + strings.Join(entries, ",") + `]`
	if issuers != "" {
		raw += `,"issuers":[` + issuers + `]`
	}
	raw += "}"
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
}

// keysFixture serves benches with on's switches and a policy listing alice
// and bob, read without the root-ownership checks a test user cannot meet.
func keysFixture(t *testing.T, on activation.Switches, benches ...string) (*fixture, map[string]client, string) {
	t.Helper()
	return policyFixture(t, on, "", benches...)
}

// policyFixture is keysFixture with issuers in the policy too.
func policyFixture(t *testing.T, on activation.Switches, issuers string, benches ...string) (*fixture, map[string]client, string) {
	t.Helper()
	requireStock(t)
	keys := map[string]client{"alice": newClient(t), "bob": newClient(t)}
	path := filepath.Join(t.TempDir(), "remote-policy.json")
	writePolicy(t, path, keys, issuers, "alice", "bob")
	usePolicy(t, path)
	real := loadPolicy
	loadPolicy = func(path string) (remotepolicy.Policy, error) {
		raw, _ := os.ReadFile(path)
		return remotepolicy.Parse(raw)
	}
	t.Cleanup(func() { loadPolicy = real })
	f := buildFixture(t, on, benches...)
	f.access.now = func() time.Time { return time.Now().Add(time.Duration(f.shift.Load())) }
	f.serve(t)
	return f, keys, path
}

var keysOn = activation.Switches{RemoteWatchers: true, RemoteKeys: true}

// door is a stock client with a listed key and no certificate yet.
func (f *fixture) door(t *testing.T, c client) *stock {
	t.Helper()
	s := f.stock(t, c, remoteproto.Credential{Address: f.addr, HostKey: f.access.authority.HostKeyLine()})
	_ = os.Remove(s.cert)
	return s
}

// ask asks the door and keeps the certificate beside the key, as the CLI does.
func (s *stock) ask(t *testing.T, mode, key string) remoteproto.KeyCredential {
	t.Helper()
	out, errOut, err := s.run(t, remotessh.CredentialUser, nil, mode+" "+key)
	var k remoteproto.KeyCredential
	if err != nil {
		t.Fatalf("door %s %s: %v %q %s", mode, key, err, out, errOut)
	}
	result(t, http.StatusOK, []byte(out), &k)
	s.certificate(t, k.Certificate)
	return k
}

func (f *fixture) holdFor(t *testing.T, key, holder string) {
	t.Helper()
	f.op(t, "release", key)
	f.holder = holder
	f.lease(t, key)
}

func (f *fixture) reload(t *testing.T, want int) string {
	t.Helper()
	code, body := f.route(t, operator, "/v2/remote/policy", remoteproto.PolicyRequest{Version: remoteproto.Version, Operation: remoteproto.OperationPolicyReload})
	if code != want {
		t.Fatalf("reload %d %s", code, body)
	}
	return string(body)
}

func TestKeyListReadEndToEnd(t *testing.T) {
	f, keys, _ := keysFixture(t, keysOn, "card")
	s := f.door(t, keys["alice"])
	k := s.ask(t, "read", "card")
	if k.Principal != "alice" || len(k.GrantID) != 32 || !strings.HasPrefix(k.User, "b-") || k.Address != f.addr || k.GrantExpiresAt != "" {
		t.Fatalf("read credential %+v", k)
	}
	if out, errOut, err := s.run(t, k.User, nil, "git -C api log -1 --format=%s; pwd"); err != nil || out != "base\n"+k.WorkingDirectory+"\n" {
		t.Fatalf("key watcher: %q %v %s", out, err, errOut)
	}
}

func TestKeyListWriteEndToEnd(t *testing.T) {
	f, keys, _ := keysFixture(t, keysOn, "card")
	s := f.door(t, keys["alice"])
	if out, _, err := s.run(t, remotessh.CredentialUser, nil, "write card"); err == nil || !strings.Contains(out, `"not_holder"`) {
		t.Fatalf("write while worker holds the lease: %v %q", err, out)
	}
	f.holdFor(t, "card", "alice")
	k := s.ask(t, "write", "card")
	out, errOut, err := s.run(t, k.User, nil, "echo x > f")
	if raw, rerr := os.ReadFile(filepath.Join(k.WorkingDirectory, "f")); err != nil || rerr != nil || string(raw) != "x\n" {
		t.Fatalf("key writer: %q %v %s; file %q %v", out, err, errOut, raw, rerr)
	}
}

// Review Focus 1: a certificate beside the key never stops the door; renewal keeps a session.
func TestCredentialRenewWithCertificateBesideKey(t *testing.T) {
	f, keys, _ := keysFixture(t, keysOn, "card")
	s := f.door(t, keys["alice"])
	f.shift.Store(int64(-remoteca.WatcherValidity + 4*time.Second))
	short := s.ask(t, "read", "card")
	until, err := time.Parse(time.RFC3339, short.ValidBefore)
	if err != nil || time.Until(until) > 5*time.Second {
		t.Fatalf("short certificate valid before %s (%v)", short.ValidBefore, err)
	}
	l := s.start(t, short.User, nil, "echo started; exec sleep 30") // registered before its session ran
	f.shift.Store(0)
	renewed := s.ask(t, "read", "card") // the short certificate, still valid, beside the key
	time.Sleep(time.Until(until.Add(2 * time.Second)))
	if !l.running() {
		t.Fatalf("renewed session closed: %v %s", l.err, l.stderr.String())
	}
	s.certificate(t, short.Certificate) // now expired
	if again := s.ask(t, "read", "card"); again.GrantID != renewed.GrantID {
		t.Fatalf("answers beside an expired certificate: %+v", again)
	}
}

// Review Focus 4: release, stop and renew_admin cut a key writer and its certificate.
func TestKeyWriterCutOnRelease(t *testing.T) {
	for _, op := range []string{"release", "stop", "renew_admin"} {
		t.Run(op, func(t *testing.T) {
			f, keys, _ := keysFixture(t, keysOn, "card")
			f.holdFor(t, "card", "alice")
			s := f.door(t, keys["alice"])
			k := s.ask(t, "write", "card")
			l := s.start(t, k.User, nil, "echo started; exec sleep 30")
			if op == "renew_admin" {
				f.renewAdmin(t, "card")
			} else {
				f.op(t, op, "card")
			}
			_, at := f.scopes.fences()
			l.exitedBy(t, at.Add(2*time.Second), op)
			s.refused(t, k.User, op)
		})
	}
}

// startAll starts c's watcher, writer and idle ssh -N on card; it returns
// them, their stocks and users, and the watch scope.
func (f *fixture) startAll(t *testing.T, c client) ([]*live, []*stock, []string, string) {
	t.Helper()
	read, write := f.door(t, c), f.door(t, c)
	r, w := read.ask(t, "read", "card"), write.ask(t, "write", "card")
	watcher := read.start(t, r.User, nil, "echo started; exec sleep 30")
	scope := f.scopes.newest(t)
	ls := []*live{watcher, write.start(t, w.User, nil, "echo started; exec sleep 30"), write.start(t, w.User, nil)}
	return ls, []*stock{read, write}, []string{r.User, w.User}, scope
}

// Review Focus 3, P26 and P28: a reload without alice cuts her sessions, scope,
// certificates and key; the operator's watch never uses her key-list grant
// (refused without one of its own), and lives until its own grant goes.
func TestReloadCutsRemovedKeySessions(t *testing.T) {
	f, keys, path := keysFixture(t, keysOn, "card")
	f.holdFor(t, "card", "alice")
	ls, stocks, users, scope := f.startAll(t, keys["alice"])
	other := newClient(t)
	watch := remoteproto.WatchRequest{Version: remoteproto.Version, Operation: remoteproto.OperationWatcher, Key: "card", Principal: "alice", PublicKey: other.authorized}
	if code, body := f.route(t, operator, "/v2/remote/watch", watch); code != http.StatusForbidden {
		t.Fatalf("operator watch covered only by a key-list grant: %d %s", code, body)
	}
	g, w := remoteproto.Grant{}, remoteproto.WatchCredential{}
	code, body := f.route(t, operator, "/v2/remote/grants", remoteproto.GrantRequest{Version: remoteproto.Version, Operation: remoteproto.OperationGrantAdd, Principal: "alice", Key: "card"})
	result(t, code, body, &g)
	code, body = f.route(t, operator, "/v2/remote/watch", watch)
	if result(t, code, body, &w); w.GrantID != g.GrantID {
		t.Fatalf("operator watch named grant %s, want the operator's %s", w.GrantID, g.GrantID)
	}
	operatorGranted := f.watching(t, other, w).start(t, w.User, nil, "echo started; exec sleep 30")

	writeKeyPolicy(t, path, keys, "bob")
	reloaded := time.Now()
	f.reload(t, http.StatusOK)
	for i, l := range ls {
		l.exitedBy(t, reloaded.Add(2*time.Second), []string{"watcher", "writer", "idle"}[i])
	}
	// The scope is fenced after its connection closed, off the sweep: wait.
	for fenced, _ := f.scopes.fences(); !slices.Contains(fenced, scope); fenced, _ = f.scopes.fences() {
		if time.Now().After(reloaded.Add(2 * time.Second)) {
			t.Fatalf("watch scope %s not fenced within 2 s of the reload: %v", scope, fenced)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i, s := range stocks {
		s.refused(t, users[i], "removed key's certificate")
	}
	stocks[0].refused(t, remotessh.CredentialUser, "removed key at the door")
	if !operatorGranted.running() {
		t.Fatalf("an operator grant's watcher was cut by the reload: %s", operatorGranted.stderr.String())
	}
	removed := time.Now()
	f.ungrant(t, g.GrantID)
	operatorGranted.exitedBy(t, removed.Add(2*time.Second), "grant_remove")
}

// Review Focus 3 and 5: other sessions survive a reload; ReadFixed refuses a group-writable file.
func TestReloadKeepsUnchangedKeys(t *testing.T) {
	f, keys, path := keysFixture(t, keysOn, "card")
	c := newClient(t)
	cred, _ := f.credential(t, "card", c)
	socketWriter := f.stock(t, c, cred).start(t, cred.User, nil, "echo started; exec sleep 30")
	bob := f.door(t, keys["bob"])
	b := bob.ask(t, "read", "card")
	watcher := bob.start(t, b.User, nil, "echo started; exec sleep 30")
	writeKeyPolicy(t, path, keys, "bob")
	f.reload(t, http.StatusOK)
	loadPolicy = remotepolicy.LoadFrom
	_ = os.Chmod(path, 0660) // the refusal below fails if it did not apply
	if body := f.reload(t, http.StatusBadRequest); !strings.Contains(body, `"invalid_policy"`) || !strings.Contains(body, "group or world writable") {
		t.Fatalf("reload of a group-writable file: %s", body)
	}
	time.Sleep(2500 * time.Millisecond) // two sweeps
	if !socketWriter.running() || !watcher.running() {
		t.Fatalf("reload cut unchanged sessions: %s %s", socketWriter.stderr.String(), watcher.stderr.String())
	}
	if again := bob.ask(t, "read", "card"); again.GrantID != b.GrantID {
		t.Fatalf("bob's grant changed: %+v", again)
	}
}

func TestKeysOffRefusesCredentialUser(t *testing.T) {
	f, keys, _ := keysFixture(t, activation.Switches{RemoteWatchers: true}, "card")
	f.door(t, keys["alice"]).refused(t, remotessh.CredentialUser, "keys off")
	if s, _ := f.status(t, "card"); slices.Contains(s.Features, "keys") {
		t.Fatalf("features %v with remote_keys off", s.Features)
	}
}

// remote_keys alone: reload and write work; read answers watchers_off.
func TestKeysWithoutWatchers(t *testing.T) {
	f, keys, _ := keysFixture(t, activation.Switches{RemoteKeys: true}, "card")
	f.reload(t, http.StatusOK)
	if s, _ := f.status(t, "card"); !slices.Contains(s.Features, "keys") || slices.Contains(s.Features, "watchers") {
		t.Fatalf("features %v", s.Features)
	}
	s := f.door(t, keys["alice"])
	if out, _, err := s.run(t, remotessh.CredentialUser, nil, "read card"); err == nil || !strings.Contains(out, `"watchers_off"`) {
		t.Fatalf("read with watchers off: %v %q", err, out)
	}
	f.holdFor(t, "card", "alice")
	k := s.ask(t, "write", "card")
	if out, errOut, err := s.run(t, k.User, nil, "echo ok"); err != nil || out != "ok\n" {
		t.Fatalf("keys-only writer: %q %v %s", out, err, errOut)
	}
}
