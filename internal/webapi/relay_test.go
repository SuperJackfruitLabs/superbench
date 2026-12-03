package webapi

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// relayCall is call through ServeRelay, as the workspace front "front";
// headers are pairs, as for call.
func (f *fixture) relayCall(t *testing.T, method, path, body string, headers ...string) (int, []byte) {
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
	reply := f.h.ServeRelay(context.Background(), "front", req)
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

// Decision 4: a workspace front gets the reply the socket relay gets, byte
// for byte, for the same request: refusals (invalid request, invalid token,
// a dead session, no such session), a bench the viewer cannot see and one
// that does not exist (one not_found), and a granted observation. A session
// a front opened is the same session on the socket, its audit row carries the
// source the front reported, and its log line names the relay.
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
		{"observe dead session", "POST", "/v2/web/observe", `{"version":"` + webproto.ObservationVersion + `","operation":"now","key":"card","bench_id":"` + f.benchID + `"}`, dead, 403, webproto.CodeForbidden},
		{"observe bad body", "POST", "/v2/web/observe", "[]", dead, 400, webproto.CodeInvalidRequest},
	}
	for _, c := range refusals {
		if status, raw := f.both(t, c.name, c.method, c.path, c.body, c.headers...); status != c.status || !strings.Contains(raw, c.code) {
			t.Fatal(c.name, status, raw)
		}
	}

	// carol signs in through the front; bob, with no grant, on the socket.
	var logged bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logged)
	status, raw := f.relayCall(t, "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, "203.0.113.9")
	got, err := webproto.ParseSessionReply(raw)
	carol, ok := got.(*webproto.Session)
	if status != 200 || err != nil || !ok || carol.Principal != "acme:carol" {
		t.Fatal("relay sign-in", status, string(raw), err)
	}
	if rows := f.audit(t); len(rows) != 1 || rows[0].Source != "203.0.113.9" || rows[0].Method != "oidc" || rows[0].Principal != "acme:carol" {
		t.Fatalf("audit %+v", rows)
	}
	if !strings.Contains(logged.String(), " via relay:front)") || strings.Contains(logged.String(), carol.Session) {
		t.Fatalf("log %q", logged.String())
	}
	bob := f.keySession(t, "bob", nil)

	observe := func(fields string) string {
		return `{"version":"` + webproto.ObservationVersion + `",` + fields + `}`
	}
	other := strings.Repeat("0", 32)
	if other == f.benchID {
		other = strings.Repeat("1", 32)
	}
	granted := observe(`"operation":"now","key":"card","bench_id":"` + f.benchID + `"`)
	if status, raw := f.both(t, "granted", "POST", "/v2/web/observe", granted, webproto.HeaderSession, carol.Session); status != 200 || !strings.Contains(raw, f.benchID) {
		t.Fatal("granted", status, raw)
	}
	var notFound []string
	missing := observe(`"operation":"now","key":"card","bench_id":"` + other + `"`)
	// bob's grants do not cover card; the other two benches do not exist.
	for _, c := range []struct{ handle, body string }{
		{bob.Session, granted},
		{bob.Session, missing},
		{carol.Session, missing},
		{carol.Session, observe(`"operation":"now","key":"nope","bench_id":"` + f.benchID + `"`)},
	} {
		status, raw := f.both(t, "not found", "POST", "/v2/web/observe", c.body, webproto.HeaderSession, c.handle)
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

	// Signed out through the front, the session is gone on the socket too.
	if status, raw := f.relayCall(t, "DELETE", "/v2/web/sessions", "", webproto.HeaderSession, carol.Session); status != 200 {
		t.Fatal("relay sign-out", status, string(raw))
	}
	if status, raw := f.both(t, "after sign-out", "POST", "/v2/web/observe", granted, webproto.HeaderSession, carol.Session); status != 403 {
		t.Fatal("after sign-out", status, raw)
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

// The source a front reports is the source the sign-in limit counts: ten
// failures relayed from one source block it on the socket as well, and
// another source the same front reports is not affected.
func TestRelaySourceCountsForSignInLimit(t *testing.T) {
	f := newFixture(t)
	const from, other = "198.51.100.4", "198.51.100.5"
	for i := range 10 {
		if status, _ := f.relayCall(t, "POST", "/v2/web/sessions", keyBody(strings.Repeat("A", 43)), webproto.HeaderSource, from); status != 401 {
			t.Fatal("failure", i, status)
		}
	}
	if status := f.signInFrom(t, from, oidcBody(f.token("carol", nonce), nonce)); status != 503 {
		t.Fatal("blocked source on the socket", status)
	}
	if status, raw := f.relayCall(t, "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, from); status != 503 {
		t.Fatal("blocked source on the relay", status, string(raw))
	}
	if status, _ := f.relayCall(t, "POST", "/v2/web/sessions", oidcBody(f.token("carol", nonce), nonce), webproto.HeaderSource, other); status != 200 {
		t.Fatal("another source", status)
	}
}
