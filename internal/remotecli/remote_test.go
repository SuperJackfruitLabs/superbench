package remotecli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// fakeSSH puts testdata/bin/ssh first on PATH and returns its argv file.
func fakeSSH(t *testing.T, reply any, exit string) (dir, argv string) {
	t.Helper()
	dir = t.TempDir()
	argv = filepath.Join(dir, "argv")
	raw, _ := json.Marshal(reply)
	if err := os.WriteFile(filepath.Join(dir, "reply"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	bin, _ := filepath.Abs("testdata/bin")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_SSH_ARGV", argv)
	t.Setenv("FAKE_SSH_REPLY", filepath.Join(dir, "reply"))
	t.Setenv("FAKE_SSH_EXIT", exit)
	return dir, argv
}

func identity(t *testing.T, dir string) string {
	t.Helper()
	id := filepath.Join(dir, "id")
	if err := os.WriteFile(id, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nsecretsecret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return id
}

func door(mode string) map[string]any {
	c := remoteproto.KeyCredential{Certificate: "ssh-ed25519-cert-v01@openssh.com AAAAcert", User: "b-x", Address: "100.64.0.1:2222", HostKey: "ssh-ed25519 AAAAhost", HostKeyFingerprint: "SHA256:h", Mode: mode, Principal: "alice", GrantID: "g1", ValidBefore: "2026-11-30T12:30:00Z", WorkingDirectory: "/w"}
	return map[string]any{"version": remoteproto.Version, "operation": remoteproto.OperationKeyCredential, "ok": true, "result": c}
}

func TestRemoteCredentialArgv(t *testing.T) {
	for _, mode := range []string{"read", "write"} {
		dir, argv := fakeSSH(t, door(mode), "0")
		id, kh := identity(t, dir), filepath.Join(dir, "known_hosts")
		args := []string{"--remote", "bench.example:2222", "--identity", id, "--known-hosts", kh, "card"}
		if mode == "write" {
			args = append([]string{"--mode", "write"}, args...)
		}
		var stdout, stderr bytes.Buffer
		if err := Run(context.Background(), "remote-credential", args, &stdout, &stderr); err != nil {
			t.Fatal(mode, err, stderr.String())
		}
		raw, _ := os.ReadFile(argv)
		want := strings.Join([]string{"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + kh,
			"-i", id, "-p", "2222", "-l", "credential", "bench.example", "--", mode, "card"}, "\n") + "\n"
		if string(raw) != want {
			t.Fatalf("%s argv:\n%s\nwant:\n%s", mode, raw, want)
		}
	}
}

func TestRemoteCredentialWritesCertificate(t *testing.T) {
	dir, _ := fakeSSH(t, door("read"), "0")
	id, kh := identity(t, dir), filepath.Join(dir, "kh")
	var stdout, stderr bytes.Buffer
	if err := Run(context.Background(), "remote-credential", []string{"--remote", "h:22", "--identity", id, "--known-hosts", kh, "card"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	cert := "ssh-ed25519-cert-v01@openssh.com AAAAcert\n"
	got, err := os.ReadFile(id + "-cert.pub")
	st, _ := os.Stat(id + "-cert.pub")
	if err != nil || string(got) != cert || st.Mode().Perm() != 0644 {
		t.Fatal("default certificate file", string(got), err)
	}
	var printed remoteproto.KeyCredential
	if json.Unmarshal(stdout.Bytes(), &printed) != nil || printed.Principal != "alice" || strings.Contains(stdout.String(), "secretsecret") {
		t.Fatal("printed", stdout.String())
	}
	out := filepath.Join(dir, "elsewhere.pub")
	if err := Run(context.Background(), "remote-credential", []string{"--remote", "h:22", "--identity", id, "--known-hosts", kh, "--certificate-out", out, "card"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != cert {
		t.Fatal("--certificate-out", string(got), err)
	}
}

func TestRemoteCredentialRefusal(t *testing.T) {
	refused := map[string]any{"version": remoteproto.Version, "operation": remoteproto.OperationKeyCredential, "ok": false,
		"error": map[string]string{"code": "not_holder", "message": "the workspace's lease is not held for this principal"}}
	dir, _ := fakeSSH(t, refused, "1")
	id := identity(t, dir)
	var stdout, stderr bytes.Buffer
	err := Run(context.Background(), "remote-credential", []string{"--remote", "h:22", "--identity", id, "--known-hosts", filepath.Join(dir, "kh"), "--mode", "write", "card"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "not_holder") {
		t.Fatal("error does not name the code", err)
	}
	if _, err := os.Stat(id + "-cert.pub"); !os.IsNotExist(err) || stdout.Len() != 0 {
		t.Fatal("certificate written or output printed on refusal")
	}
}

func TestRemoteCredentialRefusesBadFlags(t *testing.T) {
	dir, argv := fakeSSH(t, door("read"), "0")
	id, kh := identity(t, dir), filepath.Join(dir, "kh")
	pub := filepath.Join(dir, "id.pub")
	os.WriteFile(pub, []byte("ssh-ed25519 AAAA\n"), 0600)
	plain := filepath.Join(dir, "plain")
	os.WriteFile(plain, []byte("ssh-ed25519 AAAA\n"), 0600)
	for name, args := range map[string][]string{
		"pub-identity":   {"--remote", "h:22", "--identity", pub, "--known-hosts", kh, "card"},
		"not-a-key":      {"--remote", "h:22", "--identity", plain, "--known-hosts", kh, "card"},
		"no-known-hosts": {"--remote", "h:22", "--identity", id, "card"},
		"no-port":        {"--remote", "h", "--identity", id, "--known-hosts", kh, "card"},
		"bad-port":       {"--remote", "h:99999", "--identity", id, "--known-hosts", kh, "card"},
		"option-host":    {"--remote", "-oProxyCommand=x:22", "--identity", id, "--known-hosts", kh, "card"},
		"bad-mode":       {"--remote", "h:22", "--identity", id, "--known-hosts", kh, "--mode", "admin", "card"},
		"with-socket":    {"--remote", "h:22", "--socket", "/x", "--identity", id, "--known-hosts", kh, "card"},
		"no-key":         {"--remote", "h:22", "--identity", id, "--known-hosts", kh},
	} {
		var stdout, stderr bytes.Buffer
		if err := Run(context.Background(), "remote-credential", args, &stdout, &stderr); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if _, err := os.Stat(argv); err == nil {
			t.Fatalf("%s: ssh ran", name)
		}
	}
}

const testToken = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.c2lnbmF0dXJl"

func tokenFile(t *testing.T, dir string, mode os.FileMode, body string) string {
	p := filepath.Join(dir, "tok")
	os.WriteFile(p, []byte(body), mode)
	os.Chmod(p, mode)
	return p
}

func oidcRun(t *testing.T, dir, tok string, extra ...string) (string, error) {
	args := append([]string{"--remote", "h:22", "--identity", identity(t, dir), "--known-hosts", filepath.Join(dir, "kh"), "--id-token-file", tok}, append(extra, "card")...)
	var out, errb bytes.Buffer
	err := Run(context.Background(), "remote-credential", args, &out, &errb)
	return out.String() + errb.String(), err
}

func TestIDTokenFileNeedsRemote(t *testing.T) {
	if err := Run(context.Background(), "remote-credential", []string{"--socket", "/x", "--public-key", "/p", "--id-token-file", "/t", "card"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "need --remote") {
		t.Fatal(err)
	}
}

func TestIDTokenFileModeRefused(t *testing.T) {
	dir, argv := fakeSSH(t, door("read"), "0")
	for _, mode := range []os.FileMode{0644, 0640, 0604, 0660} {
		_, err := oidcRun(t, dir, tokenFile(t, dir, mode, testToken))
		if err == nil || !strings.Contains(err.Error(), "must not be readable by others (chmod 600)") || strings.Contains(err.Error(), testToken) {
			t.Fatalf("%v: err = %v", mode, err)
		}
	}
	if _, err := os.Stat(argv); err == nil {
		t.Fatal("ssh ran")
	}
}

func TestIDTokenOnStdinNotArgv(t *testing.T) {
	for _, viaStdin := range []bool{false, true} {
		reply := door("write")
		reply["operation"] = remoteproto.OperationOIDCCredential
		dir, argv := fakeSSH(t, reply, "0")
		got := filepath.Join(dir, "stdin")
		t.Setenv("FAKE_SSH_STDIN", got)
		tok := tokenFile(t, dir, 0600, testToken+"\n")
		if viaStdin {
			tok, cliStdin = "-", strings.NewReader(testToken+"\n")
			t.Cleanup(func() { cliStdin = os.Stdin })
		}
		out, err := oidcRun(t, dir, tok, "--mode", "write")
		if err != nil {
			t.Fatal(err, out)
		}
		raw, _ := os.ReadFile(argv)
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if strings.Contains(string(raw)+out, testToken) || lines[0] != "-T" || strings.Join(lines[len(lines)-4:], " ") != "-- oidc write card" {
			t.Fatalf("argv or output wrong:\n%s", raw)
		}
		if in, _ := os.ReadFile(got); string(in) != testToken+"\n" || !strings.Contains(out, `"mode":"write"`) {
			t.Fatalf("stdin = %q, reply = %s", in, out)
		}
	}
}

func TestIDTokenTooLarge(t *testing.T) {
	dir, _ := fakeSSH(t, door("read"), "0")
	for _, body := range []string{strings.Repeat("a", 8<<10+1), "\n"} {
		if _, err := oidcRun(t, dir, tokenFile(t, dir, 0600, body)); err == nil || strings.Contains(err.Error(), "aaaa") {
			t.Fatalf("err = %v", err)
		}
	}
	if out, err := oidcRun(t, dir, tokenFile(t, dir, 0600, strings.Repeat("a", 8<<10))); err != nil {
		t.Fatal("exactly 8 KiB refused:", err, out)
	}
}
