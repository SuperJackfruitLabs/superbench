package remotecli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

const testLoginURL = "https://100.64.0.9:8443/key-login#Ab0_-Ab0_-Ab0_-Ab0_-Ab0_-Ab0_-Ab0_-Ab0_-xyz"

func webLoginReply(url string) map[string]any {
	return map[string]any{"version": remoteproto.Version, "operation": remoteproto.OperationWebLogin, "ok": true, "result": map[string]string{"url": url}}
}

// opened replaces the browser opener for the test and returns what it was
// asked to open.
func opened(t *testing.T) *[]string {
	t.Helper()
	var got []string
	old := openURL
	openURL = func(_ context.Context, u string) error { got = append(got, u); return nil }
	t.Cleanup(func() { openURL = old })
	return &got
}

func TestWebLoginCLIPrintsURL(t *testing.T) {
	dir, argv := fakeSSH(t, webLoginReply(testLoginURL), "0")
	id, kh := identity(t, dir), filepath.Join(dir, "known_hosts")
	urls := opened(t)
	var stdout, stderr bytes.Buffer
	if err := Run(context.Background(), "web-login", []string{"--door", "bench.example:2222", "--identity", id, "--known-hosts", kh}, &stdout, &stderr); err != nil {
		t.Fatal(err, stderr.String())
	}
	if stdout.String() != testLoginURL+"\n" || len(*urls) != 0 {
		t.Fatal("printed", stdout.String(), "opened", *urls)
	}
	raw, _ := os.ReadFile(argv)
	want := strings.Join([]string{"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + kh,
		"-i", id, "-p", "2222", "-l", "credential", "bench.example", "--", "web-login"}, "\n") + "\n"
	if string(raw) != want {
		t.Fatalf("argv:\n%s\nwant:\n%s", raw, want)
	}

	stdout.Reset()
	if err := Run(context.Background(), "web-login", []string{"--door", "bench.example:2222", "--identity", id, "--known-hosts", kh, "--open"}, &stdout, &stderr); err != nil {
		t.Fatal(err, stderr.String())
	}
	if stdout.String() != testLoginURL+"\n" || len(*urls) != 1 || (*urls)[0] != testLoginURL {
		t.Fatal("--open", stdout.String(), *urls)
	}
}

func TestWebLoginCLIRefusals(t *testing.T) {
	refused := map[string]any{"version": remoteproto.Version, "operation": remoteproto.OperationWebLogin, "ok": false,
		"error": map[string]string{"code": "web_off", "message": "web is off"}}
	for name, c := range map[string]struct {
		reply      any
		exit, want string
	}{
		"refusal":      {refused, "1", "web_off"},
		"bad-url":      {webLoginReply("javascript:alert(1)"), "0", "not a web sign-in link"},
		"plain-off-lo": {webLoginReply(strings.Replace(testLoginURL, "https", "http", 1)), "0", "not a web sign-in link"},
		"ssh-failed":   {"", "255", "ssh failed"},
	} {
		dir, _ := fakeSSH(t, c.reply, c.exit)
		id := identity(t, dir)
		urls := opened(t)
		var stdout, stderr bytes.Buffer
		err := Run(context.Background(), "web-login", []string{"--door", "h:22", "--identity", id, "--known-hosts", filepath.Join(dir, "kh"), "--open"}, &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), c.want) || stdout.Len() != 0 || len(*urls) != 0 {
			t.Errorf("%s: %v %q %v", name, err, stdout.String(), *urls)
		}
	}
	dir, argv := fakeSSH(t, webLoginReply(testLoginURL), "0")
	id, kh := identity(t, dir), filepath.Join(dir, "kh")
	for name, args := range map[string][]string{
		"no-door":        {"--identity", id, "--known-hosts", kh},
		"no-identity":    {"--door", "h:22", "--known-hosts", kh},
		"no-known-hosts": {"--door", "h:22", "--identity", id},
		"no-port":        {"--door", "h", "--identity", id, "--known-hosts", kh},
		"extra-arg":      {"--door", "h:22", "--identity", id, "--known-hosts", kh, "card"},
	} {
		var stdout, stderr bytes.Buffer
		err := Run(context.Background(), "web-login", args, &stdout, &stderr)
		if err == nil || name != "no-port" && !strings.HasPrefix(err.Error(), "usage: bench web-login") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := os.Stat(argv); !os.IsNotExist(err) {
		t.Error("ssh ran for refused flags")
	}
}
