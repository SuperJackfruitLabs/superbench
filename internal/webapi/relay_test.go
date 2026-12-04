package webapi

import (
	"bytes"
	"context"
	"log"
	"strconv"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// relayCall is call through ServeRelay, as the workspace front "front";
// headers are pairs, as for call.
func (f *fixture) relayCall(t *testing.T, method, path, body string, headers ...string) (int, []byte) {
	t.Helper()
	return f.relayAs(t, "front", method, path, body, headers...)
}

// relayAs is call through ServeRelay as the workspace front name.
func (f *fixture) relayAs(t *testing.T, name, method, path, body string, headers ...string) (int, []byte) {
	t.Helper()
	req := webproto.RelayRequest{Method: method, Path: path, Body: []byte(body)}
	for i := 0; i+1 < len(headers); i += 2 {
		switch headers[i] {
		case webproto.HeaderSession:
			req.Session = headers[i+1]
		case webproto.HeaderSource:
			req.Source = headers[i+1]
		default:
			t.Fatal("not a relay header", headers[i])
		}
	}
	reply := f.h.ServeRelay(context.Background(), name, req)
	return reply.Status, reply.Body
}

// both sends one request through the socket route and through ServeRelay and
// requires byte-identical replies; it returns the reply.
func (f *fixture) both(t *testing.T, name, method, path, body string, headers ...string) (int, string) {
	t.Helper()
	status, raw := f.call(t, relay, method, path, body, headers...)
	rstatus, rraw := f.relayCall(t, method, path, body, headers...)
	if status != rstatus || !bytes.Equal(raw, rraw) {
		t.Fatalf("%s: socket %d %s, relay %d %s", name, status, raw, rstatus, rraw)
	}
	return status, string(raw)
}

// pair is both for an observation, each path naming the session it opened.
func (f *fixture) pair(t *testing.T, name, body, onSocket, onRelay string) (int, string) {
	t.Helper()
	status, raw := f.call(t, relay, "POST", "/v2/web/observe", body, webproto.HeaderSession, onSocket)
	rstatus, rraw := f.relayCall(t, "POST", "/v2/web/observe", body, webproto.HeaderSession, onRelay)
	if status != rstatus || !bytes.Equal(raw, rraw) {
		t.Fatalf("%s: socket %d %s, relay %d %s", name, status, raw, rstatus, rraw)
	}
	return status, string(raw)
}

// relaySession signs in through the front, from source.
func (f *fixture) relaySession(t *testing.T, name, body, source string) *webproto.Session {
	t.Helper()
	status, raw := f.relayAs(t, name, "POST", "/v2/web/sessions", body, webproto.HeaderSource, source)
	got, err := webproto.ParseSessionReply(raw)
	s, ok := got.(*webproto.Session)
	if status != 200 || err != nil || !ok {
		t.Fatal("relay sign-in", status, string(raw), err)
	}
	return s
}

func observeBody(fields string) string {
	return `{"version":"` + webproto.ObservationVersion + `",` + fields + `}`
}

// Decision 4: a workspace front gets the reply the socket relay gets, byte
// for byte, for the same request: refusals (invalid request, invalid token,
// a dead session, no such session), a bench the viewer cannot see and one
// that does not exist (one not_found), and a granted observation, each path
// naming a session it opened. A front's session row carries the source the
// front reported and the relay as its opener, and its log line names it.
func TestServeRelayMatchesSocket(t *testing.T) {
	f := newFixture(t)
	f.frozen.Store(time.Now().UnixNano())
	src := []string{webproto.HeaderSource, "192.0.2.7"}
	dead := []string{webproto.HeaderSession, strings.Repeat("h", 43)}
	refusals := []struct {
		name, method, path, body string
		headers                  []string
		status                   int
		code                     string
	}{
		{"config", "POST", "/v2/web/config", "", nil, 200, `"ok":true`},
		{"bad sign-in", "POST", "/v2/web/sessions", "{}", src, 400, webproto.CodeInvalidRequest},
		{"sign-in without source", "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), nil, 400, webproto.CodeInvalidRequest},
		{"wrong nonce", "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), "abcdefghij0123456789"), src, 401, webproto.CodeInvalidToken},
		{"unknown code", "POST", "/v2/web/sessions", keyBody(strings.Repeat("A", 43)), src, 401, webproto.CodeInvalidToken},
		{"sign-out unknown", "DELETE", "/v2/web/sessions", "", dead, 404, webproto.CodeNotFound},
		{"observe dead session", "POST", "/v2/web/observe", observeBody(`"operation":"now","key":"card","bench_id":"` + f.benchID + `"`), dead, 403, webproto.CodeForbidden},
		{"observe bad body", "POST", "/v2/web/observe", "[]", dead, 400, webproto.CodeInvalidRequest},
	}
	for _, c := range refusals {
		if status, raw := f.both(t, c.name, c.method, c.path, c.body, c.headers...); status != c.status || !strings.Contains(raw, c.code) {
			t.Fatal(c.name, status, raw)
		}
	}

	// carol and dave (no grant) sign in on each path.
	var logged bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logged)
	carolR := f.relaySession(t, "front", oidcBody(f.token("carol", nonce), nonce), "203.0.113.9")
	if rows := f.audit(t); len(rows) != 1 || rows[0].Source != "203.0.113.9" || rows[0].Via != "relay:front" || rows[0].Method != "oidc" || rows[0].Principal != "acme:carol" {
		t.Fatalf("audit %+v", rows)
	}
	if !strings.Contains(logged.String(), " via relay:front)") || strings.Contains(logged.String(), carolR.Session) {
		t.Fatalf("log %q", logged.String())
	}
	carolS := f.session(t, oidcBody(f.token("carol", nonce), nonce))
	if rows := f.audit(t); len(rows) != 2 || rows[1].Via != "socket" {
		t.Fatalf("audit %+v", rows)
	}
	daveS := f.session(t, oidcBody(f.token("dave", nonce), nonce))
	daveR := f.relaySession(t, "front", oidcBody(f.token("dave", nonce), nonce), "203.0.113.9")

	other := strings.Repeat("0", 32)
	if other == f.benchID {
		other = strings.Repeat("1", 32)
	}
	granted := observeBody(`"operation":"now","key":"card","bench_id":"` + f.benchID + `"`)
	if status, raw := f.pair(t, "granted", granted, carolS.Session, carolR.Session); status != 200 || !strings.Contains(raw, f.benchID) {
		t.Fatal("granted", status, raw)
	}
	var notFound []string
	missing := observeBody(`"operation":"now","key":"card","bench_id":"` + other + `"`)
	// dave's grants do not cover card; the other two benches do not exist.
	for _, c := range []struct {
		body              string
		onSocket, onRelay string
	}{
		{granted, daveS.Session, daveR.Session},
		{missing, daveS.Session, daveR.Session},
		{missing, carolS.Session, carolR.Session},
		{observeBody(`"operation":"now","key":"nope","bench_id":"` + f.benchID + `"`), carolS.Session, carolR.Session},
	} {
		status, raw := f.pair(t, "not found", c.body, c.onSocket, c.onRelay)
		if status != 404 {
			t.Fatal("not found", status, raw)
		}
		notFound = append(notFound, raw)
	}
	for _, raw := range notFound {
		if raw != notFound[0] || !strings.Contains(raw, webproto.CodeNotFound) {
			t.Fatal("not_found replies differ", notFound)
		}
	}
	if created, _ := f.scopes.log(); len(created) != 0 {
		t.Fatal("a scope opened", created)
	}

	// Signed out through the front, the session is gone there.
	if status, raw := f.relayCall(t, "DELETE", "/v2/web/sessions", "", webproto.HeaderSession, carolR.Session); status != 200 {
		t.Fatal("relay sign-out", status, string(raw))
	}
	if status, raw := f.relayCall(t, "POST", "/v2/web/observe", granted, webproto.HeaderSession, carolR.Session); status != 403 {
		t.Fatal("after sign-out", status, string(raw))
	}
}

// Ruling R9: a session is usable only through the path that opened it.
// Through any other (the socket, another front, the front through the
// socket) its handle is unknown: observing gets the dead-session refusal and
// signing out the unknown-session reply, byte for byte, and neither ends it.
func TestSessionBoundToOpener(t *testing.T) {
	f := newFixture(t)
	f.frozen.Store(time.Now().UnixNano())
	granted := observeBody(`"operation":"now","key":"card","bench_id":"` + f.benchID + `"`)
	dead := strings.Repeat("h", 43)
	_, deadObserve := f.relayCall(t, "POST", "/v2/web/observe", granted, webproto.HeaderSession, dead)
	_, deadSignOut := f.relayCall(t, "DELETE", "/v2/web/sessions", "", webproto.HeaderSession, dead)
	fromA := f.relaySession(t, "front-a", oidcBody(f.token("carol", nonce), nonce), "203.0.113.9")
	fromSocket := f.session(t, oidcBody(f.token("carol", nonce), nonce))
	type path struct {
		name string
		call func(method, path, body, handle string) (int, []byte)
	}
	viaRelay := func(name string) path {
		return path{"relay:" + name, func(method, p, body, handle string) (int, []byte) {
			return f.relayAs(t, name, method, p, body, webproto.HeaderSession, handle)
		}}
	}
	socket := path{"socket", func(method, p, body, handle string) (int, []byte) {
		return f.call(t, relay, method, p, body, webproto.HeaderSession, handle)
	}}
	for _, c := range []struct {
		handle string
		others []path
		own    path
	}{
		{fromA.Session, []path{socket, viaRelay("front-b"), viaRelay("front-a-")}, viaRelay("front-a")},
		{fromSocket.Session, []path{viaRelay("front-a"), viaRelay("socket")}, socket},
	} {
		for _, p := range c.others {
			if status, raw := p.call("POST", "/v2/web/observe", granted, c.handle); status != 403 || !bytes.Equal(raw, deadObserve) {
				t.Fatal("observed through", p.name, status, string(raw))
			}
			if status, raw := p.call("DELETE", "/v2/web/sessions", "", c.handle); status != 404 || !bytes.Equal(raw, deadSignOut) {
				t.Fatal("signed out through", p.name, status, string(raw))
			}
		}
		if status, raw := c.own.call("POST", "/v2/web/observe", granted, c.handle); status != 200 {
			t.Fatal("through its opener", c.own.name, status, string(raw))
		}
	}
	// Renewing through another path opens a new session instead.
	status, raw := f.relayAs(t, "front-b", "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, "203.0.113.9", webproto.HeaderSession, fromA.Session)
	if got, err := webproto.ParseSessionReply(raw); status != 200 || err != nil || got.(*webproto.Session).Session == fromA.Session {
		t.Fatal("renewed through another front", status, string(raw), err)
	}
}

// With web off and web_relay on (NoSocketRelay), no uid gets past the socket
// routes while a workspace front is still served: ServeRelay has no uid check.
func TestServeRelayWithoutSocketRelay(t *testing.T) {
	f := newFixture(t)
	f.h.noSocket = true
	if status, raw := f.call(t, relay, "POST", "/v2/web/config", ""); status != 403 {
		t.Fatal("socket", status, string(raw))
	}
	status, raw := f.relayCall(t, "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, "203.0.113.9")
	if got, err := webproto.ParseSessionReply(raw); status != 200 || err != nil || got.(*webproto.Session).Principal != "acme:carol" {
		t.Fatal("relay", status, string(raw), err)
	}
}

// Ruling R10: each path has its own sign-in limits. Ten failures a front
// relays from one source block that source for that front only; the socket
// and another front still sign it in.
func TestRelaySourceLimitsPerOpener(t *testing.T) {
	f := newFixture(t)
	const from = "198.51.100.4"
	for i := range 10 {
		if status, _ := f.relayCall(t, "POST", "/v2/web/sessions", keyBody(strings.Repeat("A", 43)), webproto.HeaderSource, from); status != 401 {
			t.Fatal("failure", i, status)
		}
	}
	if status, raw := f.relayCall(t, "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, from); status != 503 {
		t.Fatal("blocked source on the front", status, string(raw))
	}
	if status := f.signInFrom(t, from, oidcBody(f.token("carol", nonce), nonce)); status != 200 {
		t.Fatal("the socket blocked by a front", status)
	}
	if status, _ := f.relayAs(t, "other", "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, from); status != 200 {
		t.Fatal("another front blocked", status)
	}
}

// Ruling R10: more than MaxRelayFailures failed sign-ins from one front in a
// window refuse that front's sign-ins (503) for remotelimit.BlockFor,
// whatever sources it reports; the socket and other fronts are unaffected.
func TestRelayFailureCap(t *testing.T) {
	f := newFixture(t)
	fail := func(i int) {
		t.Helper()
		source := "198.51.100." + strconv.Itoa(1+i/5) // five per source: no source block
		if status, _ := f.relayCall(t, "POST", "/v2/web/sessions", keyBody(strings.Repeat("A", 43)), webproto.HeaderSource, source); status != 401 {
			t.Fatal("failure", i, status)
		}
	}
	for i := range MaxRelayFailures {
		fail(i)
	}
	good := func(via string) int {
		t.Helper()
		if via == "socket" {
			return f.signInFrom(t, "203.0.113.50", oidcBody(f.token("carol", nonce), nonce))
		}
		status, _ := f.relayAs(t, via, "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, "203.0.113.50")
		return status
	}
	if status := good("front"); status != 200 {
		t.Fatal("blocked at", MaxRelayFailures, status)
	}
	fail(MaxRelayFailures)
	if status := good("front"); status != 503 {
		t.Fatal("front not blocked after", MaxRelayFailures+1, status)
	}
	if good("socket") != 200 || good("other") != 200 {
		t.Fatal("a front's cap blocked another path")
	}
	f.skew.Store(int64(remotelimit.BlockFor))
	if status := good("front"); status != 200 {
		t.Fatal("after the block", status)
	}
}

// The per-opener tables are bounded; making room never drops the socket's.
func TestOpenerTablesBounded(t *testing.T) {
	f := newFixture(t)
	const from = "198.51.100.9"
	for range remotelimit.MaxFailures {
		f.signInFrom(t, from, keyBody(strings.Repeat("A", 43)))
	}
	for i := range 2 * maxOpeners {
		f.relayAs(t, "front-"+strconv.Itoa(i), "POST", "/v2/web/sessions", keyBody(strings.Repeat("A", 43)), webproto.HeaderSource, from)
	}
	f.h.limits.mu.Lock()
	n := len(f.h.limits.by)
	f.h.limits.mu.Unlock()
	if n > maxOpeners {
		t.Fatal("tables", n)
	}
	if status := f.signInFrom(t, from, oidcBody(f.token("carol", nonce), nonce)); status != 503 {
		t.Fatal("the socket's table was dropped", status)
	}
}

// A workspace front signs in with the issuer only: a key code it relays is
// refused before it is redeemed, with the reply an unusable code gets, so the
// code still signs in on the socket afterwards.
func TestRelayKeyLoginRefusedUnspent(t *testing.T) {
	f := newFixture(t)
	_, unusable := f.relayCall(t, "POST", "/v2/web/sessions", keyBody(strings.Repeat("A", 43)), webproto.HeaderSource, "203.0.113.9")
	code, err := f.h.sessions.MintKeyCode("bob", nil)
	if err != nil {
		t.Fatal(err)
	}
	status, raw := f.relayCall(t, "POST", "/v2/web/sessions", keyBody(code), webproto.HeaderSource, "203.0.113.9")
	if status != 401 || !bytes.Equal(raw, unusable) {
		t.Fatal("relay key sign-in", status, string(raw))
	}
	if rows := f.audit(t); len(rows) != 0 {
		t.Fatalf("audit %+v", rows)
	}
	if s := f.session(t, keyBody(code)); s.Principal != "bob" {
		t.Fatal("code spent by the front", s.Principal)
	}
}
