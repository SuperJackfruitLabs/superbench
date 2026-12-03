package webserver

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// clock is the rig's fake time, shared by bench-web and the fake benchd.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); defer c.mu.Unlock(); c.t = t }

// listenUnix serves h on a fresh Unix socket (short path) until the test ends.
func listenUnix(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sbw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

// signInSeen is one POST /v2/web/sessions as the fake benchd got it.
type signInSeen struct {
	session, source string
	req             webproto.SessionRequest
}

// sessionsBenchd is a fake benchd for sign-in: one issuer "accounts", ID
// tokens the fake issuer minted (each bound to a nonce, single use), key
// codes (single use), and sessions renewed in place for the same principal.
type sessionsBenchd struct {
	mu       sync.Mutex
	now      func() time.Time
	issuer   string // the fake issuer's base URL
	tokens   map[string]string
	codes    map[string]bool
	sessions map[string]string
	signIns  []signInSeen
	deleted  []string
	// failDelete answers every DELETE unavailable.
	failDelete bool
	// observe answers /v2/web/observe for the session's principal ("" when
	// the session is not live); nil is a host with no benches.
	observe func(w http.ResponseWriter, raw []byte, principal string)
}

func (b *sessionsBenchd) reply(w http.ResponseWriter, op string, result any, code string) {
	e := webproto.Envelope{Version: webproto.SessionVersion, Operation: op, OK: code == "", Result: result}
	status := 200
	if code != "" {
		e.Error, status = &webproto.APIError{Code: code, Message: "refused"}, webproto.SessionStatus(code)
	}
	raw, err := webproto.EncodeSessionReply(e)
	if err != nil {
		panic(err)
	}
	w.WriteHeader(status)
	w.Write(raw)
}

func (b *sessionsBenchd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	switch {
	case r.URL.Path == "/v2/web/config":
		b.reply(w, webproto.OperationConfig, webproto.Config{Issuers: []webproto.ConfigIssuer{{Name: "accounts", Issuer: b.issuer,
			AuthorizationEndpoint: b.issuer + "/authorize?tenant=bench", TokenEndpoint: b.issuer + "/token", ClientID: "bench-web-client"}}}, "")
	case r.URL.Path == "/v2/web/sessions" && r.Method == "DELETE":
		h := r.Header.Get(webproto.HeaderSession)
		b.deleted = append(b.deleted, h)
		if b.failDelete {
			b.reply(w, webproto.OperationSessionEnd, nil, webproto.CodeUnavailable)
			return
		}
		if _, ok := b.sessions[h]; !ok {
			b.reply(w, webproto.OperationSessionEnd, nil, webproto.CodeNotFound)
			return
		}
		delete(b.sessions, h)
		b.reply(w, webproto.OperationSessionEnd, struct{}{}, "")
	case r.URL.Path == "/v2/web/sessions":
		req, err := webproto.ParseSessionRequest(raw)
		if err != nil {
			b.reply(w, webproto.OperationSession, nil, webproto.CodeInvalidRequest)
			return
		}
		old := r.Header.Get(webproto.HeaderSession)
		b.signIns = append(b.signIns, signInSeen{old, r.Header.Get(webproto.HeaderSource), req})
		principal, grants := "", 15*time.Minute
		switch {
		case req.OIDC != nil:
			nonce, ok := b.tokens[req.OIDC.IDToken]
			delete(b.tokens, req.OIDC.IDToken)
			if ok && nonce == req.OIDC.Nonce && req.OIDC.Issuer == "accounts" {
				principal = "ada"
			}
		case b.codes[req.KeyLogin.Code]:
			delete(b.codes, req.KeyLogin.Code)
			principal, grants = "kay", 8*time.Hour
		}
		if principal == "" {
			b.reply(w, webproto.OperationSession, nil, webproto.CodeInvalidToken)
			return
		}
		h := old
		if p, live := b.sessions[old]; !live || p != principal {
			if live {
				b.reply(w, webproto.OperationSession, nil, webproto.CodeForbidden)
				return
			}
			h, _ = random(32)
		}
		b.sessions[h] = principal
		b.reply(w, webproto.OperationSession, webproto.Session{Session: h, Principal: principal, ExpiresAt: now.Add(8 * time.Hour), GrantsUntil: now.Add(grants)}, "")
	case r.URL.Path == "/v2/web/observe":
		observe := b.observe
		if observe == nil {
			observe = (&observer{}).serve
		}
		observe(w, raw, b.sessions[r.Header.Get(webproto.HeaderSession)])
	default:
		http.NotFound(w, r)
	}
}

// grant is what the fake issuer bound a code to at /authorize.
type grant struct{ challenge, nonce string }

// fakeIssuer is an OIDC issuer's token endpoint over TLS. The test plays
// its /authorize by reading the redirect bench-web sent.
type fakeIssuer struct {
	mu        sync.Mutex
	srv       *httptest.Server
	benchd    *sessionsBenchd
	codes     map[string]grant
	forms     []url.Values
	auth      []string // Authorization headers seen
	nonceSkew bool     // mint the ID token for another nonce
}

func (f *fakeIssuer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forms = append(f.forms, r.PostForm)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	g, ok := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code"))
	if r.URL.Path != "/token" || r.Method != "POST" || !ok || challenge(r.PostForm.Get("code_verifier")) != g.challenge {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	tok, _ := random(24)
	tok = "eyJhbGciOiJFUzI1NiJ9." + tok + ".c2ln"
	nonce := g.nonce
	if f.nonceSkew {
		nonce = "another_nonce_another_nonce"
	}
	f.benchd.mu.Lock()
	f.benchd.tokens[tok] = nonce
	f.benchd.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{"id_token": tok, "access_token": "access-not-kept", "refresh_token": "refresh-not-kept", "token_type": "Bearer"})
}

// authorize plays the issuer's /authorize for a redirect bench-web sent:
// it checks the request and returns the code it issued and the state.
func (f *fakeIssuer) authorize(t *testing.T, s *Server, location string, quiet bool) (code, state, nonce string) {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, f.srv.URL+"/authorize?") {
		t.Fatalf("redirect to %q, want the issuer's authorization endpoint", location)
	}
	q := u.Query()
	origin := "http://" + s.address.String()
	if s.public != "" {
		origin = s.public
	}
	want := map[string]string{"response_type": "code", "client_id": "bench-web-client", "redirect_uri": origin + "/callback",
		"scope": "openid", "code_challenge_method": "S256", "tenant": "bench"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("authorize %s = %q, want %q", k, q.Get(k), v)
		}
	}
	if got := q.Get("prompt"); (got == "none") != quiet || (!quiet && got != "") {
		t.Errorf("prompt = %q, quiet %v", got, quiet)
	}
	if len(q.Get("code_challenge")) != 43 || len(q.Get("state")) != 43 || len(q.Get("nonce")) != 43 {
		t.Errorf("challenge %q state %q nonce %q", q.Get("code_challenge"), q.Get("state"), q.Get("nonce"))
	}
	code, _ = random(16)
	f.mu.Lock()
	f.codes[code] = grant{q.Get("code_challenge"), q.Get("nonce")}
	f.mu.Unlock()
	return code, q.Get("state"), q.Get("nonce")
}

// rig is bench-web with a fake benchd, a fake issuer and a fake clock.
type rig struct {
	s    *Server
	b    *sessionsBenchd
	iss  *fakeIssuer
	clk  *clock
	logs *bytes.Buffer
}

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func newRig(t *testing.T) *rig { t.Helper(); return newRigWith(t, webOn("127.0.0.1:0")) }

// newRigWith is the rig with bench-web started from sw.
func newRigWith(t *testing.T, sw activation.Switches) *rig {
	t.Helper()
	clk := &clock{t: t0}
	b := &sessionsBenchd{now: clk.now, tokens: map[string]string{}, codes: map[string]bool{}, sessions: map[string]string{}}
	iss := &fakeIssuer{benchd: b, codes: map[string]grant{}}
	iss.srv = httptest.NewTLSServer(iss)
	t.Cleanup(iss.srv.Close)
	b.issuer = iss.srv.URL
	s, err := New(Config{Socket: listenUnix(t, b), Switches: sw, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.ln.Close() })
	// The real token client, trusting only the test issuer's certificate.
	roots := x509.NewCertPool()
	roots.AddCert(iss.srv.Certificate())
	s.tokens.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	logs := &bytes.Buffer{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &rig{s: s, b: b, iss: iss, clk: clk, logs: logs}
}

// tab is one browser: it keeps the cookies the server sets.
type tab struct {
	h      http.Handler
	jar    map[string]*http.Cookie
	remote string // the connection's address
}

// tab is a browser on a tailnet address (key links work only from private
// ones).
func (r *rig) tab() *tab {
	return &tab{h: r.s.Handler(), jar: map[string]*http.Cookie{}, remote: "100.64.0.20:5000"}
}

// tabFrom is a browser connecting from remote (host:port).
func (r *rig) tabFrom(remote string) *tab {
	b := r.tab()
	b.remote = remote
	return b
}

// do sends a request with the tab's cookies and headers given as name, value
// pairs, and keeps the cookies the reply sets.
func (b *tab) do(method, target, body string, headers ...string) (*http.Response, string) {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = b.remote
	for _, c := range b.jar {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	resp := rec.Result()
	for _, c := range resp.Cookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
		} else {
			b.jar[c.Name] = c
		}
	}
	raw, _ := io.ReadAll(resp.Body)
	return resp, string(raw)
}

// setCookieLine is the reply's Set-Cookie line for name.
func setCookieLine(resp *http.Response, name string) string {
	for _, line := range resp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(line, name+"=") {
			return line
		}
	}
	return ""
}

// signInOIDC runs the whole code flow in b, started from a page of this
// origin, and returns the callback reply.
func (r *rig) signInOIDC(t *testing.T, b *tab, back string) (*http.Response, string) {
	t.Helper()
	return r.signInOIDCFrom(t, b, back, "same-origin")
}

// signInOIDCFrom is signInOIDC with the start's Sec-Fetch-Site.
func (r *rig) signInOIDCFrom(t *testing.T, b *tab, back, site string) (*http.Response, string) {
	t.Helper()
	resp, _ := b.do("GET", "/signin?"+url.Values{"issuer": {"accounts"}, "return": {back}}.Encode(), "", "Sec-Fetch-Site", site)
	if resp.StatusCode != 302 {
		t.Fatalf("signin: %d", resp.StatusCode)
	}
	code, state, _ := r.iss.authorize(t, r.s, resp.Header.Get("Location"), false)
	return b.do("GET", "/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), "")
}

func (r *rig) signIns() []signInSeen {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	return append([]signInSeen(nil), r.b.signIns...)
}

func TestCodeFlowWithPKCEAndNonce(t *testing.T) {
	r := newRig(t)
	b := r.tab()
	resp, _ := b.do("GET", "/signin?issuer=accounts&return=%2Fk%2Fb1%2Fchanges%3Fcompare%3Dbase", "")
	if resp.StatusCode != 302 {
		t.Fatalf("signin: %d", resp.StatusCode)
	}
	line := setCookieLine(resp, "__Host-sb_login")
	for _, attr := range []string{"Path=/", "Max-Age=600", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(line, "; "+attr) {
			t.Errorf("__Host-sb_login %q lacks %s", line, attr)
		}
	}
	code, state, nonce := r.iss.authorize(t, r.s, resp.Header.Get("Location"), false)
	if strings.Contains(line, state) || strings.Contains(line, nonce) {
		t.Fatal("__Host-sb_login is not sealed")
	}
	resp, body := b.do("GET", "/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), "")
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/k/b1/changes?compare=base" {
		t.Fatalf("callback: %d %q %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	session := setCookieLine(resp, "__Host-sb_session")
	for _, attr := range []string{"Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(session, "; "+attr) {
			t.Errorf("__Host-sb_session %q lacks %s", session, attr)
		}
	}
	if strings.Contains(session, "Max-Age") || strings.Contains(session, "Expires") || strings.Contains(session+line, "Domain") {
		t.Errorf("__Host-sb_session is not a session cookie: %q", session)
	}
	if _, ok := b.jar["__Host-sb_login"]; ok || !strings.Contains(setCookieLine(resp, "__Host-sb_login"), "Max-Age=0") {
		t.Fatal("__Host-sb_login not cleared at the callback")
	}

	// The token endpoint: form POST, the verifier, no secret.
	r.iss.mu.Lock()
	form, auth := r.iss.forms[0], r.iss.auth[0]
	r.iss.mu.Unlock()
	for _, k := range []string{"client_secret", "client_assertion"} {
		if form.Has(k) {
			t.Errorf("token request sent %s", k)
		}
	}
	if auth != "" || form.Get("grant_type") != "authorization_code" || form.Get("client_id") != "bench-web-client" ||
		form.Get("redirect_uri") != "http://"+r.s.address.String()+"/callback" || len(form.Get("code_verifier")) != 43 {
		t.Fatalf("token request: %v auth %q", form, auth)
	}
	// benchd got the issuer's name, the ID token as minted and the nonce.
	seen := r.signIns()
	if len(seen) != 1 || seen[0].req.OIDC == nil || seen[0].req.OIDC.Issuer != "accounts" || seen[0].req.OIDC.Nonce != nonce ||
		seen[0].source != "100.64.0.20" || seen[0].session != "" {
		t.Fatalf("benchd saw %+v", seen)
	}
	tok := seen[0].req.OIDC.IDToken
	if !strings.HasPrefix(tok, "eyJhbGciOiJFUzI1NiJ9.") || b.jar["__Host-sb_session"].Value == tok {
		t.Fatalf("token %q", tok)
	}
	for _, secret := range []string{tok, code, form.Get("code_verifier"), b.jar["__Host-sb_session"].Value} {
		if strings.Contains(r.logs.String(), secret) || strings.Contains(body, secret) {
			t.Errorf("a secret reached the logs or the page")
		}
	}
	// The session admits the pages: the placeholder answers, no sign-in.
	if resp, _ := b.do("GET", "/k/b1/changes", ""); resp.StatusCode != 404 {
		t.Fatalf("signed-in page: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// requireSession hands the viewer to the handler.
	var got Viewer
	req := httptest.NewRequest("GET", "/k/b1", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-sb_session", Value: b.jar["__Host-sb_session"].Value})
	r.s.requireSession(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got, _ = viewerFrom(r.Context()) })).ServeHTTP(httptest.NewRecorder(), req)
	if got.Principal != "ada" || got.Handle != b.jar["__Host-sb_session"].Value {
		t.Fatalf("viewer %+v", got)
	}
	// A cookie without the __Host- prefix (one a sibling subdomain could
	// set) is not a session.
	bare := httptest.NewRequest("GET", "/k/b1", nil)
	bare.AddCookie(&http.Cookie{Name: "sb_session", Value: b.jar["__Host-sb_session"].Value})
	rec := httptest.NewRecorder()
	r.s.requireSession(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("an unprefixed cookie admitted") })).ServeHTTP(rec, bare)
	if rec.Code != 302 {
		t.Fatalf("unprefixed cookie: %d", rec.Code)
	}
	// Without a session: pages go to sign-in, /api/ gets the reauth reply.
	anon := r.tab()
	if resp, _ := anon.do("GET", "/k/b1/changes", ""); resp.StatusCode != 302 || resp.Header.Get("Location") != "/signin?return=%2Fk%2Fb1%2Fchanges" {
		t.Fatalf("anonymous page: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, body := anon.do("GET", "/api/k/b1/now", ""); resp.StatusCode != 401 || strings.TrimSpace(body) != `{"reauth":"/signin?return=%2Fk%2Fb1"}` {
		t.Fatalf("anonymous api: %d %s", resp.StatusCode, body)
	}
}

func TestCallbackRejectsForeignStateAndNonce(t *testing.T) {
	r := newRig(t)
	noSession := func(what string, b *tab, resp *http.Response) {
		t.Helper()
		if resp.StatusCode == 302 || b.jar["__Host-sb_session"] != nil || setCookieLine(resp, "__Host-sb_session") != "" {
			t.Errorf("%s: %d opened a session", what, resp.StatusCode)
		}
	}
	// A state from another browser: B finishes A's sign-in with B's __Host-sb_login.
	a, victim := r.tab(), r.tab()
	resp, _ := a.do("GET", "/signin?issuer=accounts", "")
	code, state, _ := r.iss.authorize(t, r.s, resp.Header.Get("Location"), false)
	victim.do("GET", "/signin?issuer=accounts", "")
	cb := "/callback?" + url.Values{"code": {code}, "state": {state}}.Encode()
	resp, _ = victim.do("GET", cb, "")
	noSession("foreign state", victim, resp)
	// No __Host-sb_login at all, and one sealed by another process.
	bare := r.tab()
	resp, _ = bare.do("GET", cb, "")
	noSession("no __Host-sb_login", bare, resp)
	other := newRig(t)
	o := other.tab()
	o.do("GET", "/signin?issuer=accounts", "")
	stranger := r.tab()
	stranger.jar["__Host-sb_login"] = o.jar["__Host-sb_login"]
	resp, _ = stranger.do("GET", cb, "")
	noSession("foreign key", stranger, resp)
	tampered := r.tab()
	flipped := []byte(a.jar["__Host-sb_login"].Value)
	flipped[20] ^= 1
	tampered.jar["__Host-sb_login"] = &http.Cookie{Name: "__Host-sb_login", Value: string(flipped)}
	resp, _ = tampered.do("GET", cb, "")
	noSession("tampered __Host-sb_login", tampered, resp)
	// A's own sealed value under the unprefixed name a sibling could set.
	tossed := r.tab()
	tossed.jar["sb_login"] = &http.Cookie{Name: "sb_login", Value: a.jar["__Host-sb_login"].Value}
	resp, _ = tossed.do("GET", cb, "")
	noSession("unprefixed sb_login", tossed, resp)
	if n := len(r.signIns()); n != 0 {
		t.Fatalf("%d sign-ins reached benchd", n)
	}
	r.iss.mu.Lock()
	calls := len(r.iss.forms)
	r.iss.mu.Unlock()
	if calls != 0 {
		t.Fatalf("%d token calls for refused callbacks", calls)
	}

	// A's own callback works once; a replay with a copied __Host-sb_login does not.
	copied := *a.jar["__Host-sb_login"]
	if resp, _ := a.do("GET", cb, ""); resp.StatusCode != 302 || a.jar["__Host-sb_session"] == nil {
		t.Fatalf("own callback: %d", resp.StatusCode)
	}
	replay := r.tab()
	replay.jar["__Host-sb_login"] = &copied
	resp, _ = replay.do("GET", cb, "")
	noSession("replayed callback", replay, resp)
	r.iss.mu.Lock()
	calls = len(r.iss.forms)
	r.iss.mu.Unlock()
	if n := len(r.signIns()); n != 1 || calls != 1 {
		t.Fatalf("replay reached benchd or the issuer: %d sign-ins, %d token calls", n, calls)
	}

	// An ID token bound to another nonce: benchd refuses, no session.
	r.iss.mu.Lock()
	r.iss.nonceSkew = true
	r.iss.mu.Unlock()
	n := r.tab()
	resp, _ = r.signInOIDC(t, n, "/")
	noSession("nonce mismatch", n, resp)
	if resp.StatusCode != 401 {
		t.Fatalf("nonce mismatch: %d", resp.StatusCode)
	}
	r.iss.mu.Lock()
	r.iss.nonceSkew = false
	r.iss.mu.Unlock()

	// __Host-sb_login older than ten minutes.
	late := r.tab()
	resp, _ = late.do("GET", "/signin?issuer=accounts", "")
	code, state, _ = r.iss.authorize(t, r.s, resp.Header.Get("Location"), false)
	r.clk.set(t0.Add(loginTTL + time.Second))
	resp, _ = late.do("GET", "/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), "")
	noSession("expired __Host-sb_login", late, resp)
	if late.jar["__Host-sb_login"] != nil {
		t.Fatal("__Host-sb_login kept after a refused callback")
	}
}

func TestReturnPathSameOriginOnly(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "/",
		"/":                             "/",
		"/k/b1/changes?compare=base":    "/k/b1/changes?compare=base",
		"/k/b1/files/a%20b":             "/k/b1/files/a%20b",
		"https://evil.example/":         "/",
		"//evil.example":                "/",
		"//evil.example/k/b1":           "/",
		"/\\evil.example":               "/",
		"/k/b1\\..\\x":                  "/",
		"\\\\evil.example":              "/",
		"/\t/evil.example":              "/",
		"/\n/evil.example":              "/",
		"/k/b1\r\nSet-Cookie: x=1":      "/",
		"/k/\x7f":                       "/",
		"/k/é":                          "/",
		"/%2F%2Fevil.example":           "/",
		"/%2f/evil.example":             "/",
		"/%5Cevil.example":              "/",
		"/k/%5c..%5cx":                  "/",
		"/k/b1%0d%0aSet-Cookie:%20x=1":  "/",
		"/%09/evil.example":             "/",
		"/k/%7f":                        "/",
		"javascript:alert(1)":           "/",
		"evil.example":                  "/",
		"https:/evil.example":           "/",
		"/signin?return=//evil":         "/",
		"/callback?code=x":              "/",
		"/signout":                      "/",
		"/key-login":                    "/",
		"/" + strings.Repeat("a", 3000): "/",
	} {
		if got := safeReturn(in); got != want {
			t.Errorf("safeReturn(%q) = %q, want %q", in, got, want)
		}
	}
	// End to end: an open-redirect return lands on "/".
	r := newRig(t)
	for _, evil := range []string{"https://evil.example/", "//evil.example", "/\\evil.example"} {
		b := r.tab()
		_, page := b.do("GET", "/signin?"+url.Values{"return": {evil}}.Encode(), "")
		if strings.Contains(page, "evil") || !strings.Contains(page, `href="/signin?issuer=accounts&amp;return=%2F"`) {
			t.Errorf("%q: sign-in page %s", evil, page)
		}
		resp, body := r.signInOIDC(t, b, evil)
		if resp.StatusCode != 302 || resp.Header.Get("Location") != "/" || strings.Contains(body, "evil") {
			t.Errorf("%q: callback %d %q", evil, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

func TestQuietResignInAfterTwelveMinutes(t *testing.T) {
	r := newRig(t)
	b := r.tab()
	if resp, _ := r.signInOIDC(t, b, "/"); resp.StatusCode != 302 {
		t.Fatalf("sign-in: %d", resp.StatusCode)
	}
	handle := b.jar["__Host-sb_session"].Value
	at := func(d time.Duration) { r.clk.set(t0.Add(d)) }
	page := "/k/b1/changes?compare=base"

	at(12*time.Minute - time.Second)
	if resp, _ := b.do("GET", page, ""); resp.StatusCode != 404 {
		t.Fatalf("11:59: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	at(12 * time.Minute)
	if resp, body := b.do("GET", "/api/k/b1/now", ""); resp.StatusCode != 401 || strings.TrimSpace(body) != `{"reauth":"/signin?return=%2Fk%2Fb1"}` {
		t.Fatalf("12:00 api: %d %s", resp.StatusCode, body)
	}
	resp, _ := b.do("GET", page, "")
	if resp.StatusCode != 302 {
		t.Fatalf("12:00 page: %d", resp.StatusCode)
	}
	_, state, _ := r.iss.authorize(t, r.s, resp.Header.Get("Location"), true)
	// At most every 12 minutes: the next navigation is not sent again.
	at(12*time.Minute + time.Second)
	if resp, _ := b.do("GET", page, ""); resp.StatusCode != 404 {
		t.Fatalf("12:01: %d", resp.StatusCode)
	}
	// The issuer says login_required: the sign-in page, keeping the path.
	resp, body := b.do("GET", "/callback?"+url.Values{"error": {"login_required"}, "state": {state}}.Encode(), "")
	if resp.StatusCode != 200 || !strings.Contains(body, `href="/signin?issuer=accounts&amp;return=%2Fk%2Fb1%2Fchanges%3Fcompare%3Dbase"`) {
		t.Fatalf("login_required: %d %s", resp.StatusCode, body)
	}

	// Twelve minutes later the quiet sign-in runs again and succeeds: benchd
	// renews the same session, so its grants move on.
	at(24 * time.Minute)
	resp, _ = b.do("GET", page, "")
	if resp.StatusCode != 302 {
		t.Fatalf("24:00: %d", resp.StatusCode)
	}
	code, state, _ := r.iss.authorize(t, r.s, resp.Header.Get("Location"), true)
	resp, body = b.do("GET", "/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), "")
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/k/b1/changes?compare=base" || b.jar["__Host-sb_session"].Value != handle {
		t.Fatalf("quiet callback: %d %s", resp.StatusCode, body)
	}
	if seen := r.signIns(); len(seen) != 2 || seen[1].session != handle {
		t.Fatalf("renewal did not carry the session: %+v", seen)
	}
	at(36*time.Minute - time.Second)
	if resp, _ := b.do("GET", page, ""); resp.StatusCode != 404 {
		t.Fatalf("after renewal: %d", resp.StatusCode)
	}
	// A key session never goes to an issuer.
	r.b.mu.Lock()
	r.b.codes[strings.Repeat("K", 43)] = true
	r.b.mu.Unlock()
	k := r.tab()
	k.do("POST", "/key-login", `{"code":"`+strings.Repeat("K", 43)+`"}`, "Content-Type", "application/json", "Sec-Fetch-Site", "same-origin")
	// Its grants last the session: inside their last three minutes.
	at(36*time.Minute + 8*time.Hour - 2*time.Minute)
	if resp, _ := k.do("GET", page, ""); resp.StatusCode != 404 {
		t.Fatalf("key session: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestKeyLoginOnce(t *testing.T) {
	r := newRig(t)
	code := strings.Repeat("A", 42) + "w"
	r.b.mu.Lock()
	r.b.codes[code] = true
	r.b.mu.Unlock()
	b := r.tab()
	// Opened from a terminal (Sec-Fetch-Site none): the script posts at
	// once. Anything else, an absent header included: only a button.
	button := `<button id="key-login" type="button">Sign in with this key link</button>`
	for _, site := range []string{"", "none", "cross-site", "same-site", "same-origin"} {
		resp, body := b.do("GET", "/key-login", "", "Sec-Fetch-Site", site)
		auto := site == "none"
		if resp.StatusCode != 200 || !strings.Contains(body, `<script src="/key-login.js" defer></script>`) || strings.Count(body, "<script") != 1 || strings.Contains(body, button) == auto {
			t.Fatalf("key-login page from %q: %d %s", site, resp.StatusCode, body)
		}
	}
	resp, body := b.do("GET", "/key-login", "")
	checkHeaders(t, "key-login", resp.Header, "no-store")
	if resp, js := b.do("GET", "/key-login.js", ""); resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") || !strings.Contains(js, "location.hash") || !strings.Contains(js, `getElementById("key-login")`) {
		t.Fatalf("script: %d", resp.StatusCode)
	}
	post := `{"code":"` + code + `"}`
	// Refused before benchd: a form post, a cross-site fetch, a bad code.
	for _, tc := range [][]string{
		{"Content-Type", "application/x-www-form-urlencoded"},
		{"Content-Type", "application/json", "Sec-Fetch-Site", "cross-site"},
		{"Content-Type", "application/json", "Sec-Fetch-Site", "same-site"},
		{"Content-Type", "application/json"},
		{"Content-Type", "application/json", "Origin", "https://evil.example"},
	} {
		if resp, _ := r.tab().do("POST", "/key-login", post, tc...); resp.StatusCode != 403 {
			t.Errorf("%v: %d", tc, resp.StatusCode)
		}
	}
	if resp, _ := r.tab().do("POST", "/key-login", `{"code":"short"}`, "Content-Type", "application/json", "Sec-Fetch-Site", "same-origin"); resp.StatusCode != 401 {
		t.Errorf("bad code: %d", resp.StatusCode)
	}
	if n := len(r.signIns()); n != 0 {
		t.Fatalf("%d refused posts reached benchd", n)
	}
	resp, body = b.do("POST", "/key-login", post, "Content-Type", "application/json", "Sec-Fetch-Site", "same-origin")
	if resp.StatusCode != 200 || strings.TrimSpace(body) != `{"next":"/"}` || b.jar["__Host-sb_session"] == nil || !strings.Contains(setCookieLine(resp, "__Host-sb_session"), "SameSite=Lax") {
		t.Fatalf("key login: %d %s", resp.StatusCode, body)
	}
	if seen := r.signIns(); len(seen) != 1 || seen[0].req.KeyLogin == nil || seen[0].req.KeyLogin.Code != code || seen[0].source != "100.64.0.20" {
		t.Fatalf("benchd saw %+v", seen)
	}
	// The same code again, from another browser (one that sends Origin
	// but not Sec-Fetch-Site): the sign-in page.
	again := r.tab()
	resp, body = again.do("POST", "/key-login", post, "Content-Type", "application/json", "Origin", "http://"+r.s.address.String())
	if resp.StatusCode != 401 || strings.TrimSpace(body) != `{"reauth":"/signin?note=key_failed"}` || again.jar["__Host-sb_session"] != nil {
		t.Fatalf("second use: %d %s", resp.StatusCode, body)
	}
	if _, page := again.do("GET", "/signin?note=key_failed", ""); !strings.Contains(page, "already used or has expired") || !strings.Contains(page, "bench web-login") {
		t.Fatalf("sign-in page: %s", page)
	}
	if strings.Contains(r.logs.String(), code) {
		t.Fatal("the code reached the logs")
	}
}

func TestSignOutEndsAtBenchd(t *testing.T) {
	r := newRig(t)
	b := r.tab()
	r.signInOIDC(t, b, "/")
	handle := b.jar["__Host-sb_session"].Value
	if resp, body := b.do("GET", "/signout", ""); resp.StatusCode != 200 || !strings.Contains(body, `<form method="post" action="/signout">`) {
		t.Fatalf("signout page: %d %s", resp.StatusCode, body)
	}
	// A cross-site post ends nothing.
	if resp, _ := b.do("POST", "/signout", "", "Sec-Fetch-Site", "cross-site"); resp.StatusCode != 403 || b.jar["__Host-sb_session"] == nil {
		t.Fatalf("cross-site signout: %d", resp.StatusCode)
	}
	resp, _ := b.do("POST", "/signout", "", "Sec-Fetch-Site", "same-origin")
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/signin?note=signed_out" || b.jar["__Host-sb_session"] != nil {
		t.Fatalf("signout: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	r.b.mu.Lock()
	deleted, live := r.b.deleted, len(r.b.sessions)
	r.b.mu.Unlock()
	if len(deleted) != 1 || deleted[0] != handle || live != 0 {
		t.Fatalf("benchd: deleted %q, %d live", deleted, live)
	}
	// The old handle, sent again, is not a session here.
	b.jar["__Host-sb_session"] = &http.Cookie{Name: "__Host-sb_session", Value: handle}
	if resp, _ := b.do("GET", "/k/b1/changes", ""); resp.StatusCode != 302 || !strings.HasPrefix(resp.Header.Get("Location"), "/signin?") {
		t.Fatalf("after signout: %d", resp.StatusCode)
	}
	if _, page := r.tab().do("GET", "/signin?note=signed_out", ""); !strings.Contains(page, "You are signed out.") {
		t.Fatalf("signed-out page: %s", page)
	}
}

// TestTokenEndpointRefusals: certificates verified, redirects not followed,
// replies bounded, and only a usable id_token accepted.
func TestTokenEndpointRefusals(t *testing.T) {
	r := newRig(t)
	reply := func(h http.HandlerFunc) string {
		srv := httptest.NewTLSServer(h)
		t.Cleanup(srv.Close)
		roots := x509.NewCertPool()
		roots.AddCert(srv.Certificate())
		r.s.tokens.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
		return srv.URL + "/token"
	}
	jsonReply := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
		}
	}
	cases := map[string]string{
		"redirect": reply(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				jsonReply(`{"id_token":"a.b.c"}`)(w, r)
				return
			}
			http.Redirect(w, r, "/elsewhere", 307)
		}),
		"status":    reply(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(400) }),
		"too big":   reply(jsonReply(`{"id_token":"a.b.c","pad":"` + strings.Repeat("x", maxTokenReply) + `"}`)),
		"too long":  reply(jsonReply(`{"id_token":"a.b.c"}` + strings.Repeat(" ", maxTokenReply))), // valid JSON once cut
		"no token":  reply(jsonReply(`{"access_token":"x"}`)),
		"bad token": reply(jsonReply(`{"id_token":"a b"}`)),
		"not json":  reply(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"id_token":"a.b.c"}`)) }),
	}
	for name, endpoint := range cases {
		if _, err := r.s.exchange(t.Context(), webproto.ConfigIssuer{TokenEndpoint: endpoint, ClientID: "c"}, "code", "v"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// An issuer whose certificate is not trusted is never called. (Every
	// httptest server shares one certificate, so trust nothing here.)
	r.s.tokens.Transport.(*http.Transport).TLSClientConfig.RootCAs = x509.NewCertPool()
	r.s.tokens.Transport.(*http.Transport).CloseIdleConnections()
	if _, err := r.s.exchange(t.Context(), webproto.ConfigIssuer{TokenEndpoint: r.iss.srv.URL + "/token", ClientID: "c"}, "code", "v"); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("untrusted issuer: %v", err)
	}
	// A plain-HTTP endpoint is refused outright.
	if _, err := r.s.exchange(t.Context(), webproto.ConfigIssuer{TokenEndpoint: "http://127.0.0.1:1/token"}, "code", "v"); err == nil {
		t.Fatal("http endpoint accepted")
	}
	ok := reply(jsonReply(`{"id_token":"a.b.c","refresh_token":"r"}`))
	if tok, err := r.s.exchange(t.Context(), webproto.ConfigIssuer{TokenEndpoint: ok, ClientID: "c"}, "code", "v"); err != nil || tok != "a.b.c" {
		t.Fatalf("good reply: %q %v", tok, err)
	}
}

// TestKeyLoginLeavesASignedInViewer: a key link minted by someone else,
// posted in a signed-in browser, is refused and ends nothing.
func TestKeyLoginLeavesASignedInViewer(t *testing.T) {
	r := newRig(t)
	victim := r.tab()
	r.signInOIDC(t, victim, "/")
	handle := victim.jar["__Host-sb_session"].Value
	foreign := strings.Repeat("F", 43)
	r.b.mu.Lock()
	r.b.codes[foreign] = true
	r.b.mu.Unlock()
	resp, body := victim.do("POST", "/key-login", `{"code":"`+foreign+`"}`, "Content-Type", "application/json", "Sec-Fetch-Site", "same-origin")
	if resp.StatusCode != 403 || setCookieLine(resp, "__Host-sb_session") != "" || victim.jar["__Host-sb_session"].Value != handle {
		t.Fatalf("foreign code: %d %s %q", resp.StatusCode, body, setCookieLine(resp, "__Host-sb_session"))
	}
	if strings.TrimSpace(body) != `{"reauth":"/signin?note=key_other"}` {
		t.Fatalf("foreign code reply: %s", body)
	}
	if _, page := victim.do("GET", "/signin?note=key_other", ""); !strings.Contains(page, "Sign out first to use this link") {
		t.Fatalf("key_other page: %s", page)
	}
	r.b.mu.Lock()
	deleted, live := len(r.b.deleted), r.b.sessions[handle]
	r.b.mu.Unlock()
	if deleted != 0 || live != "ada" {
		t.Fatalf("victim's session: %d deletes, live as %q", deleted, live)
	}
	if resp, _ := victim.do("GET", "/k/b1", ""); resp.StatusCode != 404 {
		t.Fatalf("victim after: %d", resp.StatusCode)
	}
}

// TestIssuerSignInReplacesAnotherPrincipal: an issuer sign-in for another
// principal than the browser's session ends that session at benchd, clears
// the cookie, and a failed end is logged by class.
func TestIssuerSignInReplacesAnotherPrincipal(t *testing.T) {
	for _, failing := range []bool{false, true} {
		r := newRig(t)
		b := r.tab()
		r.b.mu.Lock()
		r.b.codes[strings.Repeat("K", 43)] = true
		r.b.failDelete = failing
		r.b.mu.Unlock()
		b.do("POST", "/key-login", `{"code":"`+strings.Repeat("K", 43)+`"}`, "Content-Type", "application/json", "Sec-Fetch-Site", "same-origin")
		old := b.jar["__Host-sb_session"].Value
		resp, _ := r.signInOIDC(t, b, "/")
		if resp.StatusCode != 403 || b.jar["__Host-sb_session"] != nil || !strings.Contains(setCookieLine(resp, "__Host-sb_session"), "Max-Age=0") {
			t.Fatalf("failing %v: %d, cookie %q", failing, resp.StatusCode, setCookieLine(resp, "__Host-sb_session"))
		}
		r.b.mu.Lock()
		deleted := r.b.deleted
		r.b.mu.Unlock()
		if len(deleted) != 1 || deleted[0] != old {
			t.Fatalf("failing %v: deleted %q", failing, deleted)
		}
		if logged := strings.Contains(r.logs.String(), "unavailable"); logged != failing || strings.Contains(r.logs.String(), old) {
			t.Fatalf("failing %v: logs %q", failing, r.logs.String())
		}
	}
}

// TestIssuerRefusalsShowSignIn: every issuer refusal at the callback is the
// sign-in page with the return path kept; only the three "sign in visibly"
// ones are 200.
func TestIssuerRefusalsShowSignIn(t *testing.T) {
	r := newRig(t)
	for e, status := range map[string]int{"login_required": 200, "consent_required": 200, "interaction_required": 200, "access_denied": 403} {
		b := r.tab()
		resp, _ := b.do("GET", "/signin?issuer=accounts&return=%2Fk%2Fb2", "")
		_, state, _ := r.iss.authorize(t, r.s, resp.Header.Get("Location"), false)
		resp, body := b.do("GET", "/callback?"+url.Values{"error": {e}, "state": {state}}.Encode(), "")
		if resp.StatusCode != status || b.jar["__Host-sb_session"] != nil || !strings.Contains(body, `return=%2Fk%2Fb2"`) {
			t.Errorf("%s: %d %s", e, resp.StatusCode, body)
		}
	}
}

// TestSpentStatesEvictOldest: a full set forgets its oldest state to take
// a new one (ruling: no global lock-out); a state still held is refused.
func TestSpentStatesEvictOldest(t *testing.T) {
	r := newRig(t)
	for i := 0; i < maxSpent; i++ {
		if !r.s.signins.spend(fmt.Sprint("state-", i), t0) {
			t.Fatalf("state %d refused", i)
		}
	}
	if !r.s.signins.spend("one-more", t0.Add(time.Minute)) {
		t.Fatal("a full set refused a new state")
	}
	if r.s.signins.spend("one-more", t0.Add(time.Minute)) || r.s.signins.spend(fmt.Sprint("state-", maxSpent-1), t0.Add(time.Minute)) {
		t.Fatal("a held state was spent twice")
	}
	// The oldest made room.
	if !r.s.signins.spend("state-0", t0.Add(time.Minute)) {
		t.Fatal("the oldest state was not the one forgotten")
	}
	if b := r.tab(); func() int { resp, _ := b.do("GET", "/signin?issuer=accounts", ""); return resp.StatusCode }() != 302 {
		t.Fatal("a full set blocked a sign-in start")
	}
}

// TestSignInStartsCappedPerSource: one source gets at most 32 starts in ten
// minutes (an IPv6 /64 is one source); others are not held back.
func TestSignInStartsCappedPerSource(t *testing.T) {
	r := newRig(t)
	start := func(b *tab) *http.Response {
		resp, _ := b.do("GET", "/signin?issuer=accounts", "")
		return resp
	}
	for _, addrs := range [][2]string{{"198.51.100.7:4000", "198.51.100.7:4001"}, {"[2001:db8:1:2::1]:443", "[2001:db8:1:2:ffff::9]:443"}} {
		for i := 0; i < maxStartsPerSource; i++ {
			if resp := start(r.tabFrom(addrs[i%2])); resp.StatusCode != 302 {
				t.Fatalf("%s start %d: %d", addrs[0], i, resp.StatusCode)
			}
		}
		b := r.tabFrom(addrs[1])
		resp, body := b.do("GET", "/signin?issuer=accounts", "")
		if resp.StatusCode != 429 || b.jar["__Host-sb_login"] != nil || !strings.Contains(body, "Too many sign-ins from your address") {
			t.Fatalf("%s over the cap: %d %s", addrs[0], resp.StatusCode, body)
		}
	}
	// Another source still starts; the quiet path is capped too.
	if resp := start(r.tabFrom("203.0.113.8:1")); resp.StatusCode != 302 {
		t.Fatalf("other source: %d", resp.StatusCode)
	}
	if resp := start(r.tabFrom("[2001:db8:1:3::1]:443")); resp.StatusCode != 302 {
		t.Fatalf("other /64: %d", resp.StatusCode)
	}
	r.clk.set(t0.Add(startWindow))
	if resp := start(r.tabFrom("198.51.100.7:4002")); resp.StatusCode != 302 {
		t.Fatalf("after the window: %d", resp.StatusCode)
	}
}

// TestCrossSiteStartNeverEndsASession: a sign-in another site started (a
// link to /signin?issuer=…) that comes back as another principal is
// refused, and the browser's session is left as it was.
func TestCrossSiteStartNeverEndsASession(t *testing.T) {
	for _, site := range []string{"cross-site", "same-site", ""} {
		r := newRig(t)
		b := r.tab()
		r.b.mu.Lock()
		r.b.codes[strings.Repeat("K", 43)] = true
		r.b.mu.Unlock()
		b.do("POST", "/key-login", `{"code":"`+strings.Repeat("K", 43)+`"}`, "Content-Type", "application/json", "Sec-Fetch-Site", "same-origin")
		old := b.jar["__Host-sb_session"].Value
		resp, body := r.signInOIDCFrom(t, b, "/", site)
		if resp.StatusCode != 403 || setCookieLine(resp, "__Host-sb_session") != "" || b.jar["__Host-sb_session"].Value != old || !strings.Contains(body, "Sign out first") {
			t.Fatalf("%q: %d %q %s", site, resp.StatusCode, setCookieLine(resp, "__Host-sb_session"), body)
		}
		r.b.mu.Lock()
		deleted, live := len(r.b.deleted), r.b.sessions[old]
		r.b.mu.Unlock()
		if deleted != 0 || live != "kay" {
			t.Fatalf("%q: %d deletes, live as %q", site, deleted, live)
		}
		if resp, _ := b.do("GET", "/k/b1", ""); resp.StatusCode != 404 {
			t.Fatalf("%q: session after: %d", site, resp.StatusCode)
		}
	}
}
