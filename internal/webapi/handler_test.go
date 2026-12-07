package webapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteapi"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
)

const relay, stranger, operator = 4242, 4243, 1

const (
	webClient = "web-client-1"
	nonce     = "0123456789abcdefghij"
)

// scopes stands in for the host's cgroups and records every fence.
type scopes struct {
	mu      sync.Mutex
	created []string
	fenced  []string
}

func (s *scopes) Create(_, id string) (execution.Identity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, id)
	return execution.Identity{BootID: "test-boot", HostID: "test-host"}, nil
}
func (s *scopes) Fence(e *execution.Execution) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fenced = append(s.fenced, e.ID)
	return nil
}
func (s *scopes) Empty(*execution.Execution) error           { return nil }
func (s *scopes) Present(*execution.Execution) (bool, error) { return true, nil }
func (s *scopes) log() (created, fenced []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.created), slices.Clone(s.fenced)
}

// launcher runs each command with bash in the bench root, as this user, and
// records the scope each ran in.
type launcher struct {
	home string
	mu   sync.Mutex
	ran  []string
}

type process struct{ cmd *exec.Cmd }

func (p process) Wait() (int, string, error) {
	err := p.cmd.Wait()
	if p.cmd.ProcessState == nil {
		return -1, "", err
	}
	if ws := p.cmd.ProcessState.Sys().(syscall.WaitStatus); ws.Signaled() {
		return -1, ws.Signal().String(), nil
	}
	return p.cmd.ProcessState.ExitCode(), "", nil
}
func (p process) Terminate() { _ = p.cmd.Process.Kill() }

func (l *launcher) Start(_ context.Context, a remotestate.Admission, spec remotessh.SessionSpec, fds []*os.File) (remotessh.Process, error) {
	defer func() {
		for _, f := range fds {
			_ = f.Close()
		}
	}()
	l.mu.Lock()
	l.ran = append(l.ran, a.Execution.ID)
	l.mu.Unlock()
	cmd := exec.Command("/bin/bash", "-c", spec.Command)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Root, fds[0], fds[1], fds[2]
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + l.home, "TMPDIR=" + l.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_OPTIONAL_LOCKS=0"}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return process{cmd}, nil
}
func (l *launcher) scopes() []string { l.mu.Lock(); defer l.mu.Unlock(); return slices.Clone(l.ran) }

// fixture is a ready workspace "card" (member api), remote state with every
// switch on, the acme issuer trusting carol for card, and the web routes
// started. skew moves every clock but the token verifier's.
type fixture struct {
	h       *Handler
	m       remotestate.Manager
	scopes  *scopes
	run     *launcher
	benchID string
	priv    ed25519.PrivateKey
	skew    atomic.Int64
	frozen  atomic.Int64 // when set, every clock but the verifier's stops at this Unix nanosecond
	jti     int
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := gitcontrol.Command(context.Background(), dir, args...)
	cmd.Env = append(gitcontrol.Environment(os.Environ()), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

var b64 = base64.RawURLEncoding.EncodeToString

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	store := bench.Store{State: filepath.Join(root, "state"), Data: filepath.Join(root, "data")}
	repo := filepath.Join(root, "api")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-b", "main")
	for name, text := range map[string]string{"source.txt": "base\n", ".env": "TOKEN=x\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-m", "base")
	spec := workspace.Spec{Key: "card", CheckpointRepository: "api", Repositories: []workspace.Repository{{Name: "api", Repository: repo}}}
	created, err := store.InitializeWorkspaceContext(context.Background(), "creation", spec)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{scopes: &scopes{}, run: &launcher{home: t.TempDir()}, benchID: created.Workspace.ID}
	_, f.priv, _ = ed25519.GenerateKey(rand.Reader)
	if f.m, err = remotestate.ForStore(store, f.scopes); err != nil {
		t.Fatal(err)
	}
	p := f.policy(t, `{"match":{"sub":"carol"},"grants":[{"mode":"read","scope":"bench:`+f.benchID+`"}]}`)
	f.m.Now = f.now
	f.m.Grants, f.m.Policy = remotegrant.NewCache(nil), remotepolicy.NewLive(p)
	f.m.Watchers, f.m.Keys, f.m.OIDC = true, true, true
	keys := &remoteoidc.Source{}
	keys.Retain(p)
	f.h = New(Config{Store: store, RelayUID: relay, Verifier: remoteoidc.NewVerifier(keys, nil), Now: f.now})
	stop, err := f.h.Start(context.Background(), f.m, f.run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return f
}

// policy trusts acme, with a web client, under rules.
func (f *fixture) policy(t *testing.T, rules string) remotepolicy.Policy {
	t.Helper()
	acme := `{"name":"acme","issuer":"https://id.example","audience":"https://h.example","web_client_id":"` + webClient + `",` +
		`"authorization_endpoint":"https://id.example/authorize","token_endpoint":"https://id.example/token",` +
		`"jwks":{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + b64(f.priv.Public().(ed25519.PublicKey)) + `","kid":"k1"}]},"rules":[` + rules + `]}`
	p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` + acme + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *fixture) now() time.Time {
	if at := f.frozen.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return time.Now().Add(time.Duration(f.skew.Load()))
}

// token is a fresh acme web token for sub with the relay's nonce.
func (f *fixture) token(sub, withNonce string) string {
	f.jti++
	now := time.Now().Unix()
	claims, _ := json.Marshal(map[string]any{"iss": "https://id.example", "aud": webClient, "sub": sub, "iat": now, "exp": now + 300, "jti": strconv.Itoa(f.jti), "nonce": withNonce})
	input := b64([]byte(`{"alg":"EdDSA","kid":"k1"}`)) + "." + b64(claims)
	return input + "." + b64(ed25519.Sign(f.priv, []byte(input)))
}

// call is one request from uid; headers are pairs.
func (f *fixture) call(t *testing.T, uid uint32, method, path, body string, headers ...string) (int, []byte) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.h.Route(w, r, uid, false, nil)
	if w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing reply headers")
	}
	return w.Code, w.Body.Bytes()
}

// signIn posts body from source, renewing handle when it is set.
func (f *fixture) signIn(t *testing.T, body, handle string) (int, any) {
	t.Helper()
	headers := []string{webproto.HeaderSource, "192.0.2.7"}
	if handle != "" {
		headers = append(headers, webproto.HeaderSession, handle)
	}
	status, raw := f.call(t, relay, "POST", "/v2/web/sessions", body, headers...)
	got, err := webproto.ParseSessionReply(raw)
	var refusal *webproto.APIError
	if errors.As(err, &refusal) {
		if webproto.SessionStatus(refusal.Code) != status {
			t.Fatal("refusal status", status, string(raw))
		}
		return status, refusal
	}
	if err != nil {
		t.Fatal("reply off contract", status, string(raw), err)
	}
	return status, got
}

func oidcBody(token, withNonce string) string {
	return `{"version":"superbench.web-session.v1","oidc":{"issuer":"acme","id_token":"` + token + `","nonce":"` + withNonce + `"}}`
}

func keyBody(code string) string {
	return `{"version":"superbench.web-session.v1","key_login":{"code":"` + code + `"}}`
}

// session signs in and returns the session reply.
func (f *fixture) session(t *testing.T, body string) *webproto.Session {
	t.Helper()
	status, got := f.signIn(t, body, "")
	s, ok := got.(*webproto.Session)
	if status != 200 || !ok {
		t.Fatal("sign-in", status, got)
	}
	return s
}

// keySession signs principal in with a one-time code carrying grants.
func (f *fixture) keySession(t *testing.T, principal string, grants []remotegrant.Grant) *webproto.Session {
	t.Helper()
	code, err := f.h.sessions.MintKeyCode(principal, grants)
	if err != nil {
		t.Fatal(err)
	}
	return f.session(t, keyBody(code))
}

// observe sends one observation for handle and checks the reply against the
// contract.
func (f *fixture) observe(t *testing.T, handle string, fields map[string]any) (int, []byte, webproto.Observed) {
	t.Helper()
	fields["version"] = webproto.ObservationVersion
	raw, _ := json.Marshal(fields)
	status, body := f.call(t, relay, "POST", "/v2/web/observe", string(raw), webproto.HeaderSession, handle)
	req, err := webproto.ParseObservation(raw)
	if err != nil {
		t.Fatal("request", err)
	}
	got, err := webproto.ParseReply(body, status, req)
	var refusal *webproto.APIError
	if err != nil && !errors.As(err, &refusal) {
		t.Fatal("reply off contract", status, string(body), err)
	}
	return status, body, got
}

func (f *fixture) nowOf(t *testing.T, handle, key, benchID string) (int, []byte, webproto.Observed) {
	t.Helper()
	return f.observe(t, handle, map[string]any{"operation": "now", "key": key, "bench_id": benchID})
}

// tree lists the root of member api through a content scope.
func (f *fixture) tree(t *testing.T, handle string) (int, []byte) {
	t.Helper()
	status, body, now := f.nowOf(t, handle, "card", f.benchID)
	if status != 200 {
		return status, body
	}
	status, body, _ = f.observe(t, handle, map[string]any{"operation": "tree", "snapshot": now.Snapshot, "key": "card", "bench_id": f.benchID, "member": "api", "path": ""})
	return status, body
}

// audit is every web session row, oldest first.
func (f *fixture) audit(t *testing.T) []remoteschema.WebSession {
	t.Helper()
	var out []remoteschema.WebSession
	err := f.m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id,principal,method,source,via,end_reason,bytes_out FROM remote_web_sessions ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s remoteschema.WebSession
			if err := rows.Scan(&s.ID, &s.Principal, &s.Method, &s.Source, &s.Via, &s.EndReason, &s.BytesOut); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// countingBody records whether anything read it.
type countingBody struct{ read atomic.Bool }

func (b *countingBody) Read(p []byte) (int, error) { b.read.Store(true); return 0, io.EOF }

func TestOnlyRelayUID(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/v2/web/sessions", "/v2/web/observe", "/v2/web/config", "/v2/web/stream", "/v2/web/nope"} {
		for _, method := range []string{"POST", "DELETE"} {
			b := &countingBody{}
			r := httptest.NewRequest(method, path, b)
			r.Header.Set(webproto.HeaderSource, "192.0.2.7")
			w := httptest.NewRecorder()
			f.h.Route(w, r, stranger, true, func(*http.Request) error { t.Fatal("admitted a stranger"); return nil })
			if w.Code != 403 || b.read.Load() || !strings.Contains(w.Body.String(), `"forbidden"`) {
				t.Fatal(path, method, w.Code, w.Body.String(), b.read.Load())
			}
		}
	}
	if status, raw := f.call(t, relay, "POST", "/v2/web/config", ""); status != 200 {
		t.Fatal("relay refused", status, string(raw))
	}
}

func TestWebOffIs404(t *testing.T) {
	var off *Handler
	for peer, want := range map[bool]int{true: 404, false: 403} {
		w := httptest.NewRecorder()
		off.Route(w, httptest.NewRequest("POST", "/v2/web/observe", strings.NewReader("{}")), relay, peer, nil)
		if w.Code != want {
			t.Fatal("off, known peer", peer, w.Code)
		}
	}
}

func TestSignInOIDCAndKey(t *testing.T) {
	f := newFixture(t)
	// The config lists acme's public web values.
	status, raw := f.call(t, relay, "POST", "/v2/web/config", "")
	got, err := webproto.ParseSessionReply(raw)
	if c, ok := got.(*webproto.Config); status != 200 || err != nil || !ok || len(c.Issuers) != 1 || c.Issuers[0].ClientID != webClient || c.Issuers[0].Name != "acme" {
		t.Fatal("config", status, string(raw), err)
	}
	// The source is required.
	if status, _ := f.call(t, relay, "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce)); status != 400 {
		t.Fatal("no source", status)
	}
	// A token with another nonce is not accepted.
	if status, got := f.signIn(t, oidcBody(f.token("carol", nonce), "abcdefghij0123456789"), ""); status != 401 || got.(*webproto.APIError).Message != "token not accepted" {
		t.Fatal("other nonce", status, got)
	}
	before := time.Now()
	s := f.session(t, oidcBody(f.token("carol", nonce), nonce))
	if s.Principal != "acme:carol" || s.GrantsUntil.After(before.Add(15*time.Minute+time.Second)) || s.GrantsUntil.Before(before.Add(14*time.Minute)) || s.ExpiresAt.Sub(s.GrantsUntil) < 7*time.Hour {
		t.Fatalf("oidc session %+v", s)
	}
	if status, raw, _ := f.nowOf(t, s.Session, "card", f.benchID); status != 200 {
		t.Fatal("issuer grant", status, string(raw))
	}
	// Past grants_until the issuer grant reads nothing; a quiet sign-in renews
	// the same session.
	f.skew.Store(int64(16 * time.Minute))
	if status, _, _ := f.nowOf(t, s.Session, "card", f.benchID); status != 404 {
		t.Fatal("issuer grant after 15 minutes", status)
	}
	status, renewed := f.signIn(t, oidcBody(f.token("carol", nonce), nonce), s.Session)
	if r, ok := renewed.(*webproto.Session); status != 200 || !ok || r.Session != s.Session || !r.GrantsUntil.After(s.GrantsUntil) {
		t.Fatal("renewal", status, renewed)
	}
	if status, _, _ := f.nowOf(t, s.Session, "card", f.benchID); status != 200 {
		t.Fatal("renewed grant", status)
	}
	// Another principal cannot renew it.
	if status, _ := f.signIn(t, oidcBody(f.token("dave", nonce), nonce), s.Session); status != 403 {
		t.Fatal("renewal by dave", status)
	}

	// A listed key: its grants are read from the key list at every call.
	g := remotegrant.Grant{ID: strings.Repeat("a", 32), Principal: "bob", Scope: "bench:" + f.benchID, Mode: remotegrant.ModeRead, CreatedBy: remotegrant.KeyListCreator("bob-laptop")}
	f.m.Grants.ReplaceKeyList([]remotegrant.Grant{g})
	code, _ := f.h.sessions.MintKeyCode("bob", []remotegrant.Grant{g})
	k := f.session(t, keyBody(code))
	if k.Principal != "bob" || !k.GrantsUntil.Equal(k.ExpiresAt) {
		t.Fatalf("key session %+v", k)
	}
	if status, _ := f.signIn(t, keyBody(code), ""); status != 401 {
		t.Fatal("code used twice", status)
	}
	for _, step := range []struct {
		list []remotegrant.Grant
		want int
	}{{[]remotegrant.Grant{g}, 200}, {nil, 404}, {[]remotegrant.Grant{g}, 200}} {
		f.m.Grants.ReplaceKeyList(step.list)
		if status, _, _ := f.nowOf(t, k.Session, "card", f.benchID); status != step.want {
			t.Fatal("key list", len(step.list), status)
		}
	}
	rows := f.audit(t)
	if len(rows) != 2 || rows[0].Principal != "acme:carol" || rows[0].Method != "oidc" || rows[0].Source != "192.0.2.7" || rows[1].Method != "key" || rows[0].EndReason != "" || rows[0].ID == s.Session || len(rows[0].ID) != 32 {
		t.Fatalf("audit %+v", rows)
	}
}

// A bench the viewer cannot see, a key that does not exist and a bench ID
// that is not the key's get the same reply, byte for byte.
func TestNoAccessIndistinguishable(t *testing.T) {
	f := newFixture(t)
	s := f.keySession(t, "bob", nil)
	other := strings.Repeat("0", 32)
	if other == f.benchID {
		other = strings.Repeat("1", 32)
	}
	snapshot := strings.Repeat("ab", 32)
	for _, op := range []map[string]any{{"operation": "now"}, {"operation": "timeline"}, {"operation": "tree", "snapshot": snapshot, "member": "api", "path": ""}} {
		var replies []string
		for _, target := range [][2]string{{"card", f.benchID}, {"nope", f.benchID}, {"card", other}} {
			fields := map[string]any{"key": target[0], "bench_id": target[1]}
			for k, v := range op {
				fields[k] = v
			}
			status, body, _ := f.observe(t, s.Session, fields)
			if status != 404 {
				t.Fatal(op, target, status, string(body))
			}
			replies = append(replies, string(body))
		}
		if replies[0] != replies[1] || replies[1] != replies[2] {
			t.Fatal("replies differ", replies)
		}
	}
	if created, _ := f.scopes.log(); len(created) != 0 {
		t.Fatal("a scope opened for a viewer without access", created)
	}
}

// Review Focus 1: a grant removed while a page is open ends the reads at the
// next observation and fences the session's scope; the cached scope is never
// used again, and a grant added back reads through a fresh scope.
func TestRevokedGrantEndsReadsAndFencesScope(t *testing.T) {
	f := newFixture(t)
	add := func() remotegrant.Grant {
		g, err := f.m.AddGrant(remotestate.Caller{UID: operator}, "bob", "", "card", time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	g := add()
	s := f.keySession(t, "bob", nil)
	for range 2 {
		if status, body := f.tree(t, s.Session); status != 200 || !strings.Contains(string(body), "source.txt") {
			t.Fatal("tree", status, string(body))
		}
	}
	created, fenced := f.scopes.log()
	ran := f.run.scopes()
	if len(created) != 1 || len(fenced) != 0 || len(ran) != 2 || ran[0] != created[0] || ran[1] != created[0] {
		t.Fatal("one scope reused", created, fenced, ran)
	}
	if _, err := f.m.RemoveGrant(remotestate.Caller{UID: operator}, g.ID); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.nowOf(t, s.Session, "card", f.benchID); status != 404 {
		t.Fatal("read after the grant went", status)
	}
	if _, fenced = f.scopes.log(); !slices.Contains(fenced, created[0]) {
		t.Fatal("scope not fenced", fenced)
	}
	add()
	if status, _ := f.tree(t, s.Session); status != 200 {
		t.Fatal("tree after the grant came back", status)
	}
	again, _ := f.scopes.log()
	ran = f.run.scopes()
	if len(again) != 2 || ran[len(ran)-1] != again[1] || slices.Contains(ran[2:], created[0]) {
		t.Fatal("the fenced scope was used again", again, ran)
	}
}

func TestSignOutEndsAndAudits(t *testing.T) {
	f := newFixture(t)
	add := func(principal string) {
		if _, err := f.m.AddGrant(remotestate.Caller{UID: operator}, principal, "", "card", time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	add("bob")
	add("eve")
	s := f.keySession(t, "bob", nil)
	if status, _ := f.tree(t, s.Session); status != 200 {
		t.Fatal("tree", status)
	}
	created, _ := f.scopes.log()
	status, raw := f.call(t, relay, "DELETE", "/v2/web/sessions", "", webproto.HeaderSession, s.Session)
	if got, err := webproto.ParseSessionReply(raw); status != 200 || err != nil || got == nil {
		t.Fatal("sign-out", status, string(raw), err)
	}
	if _, fenced := f.scopes.log(); !slices.Contains(fenced, created[0]) {
		t.Fatal("scope not fenced at sign-out", fenced)
	}
	if status, _, _ := f.nowOf(t, s.Session, "card", f.benchID); status != 403 {
		t.Fatal("read after sign-out", status)
	}
	if status, _ := f.call(t, relay, "DELETE", "/v2/web/sessions", "", webproto.HeaderSession, s.Session); status != 404 {
		t.Fatal("second sign-out", status)
	}
	// Idle: the minute sweep ends the session, audits it and fences its scope.
	e := f.keySession(t, "eve", nil)
	if status, _ := f.tree(t, e.Session); status != 200 {
		t.Fatal("tree", status)
	}
	created, _ = f.scopes.log()
	f.skew.Store(int64(31 * time.Minute))
	f.h.Sweep()
	if _, fenced := f.scopes.log(); !slices.Contains(fenced, created[len(created)-1]) {
		t.Fatal("idle scope not fenced", fenced)
	}
	rows := f.audit(t)
	if len(rows) != 2 || rows[0].EndReason != "signed_out" || rows[0].BytesOut <= 0 || rows[1].EndReason != "idle" || rows[1].BytesOut <= 0 {
		t.Fatalf("audit %+v", rows)
	}
	// An ended session's handle opens no new scope.
	if status, _ := f.tree(t, e.Session); status != 403 {
		t.Fatal("read after idle", status)
	}
	if again, _ := f.scopes.log(); len(again) != len(created) {
		t.Fatal("a scope opened for an ended session", again)
	}
}

func TestRestartEndsLeftovers(t *testing.T) {
	f := newFixture(t)
	at := time.Now().UTC().Truncate(time.Second)
	err := f.m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		for _, id := range []string{"left", "done"} {
			if err := remoteschema.InsertWebSession(tx, remoteschema.WebSession{ID: id, Principal: "bob", Method: "key", Source: "192.0.2.7", StartedAt: at}); err != nil {
				return err
			}
		}
		return remoteschema.EndWebSession(tx, "done", "signed_out", at, 7)
	})
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{Store: f.h.store, RelayUID: relay, Now: f.now})
	stop, err := h.Start(context.Background(), f.m, f.run)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	rows := f.audit(t)
	if len(rows) != 2 || rows[0].EndReason != "restart" || rows[1].EndReason != "signed_out" || rows[1].BytesOut != 7 {
		t.Fatalf("%+v", rows)
	}
}

// remote status lists the open web sessions beside the SSH ones: principal,
// method, source, opener and start, never a handle.
func TestRemoteStatusListsWebSessions(t *testing.T) {
	f := newFixture(t)
	s := f.session(t, oidcBody(f.token("carol", nonce), nonce))
	k := f.keySession(t, "bob", nil)
	fr := f.relaySession(t, "front", oidcBody(f.token("carol", nonce), nonce), "203.0.113.9")
	authority, err := remoteca.Open(filepath.Join(t.TempDir(), "remote"))
	if err != nil {
		t.Fatal(err)
	}
	h := remoteapi.Handler{Authority: authority, State: func() (remotestate.Manager, error) { return f.m, nil }, Readers: map[uint32]bool{stranger: true}, Watchers: true, Web: true, WebSessions: f.h.Sessions}
	raw, _ := json.Marshal(remoteproto.StatusRequest{Version: remoteproto.Version, Operation: remoteproto.OperationStatus})
	r := httptest.NewRequest("POST", "/v2/remote/status", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.Serve(w, r, stranger, nil)
	result, err := remoteproto.ParseResponse(w.Body.Bytes(), w.Code, remoteproto.OperationStatus)
	var st remoteproto.Status
	if err != nil || remoteproto.Decode(result, &st) != nil || len(st.WebSessions) != 3 || !slices.Contains(st.Features, "web") {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	vias := map[string]remoteproto.WebSession{}
	for _, row := range st.WebSessions {
		vias[row.Method+" "+row.Via] = row
	}
	if a := vias["oidc socket"]; a.Principal != "acme:carol" || a.Source != "192.0.2.7" || a.StartedAt == "" || vias["key socket"].Principal != "bob" || vias["oidc relay:front"].Source != "203.0.113.9" {
		t.Fatalf("%+v", st.WebSessions)
	}
	if strings.Contains(w.Body.String(), s.Session) || strings.Contains(w.Body.String(), k.Session) || strings.Contains(w.Body.String(), fr.Session) {
		t.Fatal("a handle in status")
	}
	if _, ok := f.h.sessions.End(k.Session, "signed_out"); !ok {
		t.Fatal("end")
	}
	if l := f.h.Sessions(); len(l) != 2 {
		t.Fatal("ended session listed", l)
	}
}

// signInFrom posts body as a sign-in from source.
func (f *fixture) signInFrom(t *testing.T, source, body string) int {
	t.Helper()
	status, _ := f.call(t, relay, "POST", "/v2/web/sessions", body, webproto.HeaderSource, source)
	return status
}

// Spec section 2: failed sign-ins (tokens and key codes refused) count per
// source as on the public SSH listener: the tenth in ten minutes blocks the
// source for ten minutes, before any token is verified; a success between
// failures does not reset the count, and another source is not affected.
func TestFailedSignInsBlockTheSource(t *testing.T) {
	f := newFixture(t)
	const from, other = "198.51.100.4", "198.51.100.5"
	for i := range 9 {
		bad := oidcBody(f.token("carol", nonce), "abcdefghij0123456789")
		if i%2 == 1 {
			bad = keyBody(strings.Repeat("A", 43))
		}
		if status := f.signInFrom(t, from, bad); status != 401 {
			t.Fatal("failure", i, status)
		}
		if i == 4 && f.signInFrom(t, from, oidcBody(f.token("carol", nonce), nonce)) != 200 {
			t.Fatal("a good sign-in among the failures")
		}
	}
	if status := f.signInFrom(t, from, keyBody(strings.Repeat("B", 43))); status != 401 {
		t.Fatal("tenth failure", status)
	}
	held := f.token("carol", nonce)
	if status, raw := f.call(t, relay, "POST", "/v2/web/sessions", oidcBody(held, nonce), webproto.HeaderSource, from); status != 503 || !strings.Contains(string(raw), `"unavailable"`) {
		t.Fatal("blocked source signed in", status, string(raw))
	}
	if f.signInFrom(t, other, oidcBody(f.token("carol", nonce), nonce)) != 200 {
		t.Fatal("another source blocked")
	}
	// The blocked attempt spent nothing: its token signs in once the block lifts.
	f.skew.Store(int64(remotelimit.BlockFor))
	if status := f.signInFrom(t, from, oidcBody(held, nonce)); status != 200 {
		t.Fatal("after the block", status)
	}
}

// A reload that drops carol's rule between the token's verification and the
// caching of its grants leaves nothing cached: the reload is not undone.
func TestReloadBetweenVerifyAndCache(t *testing.T) {
	f := newFixture(t)
	keys := &remoteoidc.Source{}
	keys.Retain(f.m.Policy.Load())
	f.h.verifier = remoteoidc.NewVerifier(reloading{keys, func() {
		if err := f.m.ReloadPolicy(f.policy(t, `{"match":{"sub":"dave"},"grants":[{"mode":"read","scope":"bench:`+f.benchID+`"}]}`)); err != nil {
			t.Fatal(err)
		}
	}}, nil)
	s := f.session(t, oidcBody(f.token("carol", nonce), nonce))
	for _, g := range f.m.Grants.All() {
		if g.FromIssuer() {
			t.Fatal("a dropped rule's grant cached", g)
		}
	}
	if status, _, _ := f.nowOf(t, s.Session, "card", f.benchID); status != 404 {
		t.Fatal("read under a dropped rule", status)
	}
}

// reloading runs reload while the verifier fetches keys: after the token's
// policy was read, before its grants are cached.
type reloading struct {
	keys   *remoteoidc.Source
	reload func()
}

func (r reloading) Keys(ctx context.Context, iss remotepolicy.Issuer, kid string) ([]remoteoidc.JWK, error) {
	r.reload()
	return r.keys.Keys(ctx, iss, kid)
}

// With web off and web_relay on there is no socket relay: not even the uid
// the config names gets past the routes.
func TestNoSocketRelayRefusesEveryUID(t *testing.T) {
	h := New(Config{RelayUID: relay, NoSocketRelay: true})
	for _, uid := range []uint32{relay, 0, stranger} {
		for _, path := range []string{"/v2/web/sessions", "/v2/web/observe", "/v2/web/config"} {
			w := httptest.NewRecorder()
			h.Route(w, httptest.NewRequest("POST", path, strings.NewReader("{}")), uid, true, func(*http.Request) error { t.Fatal("admitted"); return nil })
			if w.Code != 403 {
				t.Fatal(uid, path, w.Code)
			}
		}
	}
}
