package webfront_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webfront"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// reply is what a viewer can tell two answers apart by.
type reply struct {
	status        int
	location      string
	contentType   string
	body          string
	cacheControl  string
	contentLength string
}

func (s *site) reply(t *testing.T, path string) reply {
	t.Helper()
	resp, body := s.get(t, path)
	return reply{resp.StatusCode, resp.Header.Get("Location"), resp.Header.Get("Content-Type"), body, resp.Header.Get("Cache-Control"), resp.Header.Get("Content-Length")}
}

// merged is GET /api/benches decoded.
func (s *site) merged(t *testing.T) (rows []string, unreachable []string, raw webfront.Merged) {
	t.Helper()
	resp, body := s.get(t, "/api/benches")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("/api/benches: %d %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	for _, r := range raw.Benches {
		var item webproto.InventoryItem
		if err := json.Unmarshal(r.Bench, &item); err != nil {
			t.Fatal(err)
		}
		if item.Host.ID != "host-"+r.Host || item.BenchID != benchID(r.Host, item.Key) {
			t.Fatalf("row %s carries %+v", r.Host, item)
		}
		rows = append(rows, r.Host+"/"+item.Key)
	}
	return rows, raw.Unreachable, raw
}

// TestUnreachableHostDegrades (Review Focus 3): a host that cannot be
// read is listed unreachable and the others are shown, within one
// timeout however many hosts are down; every kind of failure counts.
func TestUnreachableHostDegrades(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1", "a2"}, "b": {"b1"}, "c": {"c1"}})
	if rows, down, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1", "a/a2", "b/b1", "c/c1"}) || len(down) != 0 {
		t.Fatalf("all up: %v %v", rows, down)
	}
	// Two hosts that each take a whole timeout: the list costs one.
	const timeout = 400 * time.Millisecond
	s.door.set(func(h *hosts) { h.slow["b"], h.slow["c"] = timeout, timeout })
	start := time.Now()
	rows, down, _ := s.merged(t)
	if took := time.Since(start); took >= 2*timeout {
		t.Fatalf("two unreachable hosts took %v: more than one timeout", took)
	}
	if !slices.Equal(rows, []string{"a/a1", "a/a2"}) || !slices.Equal(down, []string{"b", "c"}) {
		t.Fatalf("b and c down: %v %v", rows, down)
	}
	// A bench page on a reachable host still works.
	if resp, body := s.get(t, "/api/h/a/k/a1/now"); resp.StatusCode != 200 {
		t.Fatalf("a1 while b and c are down: %d %s", resp.StatusCode, body)
	}
	s.door.set(func(h *hosts) { h.slow = map[string]time.Duration{} })
	// Each failure of one host shows that host unreachable, the others as
	// they are: door errors, a host refusing the session, a reply off the
	// contract.
	for _, tc := range []struct {
		name string
		fail func()
		fix  func()
	}{
		{"unreachable", func() { s.door.setDown("b", errUnreachable) }, func() { s.door.setDown("b", nil) }},
		{"host key", func() { s.door.setDown("b", fmt.Errorf("%w: SHA256:x", webdoor.ErrHostKey)) }, func() { s.door.setDown("b", nil) }},
		{"unknown to the door", func() { s.door.setDown("b", webdoor.ErrUnknownHost) }, func() { s.door.setDown("b", nil) }},
		{"off the contract", func() { s.door.set(func(h *hosts) { h.broken["b"] = true }) }, func() { s.door.set(func(h *hosts) { h.broken["b"] = false }) }},
	} {
		tc.fail()
		if rows, down, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1", "a/a2", "c/c1"}) || !slices.Equal(down, []string{"b"}) {
			t.Fatalf("%s: %v %v", tc.name, rows, down)
		}
		tc.fix()
	}
	// A host refusing to open the viewer's session (ErrHostRefused): host
	// c, not opened yet in this browser, now knows the issuer by another name.
	s2 := newSite(t)
	s2.signIn(t)
	s2.grant(map[string][]string{"a": {"a1"}, "c": {"c1"}})
	s2.door.fakeDoor.mu.Lock()
	s2.door.issuers["c"] = "other"
	s2.door.fakeDoor.mu.Unlock()
	if rows, down, _ := s2.merged(t); !slices.Equal(rows, []string{"a/a1"}) || !slices.Equal(down, []string{"c"}) {
		t.Fatalf("refused session: %v %v", rows, down)
	}
	// It stays refused for this token, page load after page load, with no
	// sign-in: the host answered, so another try would change nothing.
	for range 2 {
		if rows, down, _ := s2.merged(t); !slices.Equal(rows, []string{"a/a1"}) || !slices.Equal(down, []string{"c"}) {
			t.Fatalf("refused session again: %v %v", rows, down)
		}
		if got := s2.reply(t, "/k/c1"); got.status != 404 {
			t.Fatalf("search with c refusing: %+v", got)
		}
	}
	if n := strings.Count(s2.logs.String(), "bench-web: host c: refused the session"); n != 1 {
		t.Fatalf("logged %d times: %q", n, s2.logs.String())
	}
	// A host that refuses at sign-in is refused the same way.
	s3 := newSite(t)
	s3.door.fakeDoor.mu.Lock()
	s3.door.issuers["a"] = "other"
	s3.door.fakeDoor.mu.Unlock()
	s3.signIn(t)
	s3.grant(map[string][]string{"a": {"a1"}, "b": {"b1"}})
	for range 3 {
		if rows, down, _ := s3.merged(t); !slices.Equal(rows, []string{"b/b1"}) || !slices.Equal(down, []string{"a"}) {
			t.Fatalf("a refused at sign-in: %v %v", rows, down)
		}
	}
	// The next token is tried there normally.
	s3.door.fakeDoor.mu.Lock()
	s3.door.issuers["a"] = "accounts"
	s3.door.fakeDoor.mu.Unlock()
	s3.signIn(t)
	if rows, down, _ := s3.merged(t); !slices.Equal(rows, []string{"a/a1", "b/b1"}) || len(down) != 0 {
		t.Fatalf("a with the next token: %v %v", rows, down)
	}
	s3.noSecrets(t)
	s.noSecrets(t)
	s2.noSecrets(t)
}

// TestKeySearchNoLeak (Review Focus 4): /k/<key> goes to the first host,
// in config order, where the viewer sees key; otherwise the reply is the
// same bytes whether the key is on no host or only outside the viewer's
// grants, and whichever hosts are unreachable.
func TestKeySearchNoLeak(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1", "xsecret"}, "b": {"shared"}, "c": {"c1", "shared"}})
	for path, want := range map[string]string{
		"/k/c1":                        "/h/c/k/c1",
		"/k/shared":                    "/h/b/k/shared",
		"/k/shared/files/src/a%20b.go": "/h/b/k/shared/files/src/a%20b.go",
		"/k/a1/changes?compare=base":   "/h/a/k/a1/changes?compare=base",
	} {
		if got := s.reply(t, path); got.status != 302 || got.location != want {
			t.Fatalf("%s: %d %q, want %q", path, got.status, got.location, want)
		}
	}
	// The redirect's page is served on that host.
	if got := s.reply(t, "/h/b/k/shared"); got.status != 302 || got.location != "/h/b/k/shared/changes" {
		t.Fatalf("/h/b/k/shared: %+v", got)
	}
	missing := s.reply(t, "/k/nowhere")
	if missing.status != 404 || !strings.Contains(missing.body, "<!doctype html>") && !strings.Contains(missing.body, "<!DOCTYPE html>") {
		t.Fatalf("missing everywhere: %d %.80q", missing.status, missing.body)
	}
	same := func(what string, got reply) {
		t.Helper()
		if got != missing {
			t.Fatalf("%s: %+v differs from the missing key's reply", what, got)
		}
	}
	same("not granted anywhere", s.reply(t, "/k/xsecret"))
	same("not granted, a tab", s.reply(t, "/k/xsecret/changes"))
	before := s.door.calls.Load()
	same("malformed key", s.reply(t, "/k/-x"))
	if s.door.calls.Load() != before {
		t.Fatal("a malformed key was searched for")
	}
	// With host a unreachable (it holds xsecret), nothing changes either.
	s.door.setDown("a", errUnreachable)
	same("not granted, its host down", s.reply(t, "/k/xsecret"))
	same("missing, a host down", s.reply(t, "/k/nowhere"))
	if got := s.reply(t, "/k/shared"); got.location != "/h/b/k/shared" {
		t.Fatalf("shared with a down: %+v", got)
	}
	s.door.setDown("a", nil)
	// On a named host the bench page and the API are the same no-access
	// reply for both, as in plan 2.
	if a, b := s.reply(t, "/h/a/k/xsecret/changes"), s.reply(t, "/h/a/k/nowhere/changes"); a != b || a.status != 404 {
		t.Fatalf("host pages: %+v vs %+v", a, b)
	}
	if a, b := s.reply(t, "/api/h/a/k/xsecret/now"), s.reply(t, "/api/h/a/k/nowhere/now"); a != b || a.status != 404 || a.body != `{"error":"not_found","principal":"accounts:ada"}`+"\n" {
		t.Fatalf("host API: %+v vs %+v", a, b)
	}
	s.noSecrets(t)
}

// TestUnknownHostNoAccess (Review Focus 5): a host name not in the config
// is the no-access reply, page or API, and nothing goes to any host.
func TestUnknownHostNoAccess(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1"}})
	page, api := s.reply(t, "/h/a/k/nowhere/changes"), s.reply(t, "/api/h/a/k/nowhere/now")
	before := s.door.calls.Load()
	// %2E%2E is "..", decoded as every path is.
	for _, host := range []string{"zz", "A", "a.", "..", "%2E%2E", "a-", "c1", "acme", "team"} {
		for _, tab := range []string{"", "/changes", "/files/x", "/nonsense"} {
			if got := s.reply(t, "/h/"+host+"/k/a1"+tab); got != page {
				t.Fatalf("/h/%s/k/a1%s: %+v", host, tab, got)
			}
		}
		for _, read := range []string{"/k/a1/now", "/k/a1/changes", "/benches", "/host", "/me", "/nonsense"} {
			if got := s.reply(t, "/api/h/"+host+read); got != api {
				t.Fatalf("/api/h/%s%s: %+v", host, read, got)
			}
		}
	}
	if n := s.door.calls.Load(); n != before {
		t.Fatalf("%d calls to the door for unknown hosts", n-before)
	}
	// Without a host, a bench read is no access too (only /api/benches
	// and /api/me span hosts), and nothing is sent.
	for _, read := range []string{"/api/k/a1/now", "/api/host"} {
		if got := s.reply(t, read); got != api {
			t.Fatalf("%s: %+v", read, got)
		}
	}
	if n := s.door.calls.Load(); n != before {
		t.Fatalf("%d calls to the door for reads without a host", n-before)
	}
	// Paths are matched decoded: %61 is host a, and a%2Fb names host a
	// with a path that is not a page.
	if got := s.reply(t, "/h/%61/k/a1"); got.status != 302 || got.location != "/h/a/k/a1/changes" {
		t.Fatalf("/h/%%61/k/a1: %+v", got)
	}
	if got := s.reply(t, "/h/a%2Fb/k/a1"); got.status != 404 || got.body != "not found\n" {
		t.Fatalf("/h/a%%2Fb/k/a1: %+v", got)
	}
	if got := s.reply(t, "/api/h/a%2Fb/k/a1/now"); got.status != 404 || got.body != "not found\n" {
		t.Fatalf("/api/h/a%%2Fb/k/a1/now: %+v", got)
	}
	// Shapes that name no host are not found.
	for _, path := range []string{"/h/", "/h/a", "/h/a/", "/h//k/a1", "/h/a/x", "/api/h/a", "/api/h//benches"} {
		if resp, _ := s.get(t, path); resp.StatusCode != 404 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
}

// TestMergedInventory: /api/benches reads every page of every host and
// lists them in config order, then each host's order, each row naming
// its host; /api/h/<host>/benches is that host's reply as it came.
func TestMergedInventory(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"m1", "m2", "m3", "m4", "m5", "xhidden"}, "b": {"a0"}, "c": {}})
	s.door.set(func(h *hosts) { h.pageSize["a"] = 2 })
	rows, down, raw := s.merged(t)
	if !slices.Equal(rows, []string{"a/m1", "a/m2", "a/m3", "a/m4", "a/m5", "b/a0"}) || down == nil || len(down) != 0 {
		t.Fatalf("merged: %v %v", rows, down)
	}
	if s.door.count("a", "inventory") != 3 || s.door.count("b", "inventory") != 1 || s.door.count("c", "inventory") != 1 {
		t.Fatalf("pages read: a %d, b %d, c %d", s.door.count("a", "inventory"), s.door.count("b", "inventory"), s.door.count("c", "inventory"))
	}
	if !strings.HasSuffix(raw.ObservedAt, "Z") {
		t.Fatalf("observed_at %q", raw.ObservedAt)
	}
	// A bench is the host's own item, as it sent it.
	_, body := s.get(t, "/api/benches")
	var exact struct {
		Benches []struct {
			Host  string          `json:"host"`
			Bench json.RawMessage `json:"bench"`
		} `json:"benches"`
	}
	json.Unmarshal([]byte(body), &exact)
	if last := s.door.lastReply("b", "inventory"); !strings.Contains(string(last), string(exact.Benches[5].Bench)) {
		t.Fatalf("b's row %s is not b's item", exact.Benches[5].Bench)
	}
	// A host's inventory is read to the 20-page cap at most.
	s.grant(map[string][]string{"a": {}, "c": manyKeys(30)})
	s.door.set(func(h *hosts) { h.pageSize["c"] = 1; h.reads["c"] = nil })
	if rows, _, _ := s.merged(t); len(rows) != 21 || s.door.count("c", "inventory") != 20 {
		t.Fatalf("capped: %d rows, %d pages", len(rows), s.door.count("c", "inventory"))
	}
	// Per host, /api/h/<host>/benches is plan 2's /api/benches.
	resp, body := s.get(t, "/api/h/b/benches")
	if resp.StatusCode != 200 || body != string(s.door.lastReply("b", "inventory")) {
		t.Fatalf("/api/h/b/benches: %d %s", resp.StatusCode, body)
	}
	// Nothing visible anywhere is an empty list, not null.
	s.grant(map[string][]string{"a": {}, "b": {}, "c": {}})
	if _, body := s.get(t, "/api/benches"); !strings.HasPrefix(body, `{"benches":[],"unreachable":[]`) {
		t.Fatalf("empty: %s", body)
	}
}

func manyKeys(n int) []string {
	var keys []string
	for i := range n {
		keys = append(keys, fmt.Sprintf("k%02d", i))
	}
	return keys
}

// TestHostTotalsPerHost: host totals are each host's own answer, so a
// viewer sees them only for hosts that grant it host; without a host
// there are none.
func TestHostTotalsPerHost(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.door.set(func(h *hosts) { h.totals["b"] = true })
	resp, body := s.get(t, "/api/h/b/host")
	if resp.StatusCode != 200 || body != string(s.door.lastReply("b", "host")) || !strings.Contains(body, `"label":"bench host b"`) {
		t.Fatalf("b's totals: %d %s", resp.StatusCode, body)
	}
	for _, path := range []string{"/api/h/a/host", "/api/h/c/host"} {
		if resp, body := s.get(t, path); resp.StatusCode != 404 || body != `{"error":"not_found","principal":"accounts:ada"}`+"\n" {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
	if s.door.count("a", "host") != 1 || s.door.count("c", "host") != 1 {
		t.Fatal("the hosts were not asked")
	}
	if resp, _ := s.get(t, "/api/host"); resp.StatusCode != 404 || s.door.count("b", "host") != 1 {
		t.Fatalf("/api/host: %d", resp.StatusCode)
	}
}

// TestKeyLoginOffInWorkspace: key links stay per host; the front has no
// /key-login, and its sign-in page gives no hint of one, even from a
// private address.
func TestKeyLoginOffInWorkspace(t *testing.T) {
	s := newSite(t)
	for _, method := range []string{"GET", "POST", "HEAD"} {
		for _, path := range []string{"/key-login", "/key-login.js"} {
			if resp, body := s.do(t, method, path); resp.StatusCode != 404 || method != "HEAD" && body != "not found\n" {
				t.Fatalf("%s %s: %d %q", method, path, resp.StatusCode, body)
			}
		}
	}
	req, _ := http.NewRequest("GET", s.base+"/signin", nil)
	req.Header.Set("X-Forwarded-For", "10.0.0.5")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	page := string(raw)
	if resp.StatusCode != 200 || strings.Contains(page, "web-login") || strings.Contains(page, "key") || !strings.Contains(page, `href="/signin?issuer=accounts&amp;return=%2F"`) {
		t.Fatalf("sign-in page: %d %s", resp.StatusCode, page)
	}
}

// TestHostPages: /h/<host>/… is plan 2's page on that host.
func TestHostPages(t *testing.T) {
	s := newSite(t)
	// Signed out, a host's page and API come back to themselves.
	if got := s.reply(t, "/h/a/k/a1/changes"); got.status != 302 || got.location != "/signin?return=%2Fh%2Fa%2Fk%2Fa1%2Fchanges" {
		t.Fatalf("signed out page: %+v", got)
	}
	if got := s.reply(t, "/api/h/a/k/a1/now"); got.status != 401 || got.body != `{"reauth":"/signin?return=%2Fh%2Fa%2Fk%2Fa1"}`+"\n" {
		t.Fatalf("signed out API: %+v", got)
	}
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1"}, "c": {"c1"}})
	if got := s.reply(t, "/h/c/k/c1"); got.status != 302 || got.location != "/h/c/k/c1/changes" {
		t.Fatalf("/h/c/k/c1: %+v", got)
	}
	if got := s.reply(t, "/h/c/k/c1/changes"); got.status != 200 {
		t.Fatalf("/h/c/k/c1/changes: %+v", got)
	}
	resp, body := s.get(t, "/api/h/c/k/c1/now")
	if resp.StatusCode != 200 || body != string(s.door.lastReply("c", "now")) {
		t.Fatalf("/api/h/c/k/c1/now: %d %s", resp.StatusCode, body)
	}
	// c1 is on c only: a does not have it.
	if got := s.reply(t, "/api/h/a/k/c1/now"); got.status != 404 {
		t.Fatalf("c1 on a: %+v", got)
	}
	if resp, body := s.get(t, "/api/me"); resp.StatusCode != 200 || body != `{"principal":"accounts:ada"}`+"\n" {
		t.Fatalf("/api/me: %s", body)
	}
}

// TestSignInAgainAcrossHosts: a host that needs a token the front can no
// longer give sends the viewer to a quiet re-sign-in, from the merged list
// and from a key search, with the session kept.
func TestSignInAgainAcrossHosts(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1"}, "c": {"c1"}})
	s.merged(t) // opens every host with the token
	s.door.kill("c")
	if resp, body := s.get(t, "/api/benches"); resp.StatusCode != 401 || body != `{"reauth":"/signin?return=%2F"}`+"\n" || cookieOf(resp, "__Host-sb_session") != nil {
		t.Fatalf("merged list: %d %s", resp.StatusCode, body)
	}
	if got := s.reply(t, "/k/c1"); got.status != 302 || !strings.HasPrefix(got.location, "/signin?return=%2Fk%2Fc1") && !strings.HasPrefix(got.location, "https://accounts.example/authorize?") {
		t.Fatalf("search: %+v", got)
	}
	// The quiet re-sign-in renews the hosts; c opens again with the new token.
	s.signIn(t)
	if rows, down, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1", "c/c1"}) || len(down) != 0 {
		t.Fatalf("after the re-sign-in: %v %v", rows, down)
	}
}

// quiet does the quiet re-sign-in /signin starts, as the browser follows it.
func (s *site) quiet(t *testing.T, step string) {
	t.Helper()
	resp, body := s.get(t, "/signin?return=%2F")
	if resp.StatusCode != 302 {
		t.Fatalf("%s: /signin %d (not a quiet start): %.200s", step, resp.StatusCode, body)
	}
	to, _ := url.Parse(resp.Header.Get("Location"))
	login := cookieOf(resp, "__Host-sb_login")
	q := to.Query()
	code := randomText(16)
	s.iss.mu.Lock()
	s.iss.codes[code] = s.mint("ada", q.Get("nonce"), time.Hour)
	s.iss.mu.Unlock()
	if resp, body = s.do(t, "GET", "/callback?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), login); resp.StatusCode != 302 {
		t.Fatalf("%s: callback %d %s", step, resp.StatusCode, body)
	}
}

// TestOneHostSignInAgainKeepsTheList: hosts restarting one after another
// (their sessions gone) within the quiet re-sign-in's interval: the first
// starts a quiet re-sign-in; the next, while no other can start, is listed
// unreachable and the other hosts show as usual, never the sign-in page.
func TestOneHostSignInAgainKeepsTheList(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1"}, "b": {"b1"}, "c": {"c1"}})
	s.merged(t)
	s.door.kill("a")
	if resp, body := s.get(t, "/api/benches"); resp.StatusCode != 401 {
		t.Fatalf("a restarted: %d %s", resp.StatusCode, body)
	}
	s.quiet(t, "a restarted")
	if rows, down, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1", "b/b1", "c/c1"}) || len(down) != 0 {
		t.Fatalf("after the quiet re-sign-in: %v %v", rows, down)
	}
	s.door.kill("b")
	for range 2 {
		if rows, down, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1", "c/c1"}) || !slices.Equal(down, []string{"b"}) {
			t.Fatalf("b restarted: %v %v", rows, down)
		}
		if got := s.reply(t, "/k/c1"); got.status != 302 || got.location != "/h/c/k/c1" {
			t.Fatalf("search on c: %+v", got)
		}
		if got := s.reply(t, "/k/b1"); got.status != 404 {
			t.Fatalf("search for b's bench: %+v", got)
		}
	}
	// b's own pages still ask for a sign-in.
	if resp, body := s.get(t, "/api/h/b/benches"); resp.StatusCode != 401 {
		t.Fatalf("b's list: %d %s", resp.StatusCode, body)
	}
	if rows, _, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1", "c/c1"}) {
		t.Fatalf("list after b's page: %v", rows)
	}
}

// TestSpentTokenOnDownHost: a host that was down when the viewer's token
// went to it stays listed unreachable, with no sign-in, while it is down;
// once it answers, one quiet re-sign-in opens it.
func TestSpentTokenOnDownHost(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1"}, "c": {"c1"}})
	s.door.setDown("c", errUnreachable)
	for range 3 {
		if rows, down, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1"}) || !slices.Equal(down, []string{"c"}) {
			t.Fatalf("c down: %v %v", rows, down)
		}
		if got := s.reply(t, "/k/a1"); got.location != "/h/a/k/a1" {
			t.Fatalf("search with c down: %+v", got)
		}
	}
	if n := len(s.door.requests("POST", "/v2/web/sessions")); n != 3 { // a at sign-in, b, c once
		t.Fatalf("%d session requests", n)
	}
	s.door.setDown("c", nil)
	if resp, body := s.get(t, "/api/benches"); resp.StatusCode != 401 {
		t.Fatalf("c back: %d %s", resp.StatusCode, body)
	}
	s.signIn(t)
	if rows, down, _ := s.merged(t); !slices.Equal(rows, []string{"a/a1", "c/c1"}) || len(down) != 0 {
		t.Fatalf("after the re-sign-in: %v %v", rows, down)
	}
	seen := map[string]bool{}
	for _, r := range s.door.requests("POST", "/v2/web/sessions") {
		if seen[r.host+" "+r.token] {
			t.Fatalf("host %s got one token twice", r.host)
		}
		seen[r.host+" "+r.token] = true
	}
}

// TestHostLogQuiet: a host's unreachability is logged when it changes,
// not for every viewer and page load, and a request the viewer abandoned
// is not logged as the host's failure.
func TestHostLogQuiet(t *testing.T) {
	s := newSite(t)
	s.signIn(t)
	s.grant(map[string][]string{"a": {"a1"}, "b": {"b1"}})
	s.merged(t)
	s.door.setDown("b", errUnreachable)
	s.merged(t)
	s.merged(t)
	s.door.setDown("b", nil)
	s.merged(t)
	s.door.setDown("b", errUnreachable)
	s.merged(t)
	if n := strings.Count(s.logs.String(), "bench-web: host b: unreachable"); n != 2 {
		t.Fatalf("logged %d times: %q", n, s.logs.String())
	}
	// The viewer gives up while c takes its time: c is not logged.
	s.door.setDown("b", nil)
	s.merged(t)
	s.door.set(func(h *hosts) { h.slow["c"] = 5 * time.Second })
	req, _ := http.NewRequest("GET", s.base+"/api/benches", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.AddCookie(&http.Cookie{Name: "__Host-sb_session", Value: s.cookie})
	quick := &http.Client{Timeout: 200 * time.Millisecond}
	if resp, err := quick.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("the slow list answered in time")
	}
	time.Sleep(300 * time.Millisecond) // the server sees the viewer go
	if strings.Contains(s.logs.String(), "host c") {
		t.Fatalf("an abandoned request was logged: %q", s.logs.String())
	}
}

// TestProxyAlwaysOn: a workspace front takes the viewer's address from the
// proxy's X-Forwarded-For whatever its config says about public_url.
func TestProxyAlwaysOn(t *testing.T) {
	door, iss := newHosts(), newIssuer(t)
	cfg := workspaceConfig(iss)
	cfg.PublicURL = ""
	wc := cfg.Server()
	wc.Relay = webfront.NewSessions(cfg, door, time.Now)
	s := startSite(t, wc, door, door.mint, iss)
	req, _ := http.NewRequest("GET", s.base+"/signin?issuer=accounts", nil) // no X-Forwarded-For
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(s.logs.String(), "proxy mode: request has no usable X-Forwarded-For") {
		t.Fatalf("not in proxy mode: %q", s.logs.String())
	}
}

// gatedHosts holds every observation until open is closed, counting those
// held.
type gatedHosts struct {
	*hosts
	open chan struct{}
	mu   sync.Mutex
	held int
}

func (g *gatedHosts) Do(ctx context.Context, host string, r webproto.RelayRequest) (webproto.RelayReply, error) {
	if r.Path == "/v2/web/observe" {
		g.mu.Lock()
		g.held++
		g.mu.Unlock()
		<-g.open
	}
	return g.hosts.Do(ctx, host, r)
}

func (g *gatedHosts) holding() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.held
}

// steady waits for n observations held at the door, then checks no more
// arrive.
func (g *gatedHosts) steady(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); g.holding() < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d observations held, want %d", g.holding(), n)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if got := g.holding(); got != n {
		t.Fatalf("%d observations held, want %d", got, n)
	}
}

// gatedFront is a workspace's sessions over gated hosts a, b and c.
func gatedFront(t *testing.T) (*webfront.Sessions, *gatedHosts) {
	g := &gatedHosts{hosts: newHosts(), open: make(chan struct{})}
	g.set(func(h *hosts) {
		for _, name := range []string{"a", "b", "c"} {
			h.benches[name] = []bench{{key: name + "1", granted: true}}
		}
	})
	return webfront.NewSessions(workspace(), g, time.Now), g
}

// viewerOn signs one viewer in through s, its token minted by d.
func viewerOn(t *testing.T, s *webfront.Sessions, d *hosts) string {
	t.Helper()
	nonce := randomText(32)
	_, raw, err := s.SignIn(context.Background(), viewerSource, "", login("accounts", d.mint("ada", nonce, time.Hour), nonce))
	got, perr := webproto.ParseSessionReply(raw)
	sess, ok := got.(*webproto.Session)
	if err != nil || perr != nil || !ok {
		t.Fatalf("sign-in: %v %v", err, perr)
	}
	return sess.Session
}

// listsAll: each merged list of the viewers holds every host's bench.
func listsAll(t *testing.T, s *webfront.Sessions, viewers []string) {
	t.Helper()
	var wg sync.WaitGroup
	for _, h := range viewers {
		wg.Go(func() {
			raw, err := s.Benches(context.Background(), h)
			var m webfront.Merged
			if err != nil || json.Unmarshal(raw, &m) != nil || len(m.Benches) != 3 || len(m.Unreachable) != 0 {
				t.Errorf("list: %v %s", err, raw)
			}
		})
	}
	wg.Wait()
}

// TestMergedReadOncePerViewer: many lists at once for one viewer share one
// read of the hosts.
func TestMergedReadOncePerViewer(t *testing.T) {
	s, g := gatedFront(t)
	h := viewerOn(t, s, g.hosts)
	done := make(chan struct{})
	go func() { listsAll(t, s, slices.Repeat([]string{h}, 20)); close(done) }()
	g.steady(t, 3) // one read: a, b and c once
	close(g.open)
	<-done
}

// TestMergedReadsBounded: viewers' merged reads in flight across the front
// are at most 8; the others wait their turn.
func TestMergedReadsBounded(t *testing.T) {
	s, g := gatedFront(t)
	var viewers []string
	for range 10 {
		viewers = append(viewers, viewerOn(t, s, g.hosts))
	}
	done := make(chan struct{})
	go func() { listsAll(t, s, viewers); close(done) }()
	g.steady(t, 8*3)
	close(g.open)
	<-done
}
