package remotecli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

const token = "0123456789abcdef0123456789abcdef"

var credential = remoteproto.Credential{
	Certificate: "ssh-ed25519-cert-v01@openssh.com AAAAcert", User: "b-" + strings.Repeat("b", 32), Address: "100.64.0.1:2222",
	WorkingDirectory: "/data/benches/card", HostKey: "ssh-ed25519 AAAAhost", HostKeyFingerprint: "SHA256:host", LeaseID: strings.Repeat("5", 32), Generation: 2, ValidBefore: "2026-11-24T12:30:00Z",
}

// serve runs a fake benchd socket that records each request body.
func serve(t *testing.T, handle func(path string, body []byte) (int, any)) (string, *[][]byte) {
	t.Helper()
	dir, err := os.MkdirTemp("", "rcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var seen [][]byte
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, body)
		status, result := handle(r.URL.Path, body)
		var operation map[string]string
		_ = json.Unmarshal(body, &operation)
		response := remoteproto.Response{Version: remoteproto.Version, Operation: operation["operation"], OK: status == 200}
		if status == 200 {
			response.Result, _ = json.Marshal(result)
		} else {
			response.Error = result.(*remoteproto.APIError)
		}
		raw, _ := json.Marshal(response)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write(raw)
	})}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	return socket, &seen
}

func TestRemoteCredentialCLI(t *testing.T) {
	socket, seen := serve(t, func(path string, body []byte) (int, any) {
		if path != "/v2/remote/credentials" {
			return 404, &remoteproto.APIError{Code: "not_found", Message: "unknown endpoint"}
		}
		return 200, credential
	})
	t.Setenv("BENCH_LEASE_TOKEN", token)
	dir := t.TempDir()
	public, out := filepath.Join(dir, "id.pub"), filepath.Join(dir, "id-cert.pub")
	if err := os.WriteFile(public, []byte("ssh-ed25519 AAAAkey agent@hub\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run(context.Background(), "remote-credential", []string{"--socket", socket, "--public-key", public, "--certificate-out", out, "card"}, &stdout, &stderr); err != nil {
		t.Fatal(err, stderr.String())
	}
	request, err := remoteproto.ParseCredentialRequest((*seen)[0])
	if err != nil || request.LeaseToken != token || request.Key != "card" || request.PublicKey != "ssh-ed25519 AAAAkey agent@hub" {
		t.Fatal("request", request, err)
	}
	var printed remoteproto.Credential
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil || printed != credential {
		t.Fatal("printed", stdout.String(), err)
	}
	if !bytes.Contains(stdout.Bytes(), []byte(`"working_directory":"/data/benches/card"`)) {
		t.Fatal("working_directory not printed", stdout.String())
	}
	if bytes.Contains(stdout.Bytes(), []byte(token)) || bytes.Contains(stderr.Bytes(), []byte(token)) {
		t.Fatal("output shows the lease token")
	}
	written, err := os.ReadFile(out)
	if err != nil || string(written) != credential.Certificate+"\n" {
		t.Fatal("certificate file", string(written), err)
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0644 {
		t.Fatal("certificate file mode", st.Mode(), err)
	}
	if err := Run(context.Background(), "remote-credential", []string{"--socket", socket, "--public-key", public, "--token", strings.Repeat("a", 32), "card"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if request, _ = remoteproto.ParseCredentialRequest((*seen)[1]); request.LeaseToken != strings.Repeat("a", 32) {
		t.Fatal("--token not used")
	}
}

func TestRemoteCredentialCLIRefusals(t *testing.T) {
	socket, seen := serve(t, func(string, []byte) (int, any) {
		return 409, &remoteproto.APIError{Code: "conflict", Message: "lease is not usable for remote work"}
	})
	public := filepath.Join(t.TempDir(), "id.pub")
	if err := os.WriteFile(public, []byte("ssh-ed25519 AAAAkey\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BENCH_LEASE_TOKEN", token)
	for name, args := range map[string][]string{
		"no-socket": {"--public-key", public, "card"},
		"no-public": {"--socket", socket, "card"},
		"no-key":    {"--socket", socket, "--public-key", public},
		"two-keys":  {"--socket", socket, "--public-key", public, "card", "other"},
	} {
		if err := Run(context.Background(), "remote-credential", args, io.Discard, io.Discard); err == nil {
			t.Error(name, "accepted")
		}
	}
	if len(*seen) != 0 {
		t.Fatal("refused invocation reached the socket")
	}
	t.Setenv("BENCH_LEASE_TOKEN", "")
	if err := Run(context.Background(), "remote-credential", []string{"--socket", socket, "--public-key", public, "card"}, io.Discard, io.Discard); err == nil || len(*seen) != 0 {
		t.Fatal("missing token accepted", err)
	}
	t.Setenv("BENCH_LEASE_TOKEN", token)
	err := Run(context.Background(), "remote-credential", []string{"--socket", socket, "--public-key", public, "card"}, io.Discard, io.Discard)
	var api *remoteproto.APIError
	if !errors.As(err, &api) || api.Code != "conflict" || strings.Contains(err.Error(), token) {
		t.Fatal("refusal", err)
	}
}

func TestRemoteStatusCLI(t *testing.T) {
	grantID := strings.Repeat("c", 32)
	status := remoteproto.Status{Address: "100.64.0.1:2222", HostKeyFingerprint: "SHA256:host", Remote: []remoteproto.RemoteExecution{{Key: "card", Generation: 1}}, Certificates: []remoteproto.Certificate{{Serial: 1 << 62, Key: "card"}},
		Sessions:    []remoteproto.Session{{ID: 2, Key: "card", Kind: "shell", Access: "read", GrantID: grantID, Principal: "alice"}, {ID: 1, Key: "card", Kind: "exec", Access: "write"}},
		WebSessions: []remoteproto.WebSession{{Principal: "acme:carol", Method: "oidc", Source: "192.0.2.7", StartedAt: "2026-12-03T09:00:00Z"}}}
	socket, seen := serve(t, func(path string, body []byte) (int, any) { return 200, status })
	var stdout bytes.Buffer
	if err := Run(context.Background(), "remote-status", []string{"--socket", socket, "card"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	if r, err := remoteproto.ParseStatusRequest((*seen)[0]); err != nil || r.Key != "card" {
		t.Fatal("status request", r, err)
	}
	var printed remoteproto.Status
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil || printed.Certificates[0].Serial != 1<<62 || printed.Address != status.Address {
		t.Fatal("printed", stdout.String(), err)
	}
	// Each session's access, and a watcher's grant and principal, are shown.
	if len(printed.Sessions) != 2 || printed.Sessions[0] != status.Sessions[0] || printed.Sessions[1] != status.Sessions[1] || !strings.Contains(stdout.String(), `"access": "read"`) && !strings.Contains(stdout.String(), `"access":"read"`) {
		t.Fatal("printed sessions", stdout.String())
	}
	// Open web sessions are shown beside the SSH sessions.
	if len(printed.WebSessions) != 1 || printed.WebSessions[0] != status.WebSessions[0] || !strings.Contains(stdout.String(), `"web_sessions"`) {
		t.Fatal("printed web sessions", stdout.String())
	}
	if err := Run(context.Background(), "remote-status", []string{"--socket", socket}, io.Discard, io.Discard); err != nil {
		t.Fatal("status for every key", err)
	}
	if r, _ := remoteproto.ParseStatusRequest((*seen)[1]); r.Key != "" {
		t.Fatal("keyless status sent a key")
	}
	if err := Run(context.Background(), "remote-other", nil, io.Discard, io.Discard); err == nil {
		t.Fatal("unknown operation accepted")
	}
}

func TestRemoteGrantAndWatchCLI(t *testing.T) {
	grantID := strings.Repeat("c", 32)
	grant := remoteproto.Grant{GrantID: grantID, Principal: "alice", Scope: "label:board=a", Mode: "read", CreatedBy: "operator:1000", CreatedAt: "2026-11-24T12:00:00Z"}
	watcher := remoteproto.WatchCredential{Certificate: "ssh-ed25519-cert-v01@openssh.com AAAAwatch", User: "b-" + strings.Repeat("b", 32), Address: "100.64.0.1:2222", HostKey: "ssh-ed25519 AAAAhost", HostKeyFingerprint: "SHA256:host",
		GrantID: grantID, Principal: "alice", ValidBefore: "2026-11-24T12:15:00Z", WorkingDirectory: "/data/benches/card", GrantExpiresAt: ""}
	socket, seen := serve(t, func(path string, body []byte) (int, any) {
		var op struct{ Operation string }
		_ = json.Unmarshal(body, &op)
		switch {
		case path == "/v2/remote/watch":
			return 200, watcher
		case path == "/v2/remote/grants" && op.Operation == "grant_list":
			return 200, remoteproto.GrantList{Grants: []remoteproto.Grant{grant}}
		case path == "/v2/remote/grants":
			return 200, grant
		}
		return 404, &remoteproto.APIError{Code: "not_found", Message: "unknown endpoint"}
	})
	dir := t.TempDir()
	public, out := filepath.Join(dir, "id.pub"), filepath.Join(dir, "id-cert.pub")
	if err := os.WriteFile(public, []byte("ssh-ed25519 AAAAkey agent@hub\n"), 0600); err != nil {
		t.Fatal(err)
	}
	v := `{"version":"` + remoteproto.Version + `",`
	for _, c := range []struct {
		op   string
		args []string
		body string
		want any
	}{
		{"remote-grant", []string{"--socket", socket, "add", "--principal", "alice", "--scope", "label:board=a"}, v + `"operation":"grant_add","principal":"alice","scope":"label:board=a"}`, grant},
		{"remote-grant", []string{"--socket", socket, "add", "--principal", "alice", "card"}, v + `"operation":"grant_add","principal":"alice","key":"card"}`, grant},
		{"remote-grant", []string{"--socket", socket, "remove", grantID}, v + `"operation":"grant_remove","grant_id":"` + grantID + `"}`, grant},
		{"remote-grant", []string{"--socket", socket, "list"}, v + `"operation":"grant_list"}`, remoteproto.GrantList{Grants: []remoteproto.Grant{grant}}},
		{"remote-grant", []string{"--socket", socket, "list", "--principal", "alice", "card"}, v + `"operation":"grant_list","principal":"alice","key":"card"}`, remoteproto.GrantList{Grants: []remoteproto.Grant{grant}}},
		{"remote-watch", []string{"--socket", socket, "--principal", "alice", "--public-key", public, "--certificate-out", out, "card"}, v + `"operation":"watcher_certificate","key":"card","principal":"alice","public_key":"ssh-ed25519 AAAAkey agent@hub"}`, watcher},
	} {
		var stdout, stderr bytes.Buffer
		if err := Run(context.Background(), c.op, c.args, &stdout, &stderr); err != nil {
			t.Fatal(c.args, err, stderr.String())
		}
		if got := string((*seen)[len(*seen)-1]); got != c.body {
			t.Errorf("%v sent %s, want %s", c.args, got, c.body)
		}
		want, _ := json.Marshal(c.want)
		if stdout.String() != string(want)+"\n" {
			t.Errorf("%v printed %s, want %s", c.args, stdout.String(), want)
		}
	}
	if written, err := os.ReadFile(out); err != nil || string(written) != watcher.Certificate+"\n" {
		t.Fatal("certificate file", string(written), err)
	}

	before := time.Now().UTC().Truncate(time.Second)
	if err := Run(context.Background(), "remote-grant", []string{"--socket", socket, "add", "--principal", "alice", "--expires", "8h", "card"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC()
	r, err := remoteproto.ParseGrantRequest((*seen)[len(*seen)-1])
	expires, perr := time.Parse(time.RFC3339, r.ExpiresAt)
	if err != nil || perr != nil || expires.Before(before.Add(8*time.Hour)) || expires.After(after.Add(8*time.Hour)) {
		t.Fatal("--expires", r, err, perr)
	}

	sent := len(*seen)
	for name, c := range map[string]struct {
		op   string
		args []string
	}{
		"no-socket":       {"remote-grant", []string{"list"}},
		"no-verb":         {"remote-grant", []string{"--socket", socket}},
		"unknown-verb":    {"remote-grant", []string{"--socket", socket, "grant"}},
		"scope-and-key":   {"remote-grant", []string{"--socket", socket, "add", "--principal", "alice", "--scope", "label:board=a", "card"}},
		"neither":         {"remote-grant", []string{"--socket", socket, "add", "--principal", "alice"}},
		"no-principal":    {"remote-grant", []string{"--socket", socket, "add", "card"}},
		"negative-expiry": {"remote-grant", []string{"--socket", socket, "add", "--principal", "alice", "--expires", "-1h", "card"}},
		"remove-no-id":    {"remote-grant", []string{"--socket", socket, "remove"}},
		"remove-bad-id":   {"remote-grant", []string{"--socket", socket, "remove", "nothex"}},
		"list-two-keys":   {"remote-grant", []string{"--socket", socket, "list", "a", "b"}},
		"watch-no-key":    {"remote-watch", []string{"--socket", socket, "--principal", "alice", "--public-key", public}},
		"watch-no-public": {"remote-watch", []string{"--socket", socket, "--principal", "alice", "card"}},
		"watch-no-princ":  {"remote-watch", []string{"--socket", socket, "--public-key", public, "card"}},
		"watch-bad-princ": {"remote-watch", []string{"--socket", socket, "--principal", "a b", "--public-key", public, "card"}},
		"watch-two-keys":  {"remote-watch", []string{"--socket", socket, "--principal", "alice", "--public-key", public, "a", "b"}},
		"watch-no-socket": {"remote-watch", []string{"--principal", "alice", "--public-key", public, "card"}},
	} {
		if err := Run(context.Background(), c.op, c.args, io.Discard, io.Discard); err == nil {
			t.Error(name, "accepted")
		}
	}
	// M6: flags precede the key, so the usage shows --expires before it.
	err = Run(context.Background(), "remote-grant", []string{"--socket", socket, "add", "--principal", "alice", "card", "--expires", "8h"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "add --principal P [--expires 8h] (--scope SCOPE | KEY)") {
		t.Errorf("add with --expires after the key: %v", err)
	}
	if len(*seen) != sent {
		t.Fatal("refused invocation reached the socket")
	}
}

func TestRemotePolicyCLI(t *testing.T) {
	summary := remoteproto.PolicySummary{KeysEnabled: true, Coordinators: []remoteproto.PolicyCoordinator{}, Keys: []remoteproto.PolicyKey{{Name: "alice", Principal: "alice", Fingerprint: "SHA256:a", Grants: []remoteproto.PolicyKeyGrant{}}}}
	socket, seen := serve(t, func(path string, body []byte) (int, any) {
		if path != "/v2/remote/policy" {
			return 404, &remoteproto.APIError{Code: "not_found", Message: "unknown endpoint"}
		}
		return 200, summary
	})
	want, _ := json.Marshal(summary)
	for verb, op := range map[string]string{"show": "policy_show", "reload": "policy_reload"} {
		var stdout, stderr bytes.Buffer
		if err := Run(context.Background(), "remote-policy", []string{"--socket", socket, verb}, &stdout, &stderr); err != nil {
			t.Fatal(verb, err, stderr.String())
		}
		if got := string((*seen)[len(*seen)-1]); got != `{"version":"`+remoteproto.Version+`","operation":"`+op+`"}` {
			t.Errorf("%s sent %s", verb, got)
		}
		if stdout.String() != string(want)+"\n" {
			t.Errorf("%s printed %s", verb, stdout.String())
		}
	}
	sent := len(*seen)
	for _, args := range [][]string{{"--socket", socket}, {"--socket", socket, "edit"}, {"--socket", socket, "show", "extra"}, {"show"}} {
		if err := Run(context.Background(), "remote-policy", args, io.Discard, io.Discard); err == nil {
			t.Error("accepted", args)
		}
	}
	if len(*seen) != sent {
		t.Fatal("a refused invocation reached the socket")
	}
}
