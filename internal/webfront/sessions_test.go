package webfront_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webfront"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// seen is one request a fake host got.
type seen struct {
	host, method, path, session, source, token, issuer string
}

// minted is what the fake issuer bound an ID token to.
type minted struct {
	sub, nonce string
	exp        time.Time
}

// fakeDoor is the workspace's hosts behind their relay doors. Each host
// verifies an ID token as benchd does: known, its nonce, the host's own
// issuer name, unexpired and once per host (its replay set). A session
// is renewed in place for the same principal; a live session of another
// principal is forbidden.
type fakeDoor struct {
	mu       sync.Mutex
	now      func() time.Time
	tokens   map[string]minted
	replay   map[string]map[string]bool   // host → tokens seen
	sessions map[string]map[string]string // host → handle → principal
	issuers  map[string]string            // host → its name for the issuer
	down     map[string]error             // host → the error the door answers with
	codes    map[string]string            // host → the code it answers every sign-in with
	seen     []seen
	// gate, when set, holds every request until it is closed.
	gate chan struct{}
}

func newDoor(now func() time.Time) *fakeDoor {
	d := &fakeDoor{now: now, tokens: map[string]minted{}, replay: map[string]map[string]bool{}, sessions: map[string]map[string]string{},
		issuers: map[string]string{"a": "accounts", "b": "accounts", "c": "acme"}, down: map[string]error{}}
	for h := range d.issuers {
		d.replay[h], d.sessions[h] = map[string]bool{}, map[string]string{}
	}
	return d
}

func randomText(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// mint is an ID token for sub bound to nonce, valid for life.
func (d *fakeDoor) mint(sub, nonce string, life time.Duration) string {
	exp := d.now().Add(life)
	payload, _ := json.Marshal(map[string]any{"sub": sub, "exp": exp.Unix(), "nonce": nonce})
	tok := "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + "." + randomText(8)
	d.mu.Lock()
	d.tokens[tok] = minted{sub, nonce, exp}
	d.mu.Unlock()
	return tok
}

func sessionReply(op string, result any, code string) webproto.RelayReply {
	e := webproto.Envelope{Version: webproto.SessionVersion, Operation: op, OK: code == "", Result: result}
	status := 200
	if code != "" {
		e.Result, e.Error, status = nil, &webproto.APIError{Code: code, Message: "refused"}, webproto.SessionStatus(code)
	}
	raw, err := webproto.EncodeSessionReply(e)
	if err != nil {
		panic(err)
	}
	return webproto.RelayReply{Status: status, Body: raw}
}

func (d *fakeDoor) Do(ctx context.Context, host string, r webproto.RelayRequest) (webproto.RelayReply, error) {
	d.mu.Lock()
	gate := d.gate
	d.mu.Unlock()
	if gate != nil {
		<-gate
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.issuers[host]; !ok {
		return webproto.RelayReply{}, webdoor.ErrUnknownHost
	}
	s := seen{host: host, method: r.Method, path: r.Path, session: r.Session, source: r.Source}
	var req webproto.SessionRequest
	if r.Path == "/v2/web/sessions" && r.Method == "POST" {
		var err error
		if req, err = webproto.ParseSessionRequest(r.Body); err == nil && req.OIDC != nil {
			s.token, s.issuer = req.OIDC.IDToken, req.OIDC.Issuer
		}
	}
	// A host whose key is not the pinned one is never sent the request;
	// an unreachable one may have got it.
	if err := d.down[host]; errors.Is(err, webdoor.ErrHostKey) {
		return webproto.RelayReply{}, err
	}
	d.seen = append(d.seen, s)
	if err := d.down[host]; err != nil {
		return webproto.RelayReply{}, err
	}
	live := d.sessions[host]
	switch {
	case r.Path == "/v2/web/sessions" && r.Method == "DELETE":
		if _, ok := live[r.Session]; !ok {
			return sessionReply(webproto.OperationSessionEnd, nil, webproto.CodeNotFound), nil
		}
		delete(live, r.Session)
		return sessionReply(webproto.OperationSessionEnd, struct{}{}, ""), nil
	case r.Path == "/v2/web/sessions" && d.codes[host] != "":
		return sessionReply(webproto.OperationSession, nil, d.codes[host]), nil
	case r.Path == "/v2/web/sessions":
		if req.OIDC == nil {
			return sessionReply(webproto.OperationSession, nil, webproto.CodeInvalidToken), nil
		}
		m, ok := d.tokens[req.OIDC.IDToken]
		if !ok || m.nonce != req.OIDC.Nonce || req.OIDC.Issuer != d.issuers[host] || !d.now().Before(m.exp) || d.replay[host][req.OIDC.IDToken] {
			return sessionReply(webproto.OperationSession, nil, webproto.CodeInvalidToken), nil
		}
		d.replay[host][req.OIDC.IDToken] = true
		principal := d.issuers[host] + ":" + m.sub
		h := r.Session
		if p, ok := live[h]; !ok || p != principal {
			if ok {
				return sessionReply(webproto.OperationSession, nil, webproto.CodeForbidden), nil
			}
			h = randomText(32)
		}
		live[h] = principal
		now := d.now()
		return sessionReply(webproto.OperationSession, webproto.Session{Session: h, Principal: principal, ExpiresAt: now.Add(8 * time.Hour), GrantsUntil: now.Add(15 * time.Minute)}, ""), nil
	case r.Path == "/v2/web/config":
		return webproto.RelayReply{Status: 200, Body: []byte(`{}`)}, nil
	case r.Path == "/v2/web/observe" || r.Path == "/v2/web/stream":
		if _, ok := live[r.Session]; !ok {
			return webproto.RelayReply{Status: 403, Body: []byte(`{"error":"forbidden"}`)}, nil
		}
		return webproto.RelayReply{Status: 200, Body: []byte(`{"host":"` + host + `"}`)}, nil
	}
	return webproto.RelayReply{}, errors.New("fake door: unexpected request")
}

// requests are the requests seen so far, optionally only those to path.
func (d *fakeDoor) requests(method, path string) []seen {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []seen
	for _, s := range d.seen {
		if s.method == method && s.path == path {
			out = append(out, s)
		}
	}
	return out
}

// kill ends every session host holds, as its idle limit would.
func (d *fakeDoor) kill(host string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sessions[host] = map[string]string{}
}

// setDown makes the door answer host with err (nil: reachable again).
func (d *fakeDoor) setDown(host string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down[host] = err
}

var errUnreachable = fmt.Errorf("%w: connect timed out", webdoor.ErrUnreachable)

// clock is the test's fake time.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type front struct {
	s    *webfront.Sessions
	door *fakeDoor
	clk  *clock
	logs *bytes.Buffer
}

func workspace() webfront.Config {
	host := func(name, issuer string) webfront.Host {
		return webfront.Host{Host: webdoor.Host{Name: name, Door: "192.0.2.1:2222", HostKey: pin}, IssuerName: issuer}
	}
	return webfront.Config{Workspace: "team", Issuer: webfront.Issuer{Name: "accounts", Issuer: "https://accounts.example", ClientID: "front",
		AuthorizationEndpoint: "https://accounts.example/authorize", TokenEndpoint: "https://accounts.example/token"},
		Hosts: []webfront.Host{host("a", "accounts"), host("b", "accounts"), host("c", "acme")}}
}

func newFront(t *testing.T) *front {
	t.Helper()
	clk := &clock{t: t0}
	d := newDoor(clk.now)
	logs := &bytes.Buffer{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &front{s: webfront.NewSessions(workspace(), d, clk.now), door: d, clk: clk, logs: logs}
}

var viewerSource = netip.MustParseAddr("203.0.113.9")

// login is the sign-in body bench-web's callback builds.
func login(issuer, token, nonce string) []byte {
	raw, _ := json.Marshal(map[string]any{"version": webproto.SessionVersion, "oidc": map[string]string{"issuer": issuer, "id_token": token, "nonce": nonce}})
	return raw
}

// signIn presents a fresh token (life long) through the seam, renewing old
// when it is not empty, and returns the token and the reply.
func (f *front) signIn(t *testing.T, old string, life time.Duration) (string, any, error) {
	t.Helper()
	nonce := randomText(32)
	tok := f.door.mint("ada", nonce, life)
	_, raw, err := f.s.SignIn(context.Background(), viewerSource, old, login("accounts", tok, nonce))
	if err != nil {
		return tok, nil, err
	}
	got, err := webproto.ParseSessionReply(raw)
	return tok, got, err
}

// mustSignIn is signIn that must open a front session.
func (f *front) mustSignIn(t *testing.T, old string, life time.Duration) (string, *webproto.Session) {
	t.Helper()
	tok, got, err := f.signIn(t, old, life)
	sess, ok := got.(*webproto.Session)
	if err != nil || !ok {
		t.Fatalf("sign-in: %v %#v", err, got)
	}
	return tok, sess
}

// handles are the host handles the front last observed each host with.
func (f *front) handles() map[string]string {
	out := map[string]string{}
	for _, s := range f.door.requests("POST", "/v2/web/observe") {
		out[s.host] = s.session
	}
	return out
}

func (f *front) observe(handle, host string) (int, []byte, error) {
	return f.s.Do(webserver.WithHost(context.Background(), host), "POST", "/v2/web/observe", handle, []byte(`{"operation":"inventory"}`))
}

// presented counts, per host, how often each token was presented.
func (f *front) presented(t *testing.T) map[string]map[string]int {
	t.Helper()
	out := map[string]map[string]int{}
	for _, s := range f.door.requests("POST", "/v2/web/sessions") {
		if out[s.host] == nil {
			out[s.host] = map[string]int{}
		}
		out[s.host][s.token]++
	}
	return out
}

func (f *front) checkOnce(t *testing.T) {
	t.Helper()
	for host, tokens := range f.presented(t) {
		for _, n := range tokens {
			if n > 1 {
				t.Fatalf("host %s got one token %d times", host, n)
			}
		}
	}
}

// TestTokenOncePerHost (Review Focus 2): a viewer's ID token reaches each
// host at most once per sign-in, also when many pages need a host at
// once, and never after its lifetime: a host first needed later is opened
// only after a fresh sign-in.
func TestTokenOncePerHost(t *testing.T) {
	f := newFront(t)
	tok, sess := f.mustSignIn(t, "", 10*time.Minute)
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for range 20 {
		for _, host := range []string{"a", "b"} {
			wg.Go(func() {
				status, _, err := f.observe(sess.Session, host)
				if err != nil || status != 200 {
					errs <- fmt.Errorf("observe %s: %d %v", host, status, err)
				}
			})
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	p := f.presented(t)
	if p["a"][tok] != 1 || p["b"][tok] != 1 || len(p["c"]) != 0 {
		t.Fatalf("presented %v", p)
	}
	// Host a's session dies: the token was already presented there, so it
	// is not sent again; the viewer must sign in again.
	f.door.kill("a")
	if _, _, err := f.observe(sess.Session, "a"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("dead host a: %v, want ErrSignInAgain", err)
	}
	// Past the token's lifetime, host c (never opened) is not sent it.
	f.clk.add(10 * time.Minute)
	if _, _, err := f.observe(sess.Session, "c"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("host c after the token's lifetime: %v, want ErrSignInAgain", err)
	}
	if got := f.presented(t); len(got["c"]) != 0 || got["a"][tok] != 1 {
		t.Fatalf("presented after: %v", got)
	}
	f.checkOnce(t)
	// The quiet re-sign-in's token opens c and renews b.
	tok2, again := f.mustSignIn(t, sess.Session, 10*time.Minute)
	if again.Session != sess.Session {
		t.Fatal("renewal changed the front's handle")
	}
	if status, _, err := f.observe(sess.Session, "c"); err != nil || status != 200 {
		t.Fatalf("host c after a fresh sign-in: %d %v", status, err)
	}
	if got := f.presented(t); got["c"][tok2] != 1 || got["b"][tok2] != 1 || got["a"][tok2] != 1 {
		t.Fatalf("presented the new token: %v", got)
	}
	f.checkOnce(t)
}

// TestLazyOpenPerHost: sign-in opens the first host only; each other host
// is opened the first time the viewer needs it, with that host's own name
// for the issuer and the viewer's source.
func TestLazyOpenPerHost(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 10*time.Minute)
	if sess.Principal != "accounts:ada" || !webproto.ValidHandle(sess.Session) {
		t.Fatalf("front session %q for %q", sess.Session, sess.Principal)
	}
	opened := func() []string {
		var hosts []string
		for _, s := range f.door.requests("POST", "/v2/web/sessions") {
			hosts = append(hosts, s.host)
		}
		return hosts
	}
	if got := opened(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("opened at sign-in: %v", got)
	}
	if _, body, err := f.observe(sess.Session, "c"); err != nil || string(body) != `{"host":"c"}` {
		t.Fatalf("observe c: %s %v", body, err)
	}
	if got := opened(); len(got) != 2 || got[1] != "c" {
		t.Fatalf("opened after c: %v", got)
	}
	for _, s := range f.door.requests("POST", "/v2/web/sessions") {
		if s.source != "203.0.113.9" || s.session != "" || s.issuer != map[string]string{"a": "accounts", "c": "acme"}[s.host] {
			t.Fatalf("open %+v", s)
		}
	}
	// The host's handle is what the host gets, never the front's.
	for _, s := range f.door.requests("POST", "/v2/web/observe") {
		if s.session == sess.Session || !webproto.ValidHandle(s.session) {
			t.Fatalf("observe sent %+v", s)
		}
	}
	if _, _, err := f.observe(sess.Session, "zz"); !errors.Is(err, webdoor.ErrUnknownHost) {
		t.Fatalf("unknown host: %v", err)
	}
	if len(f.door.requests("POST", "/v2/web/sessions")) != 2 {
		t.Fatal("an unknown host cost a sign-in")
	}
}

// TestRenewAllOnQuietSignIn: a sign-in with the front's handle presents
// the new token to every open host with that host's handle, and none to a
// host not opened.
func TestRenewAllOnQuietSignIn(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 10*time.Minute)
	f.observe(sess.Session, "b")
	f.observe(sess.Session, "a")
	before := f.handles()
	f.clk.add(12 * time.Minute)
	tok2, again := f.mustSignIn(t, sess.Session, 10*time.Minute)
	if again.Session != sess.Session || again.Principal != sess.Principal || !again.GrantsUntil.Equal(f.clk.now().Add(15*time.Minute)) {
		t.Fatalf("renewed %+v", again)
	}
	var renewed []seen
	for _, s := range f.door.requests("POST", "/v2/web/sessions") {
		if s.token == tok2 {
			renewed = append(renewed, s)
		}
	}
	if len(renewed) != 2 {
		t.Fatalf("renewals %+v", renewed)
	}
	for _, s := range renewed {
		if s.session != before[s.host] || s.host == "c" {
			t.Fatalf("renewal %+v, want each open host's handle", s)
		}
	}
}

// TestForbiddenReopensOnce: a host's forbidden reopens its session once
// with the current token when that token is unexpired and was never
// presented there; otherwise, and on a second forbidden, the viewer signs
// in again.
func TestForbiddenReopensOnce(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 30*time.Minute)
	f.observe(sess.Session, "b")
	// b refuses its pinned key during the quiet re-sign-in, so the new
	// token reaches a only, and b keeps its old session.
	f.door.setDown("b", fmt.Errorf("%w: b", webdoor.ErrHostKey))
	tok2, _ := f.mustSignIn(t, sess.Session, 30*time.Minute)
	f.door.setDown("b", nil)
	f.door.kill("b")
	if status, _, err := f.observe(sess.Session, "b"); status != 200 || err != nil {
		t.Fatalf("reopen b: %d %v", status, err)
	}
	if f.presented(t)["b"][tok2] != 1 {
		t.Fatalf("b was not reopened with the current token: %v", f.presented(t))
	}
	f.door.kill("b")
	if _, _, err := f.observe(sess.Session, "b"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("second forbidden: %v", err)
	}
	f.checkOnce(t)
	// An expired token is never used to reopen.
	f.mustSignIn(t, sess.Session, 5*time.Minute)
	f.door.kill("a")
	f.clk.add(6 * time.Minute)
	n := len(f.door.requests("POST", "/v2/web/sessions"))
	if _, _, err := f.observe(sess.Session, "a"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("expired token: %v", err)
	}
	if len(f.door.requests("POST", "/v2/web/sessions")) != n {
		t.Fatal("an expired token was presented")
	}
}

// TestSignOutEndsEveryHost: ending the front's session DELETEs each open
// host session with its handle; the front then forgets the viewer.
func TestSignOutEndsEveryHost(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 10*time.Minute)
	f.observe(sess.Session, "c")
	f.observe(sess.Session, "a")
	handles := f.handles()
	status, raw, err := f.s.Do(context.Background(), "DELETE", "/v2/web/sessions", sess.Session, nil)
	if err != nil || status != 200 {
		t.Fatalf("end: %d %v", status, err)
	}
	if _, err := webproto.ParseSessionReply(raw); err != nil {
		t.Fatalf("end reply: %v", err)
	}
	ended := f.door.requests("DELETE", "/v2/web/sessions")
	if len(ended) != 2 {
		t.Fatalf("ended %+v", ended)
	}
	for _, s := range ended {
		if handles[s.host] != s.session {
			t.Fatalf("DELETE %+v, want handle %q", s, handles[s.host])
		}
	}
	if _, _, err := f.observe(sess.Session, "a"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("after sign-out: %v", err)
	}
	_, raw, _ = f.s.Do(context.Background(), "DELETE", "/v2/web/sessions", sess.Session, nil)
	var refusal *webproto.APIError
	if _, err := webproto.ParseSessionReply(raw); !errors.As(err, &refusal) || refusal.Code != webproto.CodeNotFound {
		t.Fatalf("second end: %v", err)
	}
	// A host that fails to end its session fails the sign-out.
	_, sess = f.mustSignIn(t, "", 10*time.Minute)
	f.door.setDown("a", errUnreachable)
	if _, _, err := f.s.Do(context.Background(), "DELETE", "/v2/web/sessions", sess.Session, nil); err == nil {
		t.Fatal("an unreachable host's session counted as ended")
	}
}

// TestSignInRefusals: a key login, another issuer's name and an expired
// token are refused before any host is asked; an unreachable first host
// leaves the next to open; a renewal answered forbidden (another
// principal) is forbidden and keeps the old token.
func TestSignInRefusals(t *testing.T) {
	f := newFront(t)
	code := func(raw []byte) string {
		var refusal *webproto.APIError
		if _, err := webproto.ParseSessionReply(raw); errors.As(err, &refusal) {
			return refusal.Code
		}
		return ""
	}
	key, _ := json.Marshal(map[string]any{"version": webproto.SessionVersion, "key_login": map[string]string{"code": randomText(32)}})
	nonce := randomText(32)
	for name, body := range map[string][]byte{
		"key login":    key,
		"other issuer": login("acme", f.door.mint("ada", nonce, time.Minute), nonce),
		"expired":      login("accounts", f.door.mint("ada", nonce, -time.Second), nonce),
		"no exp":       login("accounts", "eyJhbGciOiJFUzI1NiJ9.e30.c2ln", nonce),
	} {
		status, raw, err := f.s.SignIn(context.Background(), viewerSource, "", body)
		if err != nil || status != 401 || code(raw) != webproto.CodeInvalidToken {
			t.Fatalf("%s: %d %q %v", name, status, code(raw), err)
		}
	}
	if n := len(f.door.requests("POST", "/v2/web/sessions")); n != 0 {
		t.Fatalf("%d refused sign-ins reached a host", n)
	}
	if _, _, err := f.s.SignIn(context.Background(), netip.Addr{}, "", login("accounts", "x.y.z", nonce)); err == nil {
		t.Fatal("a sign-in without a source was relayed")
	}
	f.door.setDown("a", errUnreachable)
	_, sess := f.mustSignIn(t, "", 10*time.Minute)
	if f.door.requests("POST", "/v2/web/sessions")[1].host != "b" {
		t.Fatal("b was not opened after a failed")
	}
	// The door's failure is logged, by host and class only.
	if n := strings.Count(f.logs.String(), "bench-web: host a: unreachable"); n != 1 {
		t.Fatalf("sign-in door failure logged %d times: %q", n, f.logs.String())
	}
	f.door.setDown("a", nil)
	// Another person's token on this browser: b refuses the renewal.
	other := randomText(32)
	tokE := f.door.mint("eve", other, 10*time.Minute)
	status, raw, err := f.s.SignIn(context.Background(), viewerSource, sess.Session, login("accounts", tokE, other))
	if err != nil || status != 403 || code(raw) != webproto.CodeForbidden {
		t.Fatalf("other principal: %d %q %v", status, code(raw), err)
	}
	// The old token still opens a host not yet used (c), never Eve's.
	if status, _, err := f.observe(sess.Session, "c"); err != nil || status != 200 {
		t.Fatalf("c: %d %v", status, err)
	}
	if f.presented(t)["c"][tokE] != 0 {
		t.Fatal("another principal's token was used for this viewer")
	}
	// With the viewer's session on b already ended there, b opens one for
	// Eve: the front ends it, and the renewal is still forbidden.
	f.door.kill("b")
	tokE2 := f.door.mint("eve", other, 10*time.Minute)
	status, raw, err = f.s.SignIn(context.Background(), viewerSource, sess.Session, login("accounts", tokE2, other))
	if err != nil || status != 403 || code(raw) != webproto.CodeForbidden {
		t.Fatalf("other principal, b ended: %d %q %v", status, code(raw), err)
	}
	f.door.mu.Lock()
	left := len(f.door.sessions["b"])
	f.door.mu.Unlock()
	if left != 0 {
		t.Fatal("the session b opened for another principal was left open")
	}
	for _, line := range strings.Split(f.logs.String(), "\n") {
		if strings.Contains(line, sess.Session) || strings.Contains(line, tokE) || strings.Contains(line, other) {
			t.Fatalf("log carries a secret: %q", line)
		}
	}
}

// TestConfigIsTheWorkspaceIssuer: the sign-in page's issuers are the
// workspace config's one issuer.
func TestConfigIsTheWorkspaceIssuer(t *testing.T) {
	f := newFront(t)
	status, raw, err := f.s.Do(context.Background(), "POST", "/v2/web/config", "", nil)
	got, perr := webproto.ParseSessionReply(raw)
	c, ok := got.(*webproto.Config)
	if err != nil || perr != nil || status != 200 || !ok || len(c.Issuers) != 1 {
		t.Fatalf("config: %d %v %v %#v", status, err, perr, got)
	}
	if i := c.Issuers[0]; i.Name != "accounts" || i.ClientID != "front" || i.TokenEndpoint != "https://accounts.example/token" {
		t.Fatalf("issuer %+v", i)
	}
	if len(f.door.requests("POST", "/v2/web/config")) != 0 {
		t.Fatal("config was asked of a host")
	}
	if _, _, err := f.s.Do(context.Background(), "POST", "/v2/web/observe", strings.Repeat("h", 43), nil); err == nil {
		t.Fatal("an observation without a host was relayed")
	}
}

// TestUnsentTokenOnly: a token the door may have delivered counts as
// presented there (an unreachable host during a renewal is not reopened
// with it); one the door provably never sent (the host's key did not match
// its pin) does not, so the host opens with it once its key is right.
func TestUnsentTokenOnly(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 30*time.Minute)
	f.observe(sess.Session, "b")
	f.door.setDown("b", errUnreachable)
	tok2, _ := f.mustSignIn(t, sess.Session, 30*time.Minute)
	f.door.setDown("b", nil)
	f.door.kill("b")
	if _, _, err := f.observe(sess.Session, "b"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("b after a renewal it may have got: %v", err)
	}
	if f.presented(t)["b"][tok2] != 1 {
		t.Fatalf("presented %v", f.presented(t))
	}
	f.door.setDown("c", fmt.Errorf("%w: c", webdoor.ErrHostKey))
	if _, _, err := f.observe(sess.Session, "c"); !errors.Is(err, webdoor.ErrHostKey) {
		t.Fatalf("c with a wrong key: %v", err)
	}
	f.door.setDown("c", nil)
	if status, _, err := f.observe(sess.Session, "c"); err != nil || status != 200 {
		t.Fatalf("c with its key right: %d %v", status, err)
	}
	f.checkOnce(t)
}

// TestRenewFallsBackWhenOpenedHostsAreDown: when no opened host can be
// reached, a quiet re-sign-in renews the viewer through the first unopened
// host under an issuer name the viewer already holds, if that host names
// the same principal; another principal there is ended and refused.
func TestRenewFallsBackWhenOpenedHostsAreDown(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 10*time.Minute)
	f.door.setDown("a", errUnreachable)
	f.clk.add(11 * time.Minute)
	tok2, again := f.mustSignIn(t, sess.Session, 10*time.Minute)
	if again.Session != sess.Session || again.Principal != "accounts:ada" {
		t.Fatalf("renewed %+v", again)
	}
	if status, body, err := f.observe(sess.Session, "c"); err != nil || status != 200 || string(body) != `{"host":"c"}` {
		t.Fatalf("observe c: %d %s %v", status, body, err)
	}
	if p := f.presented(t); p["b"][tok2] != 1 || p["c"][tok2] != 1 {
		t.Fatalf("presented %v", p)
	}
	f.checkOnce(t)

	// Another person's token: b opens a session for Eve, which the front
	// ends; the renewal is unavailable and the viewer's token is kept.
	g := newFront(t)
	_, sess = g.mustSignIn(t, "", 10*time.Minute)
	g.door.setDown("a", errUnreachable)
	other := randomText(32)
	tokE := g.door.mint("eve", other, 10*time.Minute)
	status, raw, err := g.s.SignIn(context.Background(), viewerSource, sess.Session, login("accounts", tokE, other))
	var refusal *webproto.APIError
	if _, perr := webproto.ParseSessionReply(raw); err != nil || status != 503 || !errors.As(perr, &refusal) || refusal.Code != webproto.CodeUnavailable {
		t.Fatalf("other principal: %d %v %v", status, err, perr)
	}
	g.door.mu.Lock()
	left := len(g.door.sessions["b"])
	g.door.mu.Unlock()
	if ended := g.door.requests("DELETE", "/v2/web/sessions"); left != 0 || len(ended) != 1 || ended[0].host != "b" {
		t.Fatalf("Eve's session on b: %d left, ended %+v", left, ended)
	}
	if status, _, err := g.observe(sess.Session, "c"); err != nil || status != 200 || g.presented(t)["c"][tokE] != 0 {
		t.Fatalf("c after a refused renewal: %d %v", status, err)
	}
	// A viewer holding a principal only under c's issuer name ("acme") is
	// never renewed through a or b ("accounts"): there is nothing to match.
	h := newFront(t)
	h.door.setDown("a", errUnreachable)
	h.door.setDown("b", errUnreachable)
	_, sess = h.mustSignIn(t, "", 10*time.Minute)
	h.door.setDown("a", nil)
	h.door.setDown("b", nil)
	h.door.setDown("c", errUnreachable)
	n := len(h.door.requests("POST", "/v2/web/sessions"))
	if _, got, err := h.signIn(t, sess.Session, 10*time.Minute); got != nil || !errors.As(err, &refusal) || refusal.Code != webproto.CodeUnavailable {
		t.Fatalf("renewal with no comparable host: %#v %v", got, err)
	}
	for _, s := range h.door.requests("POST", "/v2/web/sessions")[n:] {
		if s.host != "c" {
			t.Fatalf("renewal reached %s", s.host)
		}
	}
}

// TestSignOutPartialFailure: one host failing to end its session fails the
// sign-out, yet every other host's session is ended and the front forgets
// the viewer.
func TestSignOutPartialFailure(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 10*time.Minute)
	f.observe(sess.Session, "b")
	f.observe(sess.Session, "c")
	f.observe(sess.Session, "a")
	handles := f.handles()
	f.door.setDown("b", errUnreachable)
	if _, _, err := f.s.Do(context.Background(), "DELETE", "/v2/web/sessions", sess.Session, nil); err == nil {
		t.Fatal("sign-out succeeded with b unreachable")
	}
	got := map[string]string{}
	for _, s := range f.door.requests("DELETE", "/v2/web/sessions") {
		got[s.host] = s.session
	}
	if got["a"] != handles["a"] || got["c"] != handles["c"] {
		t.Fatalf("DELETEs %v, want a and c with %v", got, handles)
	}
	if _, _, err := f.observe(sess.Session, "a"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("after sign-out: %v", err)
	}
	_, raw, _ := f.s.Do(context.Background(), "DELETE", "/v2/web/sessions", sess.Session, nil)
	var refusal *webproto.APIError
	if _, err := webproto.ParseSessionReply(raw); !errors.As(err, &refusal) || refusal.Code != webproto.CodeNotFound {
		t.Fatalf("second end: %v", err)
	}
}

// leavingDoor fails a call whose request the viewer has left, as the pool does.
type leavingDoor struct{ *fakeDoor }

func (d leavingDoor) Do(ctx context.Context, host string, r webproto.RelayRequest) (webproto.RelayReply, error) {
	if ctx.Err() != nil {
		return webproto.RelayReply{}, fmt.Errorf("%w: %v", webdoor.ErrUnreachable, ctx.Err())
	}
	return d.fakeDoor.Do(ctx, host, r)
}

// TestLeavingKeepsTheToken: a viewer who leaves while a host session is
// being opened does not spend the token there unheard: the opening runs to
// its end and the next page reads that host with no sign-in.
func TestLeavingKeepsTheToken(t *testing.T) {
	clk := &clock{t: t0}
	d := newDoor(clk.now)
	s := webfront.NewSessions(workspace(), leavingDoor{d}, clk.now)
	nonce := randomText(32)
	_, raw, err := s.SignIn(context.Background(), viewerSource, "", login("accounts", d.mint("ada", nonce, 10*time.Minute), nonce))
	got, perr := webproto.ParseSessionReply(raw)
	sess, ok := got.(*webproto.Session)
	if err != nil || perr != nil || !ok {
		t.Fatalf("sign-in: %v %v", err, perr)
	}
	left, cancel := context.WithCancel(webserver.WithHost(context.Background(), "b"))
	cancel()
	if _, _, err := s.Do(left, "POST", "/v2/web/observe", sess.Session, []byte(`{"operation":"inventory"}`)); err == nil {
		t.Fatal("an observation for a viewer who left was answered")
	}
	status, body, err := s.Do(webserver.WithHost(context.Background(), "b"), "POST", "/v2/web/observe", sess.Session, []byte(`{"operation":"inventory"}`))
	if err != nil || status != 200 || string(body) != `{"host":"b"}` {
		t.Fatalf("b after the viewer came back: %d %s %v", status, body, err)
	}
}

// TestSignOutDuringFallback: a viewer who signs out while a renewal is
// about to open a host session through an unopened host gets no session
// there: the renewal stops once it holds that host's slot.
func TestSignOutDuringFallback(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 10*time.Minute)
	f.door.setDown("a", errUnreachable)
	f.clk.add(11 * time.Minute)
	var once sync.Once
	t.Cleanup(webfront.SetBeforeSlotLock(func(string) {
		once.Do(func() { f.s.Do(context.Background(), "DELETE", "/v2/web/sessions", sess.Session, nil) })
	}))
	if _, got, err := f.signIn(t, sess.Session, 10*time.Minute); got != nil || err == nil {
		t.Fatalf("renewal after sign-out: %#v %v", got, err)
	}
	f.door.mu.Lock()
	defer f.door.mu.Unlock()
	for _, host := range []string{"b", "c"} {
		if n := len(f.door.sessions[host]); n != 0 {
			t.Fatalf("%d sessions left on %s", n, host)
		}
	}
}

// stuckDoor never answers a DELETE to host: the call waits for its end.
type stuckDoor struct {
	*fakeDoor
	host string
}

func (d stuckDoor) Do(ctx context.Context, host string, r webproto.RelayRequest) (webproto.RelayReply, error) {
	if host == d.host && r.Method == "DELETE" {
		<-ctx.Done()
		return webproto.RelayReply{}, fmt.Errorf("%w: %v", webdoor.ErrUnreachable, ctx.Err())
	}
	return d.fakeDoor.Do(ctx, host, r)
}

// TestEndAllOnStop: as bench-web stops, every viewer's host sessions are
// ended at once, within the deadline even when a host does not answer,
// and the viewers are forgotten.
func TestEndAllOnStop(t *testing.T) {
	f := newFront(t)
	f.s = webfront.NewSessions(workspace(), stuckDoor{f.door, "c"}, f.clk.now)
	var viewers []string
	for range 2 {
		_, sess := f.mustSignIn(t, "", 10*time.Minute)
		for _, host := range []string{"a", "b", "c"} {
			if status, _, err := f.observe(sess.Session, host); err != nil || status != 200 {
				t.Fatalf("observe %s: %d %v", host, status, err)
			}
		}
		viewers = append(viewers, sess.Session)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	f.s.EndAll(ctx)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("EndAll took %v", took)
	}
	f.door.mu.Lock()
	left := map[string]int{"a": len(f.door.sessions["a"]), "b": len(f.door.sessions["b"]), "c": len(f.door.sessions["c"])}
	f.door.mu.Unlock()
	if left["a"] != 0 || left["b"] != 0 || left["c"] != 2 {
		t.Fatalf("host sessions left: %v", left)
	}
	for _, h := range viewers {
		if _, _, err := f.observe(h, "a"); !errors.Is(err, webserver.ErrSignInAgain) {
			t.Fatalf("a viewer after the stop: %v", err)
		}
	}
}

// TestEvictedViewerEnded: a full table drops the session ending soonest
// and ends its host sessions.
func TestEvictedViewerEnded(t *testing.T) {
	f := newFront(t)
	_, first := f.mustSignIn(t, "", 10*time.Minute)
	f.observe(first.Session, "a")
	handle := f.handles()["a"]
	for range 1024 {
		f.clk.add(time.Second)
		f.mustSignIn(t, "", 10*time.Minute)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		ended := slices.ContainsFunc(f.door.requests("DELETE", "/v2/web/sessions"), func(s seen) bool { return s.host == "a" && s.session == handle })
		if ended {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the evicted viewer's host session was not ended")
		}
	}
	if _, _, err := f.observe(first.Session, "a"); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("the evicted viewer: %v", err)
	}
}

// A stream call goes to the host WithHost names with the viewer's session
// there, as an observation does, and a dead host session it cannot reopen
// (the token was presented there already) is a sign-in again.
func TestStreamCallLikeObservation(t *testing.T) {
	f := newFront(t)
	_, sess := f.mustSignIn(t, "", 30*time.Minute)
	stream := func() (int, error) {
		status, _, err := f.s.Do(webserver.WithHost(context.Background(), "b"), "POST", "/v2/web/stream", sess.Session, []byte(`{}`))
		return status, err
	}
	if status, err := stream(); status != 200 || err != nil {
		t.Fatalf("stream: %d %v", status, err)
	}
	f.door.kill("b")
	if _, err := stream(); !errors.Is(err, webserver.ErrSignInAgain) {
		t.Fatalf("after the host session died: %v, want ErrSignInAgain", err)
	}
	got := f.door.requests("POST", "/v2/web/stream")
	if len(got) != 2 || got[0].host != "b" || got[0].session == sess.Session || got[1].session != got[0].session {
		t.Fatalf("stream calls %+v", got)
	}
}

// A host that refuses the viewer's token on a reopen is a
// webserver.ErrRefused, then and on every later call with that token (a
// stream from it ends signed_out); one answering unavailable (busy, or off
// the contract) is not, as it may pass. For pages both are ErrHostRefused.
func TestReopenRefusedOnlyWhenRefused(t *testing.T) {
	for code, refused := range map[string]bool{webproto.CodeInvalidToken: true, webproto.CodeForbidden: true, webproto.CodeUnavailable: false} {
		f := newFront(t)
		_, sess := f.mustSignIn(t, "", 30*time.Minute)
		f.observe(sess.Session, "b")
		// b misses the quiet re-sign-in, so the new token can reopen it.
		f.door.setDown("b", fmt.Errorf("%w: b", webdoor.ErrHostKey))
		f.mustSignIn(t, sess.Session, 30*time.Minute)
		f.door.setDown("b", nil)
		f.door.kill("b")
		f.door.mu.Lock()
		f.door.codes = map[string]string{"b": code}
		f.door.mu.Unlock()
		for _, when := range []string{"reopen", "later"} {
			_, _, err := f.s.Do(webserver.WithHost(context.Background(), "b"), "POST", "/v2/web/stream", sess.Session, []byte(`{}`))
			if !errors.Is(err, webfront.ErrHostRefused) || errors.Is(err, webserver.ErrRefused) != refused {
				t.Fatalf("%s, %s: %v", code, when, err)
			}
		}
	}
}
