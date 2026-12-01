//go:build linux && serviceidentityfixture

package remoteaccessit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// keyListPolicy lists publicKey as alice, reading and writing benchID.
func keyListPolicy(publicKey, benchID string) []byte {
	grant := func(mode string) string { return `{"mode":"` + mode + `","scope":"bench:` + benchID + `"}` }
	return []byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[{"name":"alice","principal":"alice","public_key":"` + publicKey + `","grants":[` + grant("read") + `,` + grant("write") + `]}]}`)
}

// keyDaemon is remotestate's own Lookup, grant cache and reload (no store),
// an answer issuing what the door would, and a lease's real remote scope.
// With issuers, verifier is remoteoidc's own (inline key sets only).
type keyDaemon struct {
	remotestate.Manager
	auth     *remoteca.Authority
	c        daemonConfig
	writer   execution.Execution
	verifier *remoteoidc.Verifier
}

// keyDoor serves the credential user when c carries a key list or issuers,
// and admits the claims while their grant is cached.
func keyDoor(cfg *remotessh.Config, auth *remoteca.Authority, c daemonConfig) (*keyDaemon, error) {
	if len(c.Policy) == 0 {
		return nil, nil
	}
	p, err := remotepolicy.Parse(c.Policy)
	if err != nil {
		return nil, err
	}
	k := &keyDaemon{Manager: remotestate.Manager{Policy: remotepolicy.NewLive(p), Keys: len(p.Keys) > 0, OIDC: len(p.Issuers) > 0, Grants: remotegrant.NewCache(nil)}, auth: auth, c: c}
	if k.Manager.OIDC {
		if err := remoteoidc.CheckPolicy(p); err != nil {
			return nil, err
		}
		jwks := &remoteoidc.Source{}
		jwks.Retain(p)
		k.verifier = remoteoidc.NewVerifier(jwks, nil)
	}
	k.writer = execution.Execution{ID: c.LayoutID, Root: c.Scopes, Phase: "running", Kind: execution.KindRemote}
	identity, err := execution.Host{}.Create(c.Scopes, k.writer.ID)
	if err != nil {
		return nil, err
	}
	k.writer.BootID, k.writer.HostID = identity.BootID, identity.HostID
	watcher := cfg.Admit
	cfg.Credential, cfg.Admit = k, func(got remoteca.Claims) (remotestate.Admission, error) {
		if got == c.Claims {
			return watcher(got)
		}
		return k.admit(got)
	}
	return k, k.ReloadPolicy(p)
}

// claims are mode's certificate claims, while a grant of that mode is cached.
func (k *keyDaemon) claims(mode string) (remoteca.Claims, bool) {
	for _, g := range k.Grants.All() {
		if g.Mode == mode {
			c := remoteca.Claims{BenchID: k.c.Claims.BenchID, Mode: mode, GrantID: g.ID, Principal: g.Principal}
			if mode == remotegrant.ModeWrite {
				c.LeaseID, c.Generation, c.ExecutionID = k.c.Claims.GrantID, 1, k.writer.ID
			}
			return c, true
		}
	}
	return remoteca.Claims{}, false
}

// Answer refuses a caller the key list does not name, as remoteapi does.
func (k *keyDaemon) Answer(_ context.Context, caller remotestate.Caller, publicKey, command string) ([]byte, uint32) {
	cmd, err := remoteproto.ParseDoorCommand(command)
	if err != nil || caller.Key == "" {
		return nil, 1
	}
	return k.issue(publicKey, cmd.Mode)
}

// issue is mode's certificate for publicKey, while a grant of that mode is cached.
func (k *keyDaemon) issue(publicKey, mode string) ([]byte, uint32) {
	c, ok := k.claims(mode)
	if !ok {
		return nil, 1
	}
	issue := k.auth.IssueWatcher
	if mode == remotegrant.ModeWrite {
		issue = k.auth.IssueWriter
	}
	issued, err := issue(publicKey, c, time.Now())
	if err != nil {
		return nil, 1
	}
	return []byte(issued.Line + "\n"), 0
}

func (k *keyDaemon) admit(got remoteca.Claims) (remotestate.Admission, error) {
	if want, ok := k.claims(got.Mode); !ok || got != want {
		return remotestate.Admission{}, remotestate.ErrRevoked
	}
	a := remotestate.Admission{Key: fixtureKey, BenchID: got.BenchID, LayoutID: k.c.LayoutID, Root: k.c.Root, Claims: got, Access: got.Mode}
	if got.Mode == remotegrant.ModeWrite {
		a.Holder, a.Execution = got.Principal, k.writer
	}
	return a, nil
}

// daemonCommands answers each line ("reload": an empty key list) with the
// session row count until stdin closes, then fences the lease's scope.
func daemonCommands(in *bufio.Reader, out *json.Encoder, k *keyDaemon, audit *memoryAudit) {
	for line, err := in.ReadString('\n'); err == nil; line, err = in.ReadString('\n') {
		var reply daemonReply
		if strings.TrimSpace(line) == "reload" && k != nil {
			if err := k.ReloadPolicy(remotepolicy.Policy{}); err != nil {
				reply.Error = err.Error()
			}
		}
		audit.mu.Lock()
		reply.Sessions = audit.n
		audit.mu.Unlock()
		_ = out.Encode(reply)
	}
	if k != nil {
		_ = execution.Host{}.Fence(&k.writer)
	}
}

func (f *watcherFixture) command(line string) daemonReply {
	f.t.Helper()
	var reply daemonReply
	if _, err := f.daemonIn.Write([]byte(line + "\n")); err != nil || f.daemonOut.Decode(&reply) != nil || reply.Error != "" {
		f.t.Fatalf("daemon %s: %v %s %s", line, err, reply.Error, f.daemonErr.String())
	}
	return reply
}

// ask asks the door for mode's certificate and keeps it beside the key.
func (f *watcherFixture) ask(mode string) { f.t.Helper(); f.askDoor("", mode+" "+fixtureKey) }

// askDoor runs command at the door with stdin, and keeps the certificate.
func (f *watcherFixture) askDoor(stdin, command string) {
	f.t.Helper()
	out, code := f.run(stdin, "ssh", append(f.options(), "-p", f.port, remotessh.CredentialUser+"@"+f.host, command)...)
	i := strings.Index(out, "ssh-ed25519-cert-v01@openssh.com ")
	if code != 0 || i < 0 {
		f.t.Fatalf("door %s (exit %d): %s\ndaemon: %s", command, code, out, f.daemonErr.String())
	}
	write(f.t, filepath.Join(f.client, "key-cert.pub"), []byte(strings.SplitN(out[i:], "\n", 2)[0]+"\n"), 0, 0, 0600)
}

func (f *watcherFixture) children() string {
	out, _ := exec.Command("pgrep", "-P", strconv.Itoa(f.daemon.Process.Pid)).Output()
	return string(out)
}

func TestInstalledKeyListSessions(t *testing.T) {
	f := installedWatcher(t, keyListPolicy)
	benches := filepath.Dir(f.bench)
	f.ask("write")
	out, code := f.ssh(`echo "UID=$(id -u)"; echo "BENCHES=$(ls ` + benches + ` 2>&1 | tr '\n' ' ')"; touch key-wrote && echo WROTE`)
	if _, err := os.Lstat(filepath.Join(f.bench, "key-wrote")); code != 0 || err != nil || !strings.Contains(out, "UID="+strconv.Itoa(int(f.p.PayloadUID))+"\n") || !strings.Contains(out, "BENCHES="+fixtureKey+" \n") || !strings.Contains(out, "WROTE\n") {
		t.Fatalf("key writer (exit %d, file %v):\n%s\ndaemon: %s", code, err, out, f.daemonErr.String())
	}
	t.Log("KEYS_WRITER_RUNS_AS_PAYLOAD")

	f.ask("read")
	if out, _ := f.ssh("touch x"); !strings.Contains(out, "Read-only file system") {
		t.Fatalf("key watcher touch:\n%s", out)
	}
	t.Log("KEYS_WATCHER_WRITES_EROFS")

	time.Sleep(time.Second) // the sessions above have been reaped
	children, rows := f.children(), f.command("audit").Sessions
	out, code = f.run("", "ssh", append(f.options(), "-t", "-p", f.port, remotessh.CredentialUser+"@"+f.host)...)
	if code == 0 || f.children() != children || f.command("audit").Sessions != rows {
		t.Fatalf("ssh -t credential@ (exit %d): %s\nchildren %q -> %q", code, out, children, f.children())
	}
	t.Log("KEYS_CREDENTIAL_NEVER_LAUNCHES")
	f.reloadFencesWatcher()
	t.Log("KEYS_RELOAD_FENCES_WATCHER")
}

// reloadFencesWatcher starts a watcher whose session leaves a process
// behind, empties the policy, and requires the watch scope and every process
// in it gone within 5 s.
func (f *watcherFixture) reloadFencesWatcher() {
	t := f.t
	t.Helper()
	procsGlob, key := filepath.Join(f.p.CgroupRoot, "*", "cgroup.procs"), filepath.Join(f.client, "key")
	before, _ := filepath.Glob(procsGlob)
	s := &stock{dir: f.client, key: key, cert: key + "-cert.pub", known: filepath.Join(f.client, "known_hosts"), host: f.host, port: f.port}
	if l := s.start(t, f.user, nil, "nohup sleep 600 >/dev/null 2>&1 & echo started; exec sleep 600"); l.first != "started" {
		t.Fatalf("key watcher never started: %q %s", l.first, l.stderr.String())
	}
	var procs string
	after, _ := filepath.Glob(procsGlob)
	for _, name := range after {
		if !slices.Contains(before, name) {
			procs = name
		}
	}
	scope := filepath.Dir(procs)
	raw, err := os.ReadFile(procs)
	pids := strings.Fields(string(raw))
	if procs == "" || err != nil || len(pids) < 2 {
		t.Fatalf("watch scope %q procs %v: %v", scope, pids, err)
	}
	f.command("reload")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, err := os.Lstat(scope)
		gone := errors.Is(err, os.ErrNotExist)
		for _, pid := range pids {
			n, _ := strconv.Atoi(pid)
			gone = gone && !alive(n)
		}
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the reload: scope %s (%v), procs %v\ndaemon: %s", scope, err, pids, f.daemonErr.String())
		}
	}
}
