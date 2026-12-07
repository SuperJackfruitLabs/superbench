package remotecli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// attachSSH installs a fake ssh that appends each call's argv to a log (calls
// separated by "--call--"). A call with -s is the attach: it records the
// permissions of the directory holding its known_hosts and a copy of the
// certificate, then exits FAKE_ATTACH_EXIT or sleeps while FAKE_ATTACH_SLEEP
// is set. With FAKE_STDIN set it first keeps its standard input; with
// FAKE_ATTACH_255 set it exits 255 while a child keeps its output open for
// 2 s and marks .exited. Any other call is the door: it prints the canned
// reply.
func attachSSH(t *testing.T, reply any) (dir, log string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(dir, "log")
	raw, _ := json.Marshal(reply)
	script := `#!/bin/sh
echo --call-- >> "$FAKE_LOG"
for a in "$@"; do printf '%s\n' "$a" >> "$FAKE_LOG"; done
attach=
for a in "$@"; do
  case "$a" in -s) attach=1;; UserKnownHostsFile=*) kh="${a#UserKnownHostsFile=}";; CertificateFile=*) cert="${a#CertificateFile=}";; esac
done
if [ -n "$attach" ]; then
  ls -ld "$(dirname "$kh")" > "$FAKE_LOG.mode"
  cp "$cert" "$FAKE_LOG.cert"
  cp "$kh" "$FAKE_LOG.kh"
  if [ -n "$FAKE_STDIN" ]; then cat > "$FAKE_LOG.stdin"; fi
  if [ -n "$FAKE_ATTACH_255" ]; then (sleep 0.3; : > "$FAKE_LOG.exited"; sleep 2) & exit 255; fi
  if [ -n "$FAKE_ATTACH_SLEEP" ]; then : > "$FAKE_LOG.started"; exec sleep 30; fi
  exit "${FAKE_ATTACH_EXIT:-0}"
fi
cat "$FAKE_REPLY"
`
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "reply"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_LOG", log)
	t.Setenv("FAKE_REPLY", filepath.Join(dir, "reply"))
	return dir, log
}

func calls(t *testing.T, log string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, c := range strings.Split(string(raw), "--call--\n")[1:] {
		out = append(out, strings.Split(strings.TrimSuffix(c, "\n"), "\n"))
	}
	return out
}

func attachFlag(argv []string, prefix string) string {
	for _, a := range argv {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix)
		}
	}
	return ""
}

func watcherSocket(t *testing.T) (socket string, seen *[][]byte) {
	return serve(t, func(path string, body []byte) (int, any) {
		return 200, remoteproto.WatchCredential{Certificate: "ssh-ed25519-cert-v01@openssh.com AAAAwatch", User: "b-abc", Address: "100.64.0.1:2222",
			HostKey: "ssh-ed25519 AAAAhost root@box", HostKeyFingerprint: "SHA256:h", GrantID: strings.Repeat("a", 32), Principal: "alice", ValidBefore: "2026-12-07T12:30:00Z", WorkingDirectory: "/w"}
	})
}

func TestAttachBuildsPinnedSSH(t *testing.T) {
	dir, log := attachSSH(t, nil)
	id := identity(t, dir)
	os.WriteFile(id+".pub", []byte("ssh-ed25519 AAAAkey me@here\n"), 0o600)
	socket, seen := watcherSocket(t)
	var stdout, stderr strings.Builder
	if err := Run(context.Background(), "attach", []string{"--socket", socket, "--principal", "alice", "--identity", id, "card"}, &stdout, &stderr); err != nil {
		t.Fatal(err, stderr.String())
	}
	req, err := remoteproto.ParseWatchRequest((*seen)[0])
	if err != nil || req.Key != "card" || req.Principal != "alice" || req.PublicKey != "ssh-ed25519 AAAAkey me@here" {
		t.Fatal("watch request", req, err)
	}
	c := calls(t, log)
	if len(c) != 1 {
		t.Fatal("ssh calls", c)
	}
	known, cert := attachFlag(c[0], "UserKnownHostsFile="), attachFlag(c[0], "CertificateFile=")
	want := []string{"-s", "-o", "UserKnownHostsFile=" + known, "-o", "GlobalKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=yes", "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "ControlMaster=no", "-o", "ControlPath=none", "-i", id, "-o", "CertificateFile=" + cert, "-p", "2222", "b-abc@100.64.0.1", "superbench-attach"}
	if strings.Join(c[0], "\n") != strings.Join(want, "\n") {
		t.Fatalf("argv:\n%q\nwant:\n%q", c[0], want)
	}
	if filepath.Dir(known) != filepath.Dir(cert) || strings.HasPrefix(known, filepath.Dir(id)) {
		t.Fatal("pin and certificate not in a private temporary directory", known, cert)
	}
	if got, _ := os.ReadFile(log + ".kh"); string(got) != "[100.64.0.1]:2222 ssh-ed25519 AAAAhost\n" {
		t.Fatalf("known_hosts %q", got)
	}
	if got, _ := os.ReadFile(log + ".cert"); string(got) != "ssh-ed25519-cert-v01@openssh.com AAAAwatch\n" {
		t.Fatalf("certificate %q", got)
	}
	if strings.Contains(strings.Join(c[0], " "), "secretsecret") {
		t.Fatal("private key in argv")
	}
}

func TestAttachTempDirPrivateAndRemoved(t *testing.T) {
	dir, log := attachSSH(t, nil)
	id := identity(t, dir)
	os.WriteFile(id+".pub", []byte("ssh-ed25519 AAAAkey\n"), 0o600)
	socket, _ := watcherSocket(t)
	args := []string{"--socket", socket, "--principal", "alice", "--identity", id, "card"}

	if err := Run(context.Background(), "attach", args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if mode, _ := os.ReadFile(log + ".mode"); !strings.HasPrefix(string(mode), "drwx------") {
		t.Fatalf("directory mode %q", mode)
	}
	tmp := filepath.Dir(attachFlag(calls(t, log)[0], "UserKnownHostsFile="))
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("temporary directory left after a normal exit")
	}

	// A signal (the CLI's context is cancelled by SIGINT/SIGTERM) removes it too.
	os.Remove(log)
	t.Setenv("FAKE_ATTACH_SLEEP", "1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, "attach", args, io.Discard, io.Discard) }()
	started := false
	for i := 0; i < 500 && !started; i++ {
		_, err := os.Stat(log + ".started")
		started = err == nil
		time.Sleep(10 * time.Millisecond)
	}
	if !started {
		t.Fatal("the fake ssh did not start attaching within 5 s")
	}
	tmp = filepath.Dir(attachFlag(calls(t, log)[0], "UserKnownHostsFile="))
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 2 || entries[0].Name() != "cert.pub" || entries[1].Name() != "known_hosts" {
		t.Fatal("temporary directory should hold only cert.pub and known_hosts while attached", entries, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("leaving with Ctrl-C is quiet and exits 0, got", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attach did not stop")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("temporary directory left after a signal")
	}
}

func TestAttachPassesSSHExitStatus(t *testing.T) {
	dir, _ := attachSSH(t, nil)
	id := identity(t, dir)
	os.WriteFile(id+".pub", []byte("ssh-ed25519 AAAAkey\n"), 0o600)
	socket, _ := watcherSocket(t)
	t.Setenv("FAKE_ATTACH_EXIT", "1")
	err := Run(context.Background(), "attach", []string{"--socket", socket, "--principal", "alice", "--identity", id, "card"}, io.Discard, io.Discard)
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatal("exit status not passed through", err)
	}
}

// attach is watch-only: ssh gets no standard input, so nothing typed is
// even sent to the host.
func TestAttachSendsNoInput(t *testing.T) {
	dir, log := attachSSH(t, nil)
	id := identity(t, dir)
	os.WriteFile(id+".pub", []byte("ssh-ed25519 AAAAkey\n"), 0o600)
	socket, _ := watcherSocket(t)
	cliStdin = strings.NewReader("typed\n")
	t.Cleanup(func() { cliStdin = os.Stdin })
	t.Setenv("FAKE_STDIN", "1")
	if err := Run(context.Background(), "attach", []string{"--socket", socket, "--principal", "alice", "--identity", id, "card"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(log + ".stdin"); err != nil || len(got) != 0 {
		t.Fatalf("ssh read %q from standard input (%v)", got, err)
	}
}

// Ctrl-C reaches ssh too, which may exit 255 before attach's own cancel
// kills it: with the context cancelled that is still the quiet way out.
func TestAttachQuietWhenCancelRacesSSHExit(t *testing.T) {
	dir, log := attachSSH(t, nil)
	id := identity(t, dir)
	os.WriteFile(id+".pub", []byte("ssh-ed25519 AAAAkey\n"), 0o600)
	socket, _ := watcherSocket(t)
	t.Setenv("FAKE_ATTACH_255", "1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, "attach", []string{"--socket", socket, "--principal", "alice", "--identity", id, "card"}, io.Discard, io.Discard)
	}()
	exited := false
	for i := 0; i < 500 && !exited; i++ {
		_, err := os.Stat(log + ".exited")
		exited = err == nil
		time.Sleep(10 * time.Millisecond)
	}
	if !exited {
		t.Fatal("the fake ssh did not exit within 5 s")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("a cancelled attach is quiet whatever ssh exited with, got", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attach did not stop")
	}
}

func TestAttachUsesDoorOffHost(t *testing.T) {
	c := remoteproto.KeyCredential{Certificate: "ssh-ed25519-cert-v01@openssh.com AAAAdoor", User: "b-x", Address: "10.0.0.5:2222", PublicAddress: "bench.example:2200", HostKey: "ssh-ed25519 AAAAhost", HostKeyFingerprint: "SHA256:h", Mode: "read", Principal: "alice", GrantID: "g1", ValidBefore: "2026-12-07T12:30:00Z", WorkingDirectory: "/w"}
	dir, log := attachSSH(t, map[string]any{"version": remoteproto.Version, "operation": remoteproto.OperationKeyCredential, "ok": true, "result": c})
	id, kh := identity(t, dir), filepath.Join(dir, "known_hosts")
	if err := Run(context.Background(), "attach", []string{"--remote", "door.example:22", "--identity", id, "--known-hosts", kh, "card"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	got := calls(t, log)
	if len(got) != 2 {
		t.Fatal("want the door call then the attach", got)
	}
	door := strings.Join(got[0], "\n")
	wantDoor := strings.Join([]string{"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + kh,
		"-i", id, "-p", "22", "-l", "credential", "door.example", "--", "read", "card"}, "\n")
	if door != wantDoor {
		t.Fatalf("door argv:\n%s\nwant:\n%s", door, wantDoor)
	}
	a := got[1]
	if a[0] != "-s" || a[len(a)-2] != "b-x@bench.example" || a[len(a)-1] != "superbench-attach" || attachFlag(a, "StrictHostKeyChecking=") != "yes" {
		t.Fatal("attach argv", a)
	}
	if b, _ := os.ReadFile(log + ".cert"); string(b) != "ssh-ed25519-cert-v01@openssh.com AAAAdoor\n" {
		t.Fatalf("certificate %q", b)
	}
	if b, _ := os.ReadFile(log + ".kh"); string(b) != "[bench.example]:2200 ssh-ed25519 AAAAhost\n" {
		t.Fatalf("known_hosts %q", b)
	}
	if _, err := os.Stat(id + "-cert.pub"); !os.IsNotExist(err) {
		t.Fatal("certificate left beside the user's key")
	}
}

func TestAttachRefusesBadFlags(t *testing.T) {
	dir, log := attachSSH(t, nil)
	id := identity(t, dir)
	for name, args := range map[string][]string{
		"none":         {"card"},
		"both":         {"--socket", "s", "--remote", "h:22", "--identity", id, "card"},
		"no-key":       {"--socket", "s", "--principal", "p", "--identity", id},
		"no-principal": {"--socket", "s", "--identity", id, "card"},
		"no-hosts":     {"--remote", "h:22", "--identity", id, "card"},
		"pub-identity": {"--socket", "s", "--principal", "p", "--identity", id + ".pub", "card"},
	} {
		if err := Run(context.Background(), "attach", args, io.Discard, io.Discard); err == nil {
			t.Error(name, "accepted")
		}
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("ssh ran for a refused invocation")
	}
}
