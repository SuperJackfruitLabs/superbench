package webserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// observer is a fake benchd's observation route: benches maps the keys the
// viewer's grants cover to their bench IDs; refuse answers every bench read
// of a key with a refusal code instead (forbidden, not_found, stale_snapshot).
type observer struct {
	mu      sync.Mutex
	benches map[string]string
	refuse  map[string]string
	broken  bool // replies off the contract
	dead    bool // benchd no longer has the session: every call is forbidden
	// pageSize > 0 splits the inventory into pages of that many items.
	pageSize int
	seen     []webproto.Observation
}

func snapshotFor(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (o *observer) serve(w http.ResponseWriter, raw []byte, principal string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	req, err := webproto.ParseObservation(raw)
	write := func(status int, v any) {
		out, err := webproto.EncodeObservation(req, status, v)
		if err != nil {
			panic(err)
		}
		w.WriteHeader(status)
		w.Write(out)
	}
	refuse := func(code string) { write(webproto.ObservationStatus(code), webproto.Refuse(req.Operation, code)) }
	if err != nil {
		refuse(webproto.CodeInvalidRequest)
		return
	}
	o.seen = append(o.seen, req)
	if principal == "" || o.dead {
		refuse(webproto.CodeForbidden)
		return
	}
	if o.broken {
		w.WriteHeader(200)
		w.Write([]byte(`{"version":"superbench.observation.v1","operation":"now","ok":true}`))
		return
	}
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	ok := func(snapshot string, result any) {
		write(200, webproto.Success(req.Operation, snapshot, now, now.Add(time.Minute), result))
	}
	if req.Operation == webproto.OpInventory {
		items := []webproto.InventoryItem{}
		for key, id := range o.benches {
			items = append(items, webproto.InventoryItem{Key: key, BenchID: id, Kind: "workspace", Phase: "ready", Availability: "unleased",
				MemberNames: []string{"api"}, History: "retained", Host: webproto.HostRef{ID: "host-1", Label: "bench-host-01"}})
		}
		slices.SortFunc(items, func(a, b webproto.InventoryItem) int { return strings.Compare(a.Key, b.Key) })
		snap := snapshotFor(principal, "inventory")
		if o.pageSize == 0 {
			ok(snap, &webproto.InventoryResult{Items: items, Complete: true})
			return
		}
		start := 0
		if req.Cursor != "" {
			if req.Snapshot != snap {
				refuse(webproto.CodeStaleSnapshot)
				return
			}
			start, _ = strconv.Atoi(strings.TrimPrefix(req.Cursor, "p"))
		}
		end := min(start+o.pageSize, len(items))
		page := &webproto.InventoryResult{Items: items[start:end], Complete: end == len(items)}
		if !page.Complete {
			page.NextCursor = "p" + strconv.Itoa(end)
		}
		ok(snap, page)
		return
	}
	if req.Operation == webproto.OpHost {
		refuse(webproto.CodeNotFound) // no host grant: benchd's not_found
		return
	}
	if code := o.refuse[req.Key]; code != "" {
		refuse(code)
		return
	}
	if o.benches[req.Key] != req.BenchID {
		refuse(webproto.CodeNotFound)
		return
	}
	snap := snapshotFor(principal, req.Key, req.BenchID)
	unknown := webproto.TimeObservation{}
	switch req.Operation {
	case webproto.OpNow:
		ok(snap, &webproto.NowResult{Key: req.Key, BenchID: req.BenchID, Phase: "ready", Availability: "unleased",
			HeldSince: unknown, LastWrite: unknown, NeedsPerson: []webproto.Need{}})
	case webproto.OpTimeline:
		ok(snap, &webproto.TimelineResult{Key: req.Key, BenchID: req.BenchID, Coverage: "retained", Items: []webproto.TimelineItem{}, Complete: true})
	case webproto.OpDiff:
		files := []webproto.DiffFile{}
		ok(snap, &webproto.DiffResult{Key: req.Key, BenchID: req.BenchID, Member: req.Member, Compare: webproto.CompareWorktreeBase, Files: &files, Complete: true})
	default:
		refuse(webproto.CodeContentUnavailable)
	}
}

func (o *observer) last() webproto.Observation {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.seen[len(o.seen)-1]
}

func (o *observer) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.seen)
}

const indexPage = "<!doctype html><title>SuperBench</title><script type=\"module\" src=\"/assets/index-AbCd12_-.js\"></script>"

// pageRig is a signed-in viewer ("ada") on a host whose benchd serves o.
func pageRig(t *testing.T, o *observer) (*rig, *tab) {
	t.Helper()
	r := newRig(t)
	r.b.observe = o.serve
	r.s.static = fstest.MapFS{"index.html": {Data: []byte(indexPage)}}
	b := r.tab()
	if resp, _ := r.signInOIDC(t, b, "/"); resp.StatusCode != 302 {
		t.Fatalf("sign-in: %d", resp.StatusCode)
	}
	return r, b
}

const benchB1 = "0123456789abcdef0123456789abcdef"

// TestLapsedGrantShowsNoAccess (Review Focus 3): once the viewer's grant
// is removed at benchd, the next page and the next data call are the
// no-access page (404), never stale data.
func TestLapsedGrantShowsNoAccess(t *testing.T) {
	o := &observer{benches: map[string]string{"b1": benchB1}}
	_, b := pageRig(t, o)
	if resp, body := b.do("GET", "/k/b1/changes", ""); resp.StatusCode != 200 || body != indexPage {
		t.Fatalf("granted page: %d %q", resp.StatusCode, body)
	}
	if resp, body := b.do("GET", "/api/k/b1/now", ""); resp.StatusCode != 200 || !strings.Contains(body, `"operation":"now"`) {
		t.Fatalf("granted now: %d %s", resp.StatusCode, body)
	}
	if resp, _ := b.do("GET", "/k/b1", ""); resp.StatusCode != 302 || resp.Header.Get("Location") != "/k/b1/changes" {
		t.Fatalf("bench root: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	o.mu.Lock()
	delete(o.benches, "b1")
	o.mu.Unlock()
	for _, page := range []string{"/k/b1/changes", "/k/b1/files/src/a.go", "/k/b1/logs/" + benchB1, "/k/b1"} {
		if resp, body := b.do("GET", page, ""); resp.StatusCode != 404 || body != indexPage {
			t.Fatalf("lapsed %s: %d %q", page, resp.StatusCode, body)
		}
	}
	for _, call := range []string{"/api/k/b1/now", "/api/k/b1/changes?compare=worktree_base&snapshot=" + strings.Repeat("a", 64)} {
		if resp, body := b.do("GET", call, ""); resp.StatusCode != 404 || strings.TrimSpace(body) != `{"error":"not_found","principal":"ada"}` {
			t.Fatalf("lapsed %s: %d %s", call, resp.StatusCode, body)
		}
	}
}

// TestNoAccessSameForMissingAndForbidden: a bench that does not exist, one
// outside the grants (benchd's not_found) and a malformed key give the same
// status and bytes, for pages and for data calls. benchd's forbidden is a
// dead session, not a bench: TestForbiddenMeansSignIn.
func TestNoAccessSameForMissingAndForbidden(t *testing.T) {
	o := &observer{benches: map[string]string{"b1": benchB1, "b2": strings.Repeat("2", 32), "b3": strings.Repeat("3", 32)},
		refuse: map[string]string{"b2": webproto.CodeForbidden, "b3": webproto.CodeNotFound}}
	_, b := pageRig(t, o)
	compare := func(what string, targets []string) {
		t.Helper()
		var first string
		for i, target := range targets {
			resp, body := b.do("GET", target, "")
			got := resp.Status + "\n" + resp.Header.Get("Content-Type") + "\n" + body
			if resp.StatusCode != 404 {
				t.Fatalf("%s %s: %d %s", what, target, resp.StatusCode, body)
			}
			if i == 0 {
				first = got
			} else if got != first {
				t.Fatalf("%s: %s differs:\n%q\n%q", what, target, got, first)
			}
		}
	}
	compare("pages", []string{"/k/missing/changes", "/k/gone/timeline", "/k/-bad/changes", "/k/" + strings.Repeat("x", 81) + "/files"})
	compare("api", []string{"/api/k/missing/now", "/api/k/b3/now", "/api/k/-bad/now",
		"/api/k/b3/timeline", "/api/k/missing/tree?member=api&path=&snapshot=" + strings.Repeat("a", 64)})
}

// TestAPIRelaysOneObservation: each route sends exactly its observation,
// with the bench ID resolved from the viewer's own inventory; bad
// parameters never reach benchd; only GET is served.
func TestAPIRelaysOneObservation(t *testing.T) {
	o := &observer{benches: map[string]string{"b1": benchB1}}
	_, b := pageRig(t, o)
	snap := strings.Repeat("a", 64)
	cp := strings.Repeat("c", 64)
	for _, tc := range []struct {
		target string
		want   webproto.Observation
	}{
		{"/api/benches", webproto.Observation{Operation: "inventory"}},
		{"/api/benches?cursor=c1&snapshot=" + snap, webproto.Observation{Operation: "inventory", Cursor: "c1", Snapshot: snap}},
		{"/api/host", webproto.Observation{Operation: "host"}},
		{"/api/k/b1/now", webproto.Observation{Operation: "now", Key: "b1", BenchID: benchB1}},
		{"/api/k/b1/changes?compare=worktree_base&snapshot=" + snap, webproto.Observation{Operation: "diff", Key: "b1", BenchID: benchB1, Snapshot: snap, Compare: "worktree_base"}},
		{"/api/k/b1/changes?compare=checkpoint_base&checkpoint=" + cp + "&cursor=n2&snapshot=" + snap,
			webproto.Observation{Operation: "diff", Key: "b1", BenchID: benchB1, Snapshot: snap, Compare: "checkpoint_base", BaseCheckpoint: cp, Cursor: "n2"}},
		{"/api/k/b1/diff?member=api&path=src%2Fa.go&compare=worktree_base&snapshot=" + snap,
			webproto.Observation{Operation: "diff", Key: "b1", BenchID: benchB1, Snapshot: snap, Compare: "worktree_base", Member: "api", Path: "src/a.go"}},
		{"/api/k/b1/tree?member=api&path=&snapshot=" + snap, webproto.Observation{Operation: "tree", Key: "b1", BenchID: benchB1, Snapshot: snap, Member: "api"}},
		{"/api/k/b1/tree?member=api&path=src&cursor=n3&snapshot=" + snap, webproto.Observation{Operation: "tree", Key: "b1", BenchID: benchB1, Snapshot: snap, Member: "api", Path: "src", Cursor: "n3"}},
		{"/api/k/b1/file?member=api&path=src%2Fa.go&offset=65536&snapshot=" + snap,
			webproto.Observation{Operation: "file", Key: "b1", BenchID: benchB1, Snapshot: snap, Member: "api", Path: "src/a.go", Offset: 65536, Length: 65536}},
		{"/api/k/b1/timeline", webproto.Observation{Operation: "timeline", Key: "b1", BenchID: benchB1}},
		{"/api/k/b1/timeline?before=n4&snapshot=" + snap, webproto.Observation{Operation: "timeline", Key: "b1", BenchID: benchB1, Cursor: "n4", Snapshot: snap}},
		{"/api/k/b1/logs", webproto.Observation{Operation: "timeline", Key: "b1", BenchID: benchB1}},
		{"/api/k/b1/logs/" + benchB1 + "?offset=10&snapshot=" + snap,
			webproto.Observation{Operation: "log", Key: "b1", BenchID: benchB1, Snapshot: snap, RunID: benchB1, Offset: 10, Length: 65536}},
	} {
		b.do("GET", tc.target, "")
		if got := o.last(); got != tc.want {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.target, got, tc.want)
		}
	}
	// The host route is the viewer's: not_found for one without a host grant.
	if resp, body := b.do("GET", "/api/host", ""); resp.StatusCode != 404 || !strings.Contains(body, `"principal":"ada"`) {
		t.Fatalf("host: %d %s", resp.StatusCode, body)
	}
	if resp, body := b.do("GET", "/api/me", ""); resp.StatusCode != 200 || strings.TrimSpace(body) != `{"principal":"ada"}` {
		t.Fatalf("me: %d %s", resp.StatusCode, body)
	}
	before := o.count()
	for _, bad := range []string{
		"/api/k/b1/tree?member=api&path=",            // no snapshot
		"/api/k/b1/diff?member=api&snapshot=" + snap, // diff needs a path
		"/api/k/b1/file?member=api&path=../x&snapshot=" + snap,
		"/api/k/b1/file?member=api&path=a&offset=-1&snapshot=" + snap,
		"/api/k/b1/changes?compare=sideways&snapshot=" + snap,
		"/api/benches?cursor=c1", // a cursor needs its snapshot
	} {
		if resp, body := b.do("GET", bad, ""); resp.StatusCode != 400 || strings.TrimSpace(body) != `{"error":"invalid_request"}` {
			t.Errorf("%s: %d %s", bad, resp.StatusCode, body)
		}
	}
	// Each bad call may resolve the key (one inventory), never the read itself.
	o.mu.Lock()
	for _, seen := range o.seen[before:] {
		if seen.Operation != "inventory" {
			t.Errorf("a bad call reached benchd: %+v", seen)
		}
	}
	o.mu.Unlock()
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		if resp, _ := b.do(m, "/api/k/b1/now", ""); resp.StatusCode != 405 || resp.Header.Get("Allow") != "GET" {
			t.Errorf("%s: %d", m, resp.StatusCode)
		}
	}
	for _, unknown := range []string{"/api/k/b1/nowhere", "/api/k/b1/now/" + benchB1, "/api/nothing", "/k/b1/elsewhere"} {
		if resp, _ := b.do("GET", unknown, ""); resp.StatusCode != 404 {
			t.Errorf("%s: %d", unknown, resp.StatusCode)
		}
	}
}

// TestAPIRefusalsAndBrokenReplies: other refusals pass through as benchd
// sent them; a reply off the contract never reaches the page.
func TestAPIRefusalsAndBrokenReplies(t *testing.T) {
	o := &observer{benches: map[string]string{"b1": benchB1}, refuse: map[string]string{}}
	_, b := pageRig(t, o)
	o.mu.Lock()
	o.refuse["b1"] = webproto.CodeStaleSnapshot
	o.mu.Unlock()
	resp, body := b.do("GET", "/api/k/b1/now", "")
	var refused webproto.Refused
	if resp.StatusCode != 409 || json.Unmarshal([]byte(body), &refused) != nil || refused.Error.Code != "stale_snapshot" {
		t.Fatalf("stale: %d %s", resp.StatusCode, body)
	}
	o.mu.Lock()
	delete(o.refuse, "b1")
	o.broken = true
	o.mu.Unlock()
	// The inventory itself is off the contract now: unavailable, not 404.
	if resp, body := b.do("GET", "/api/k/b1/now", ""); resp.StatusCode != 502 || strings.TrimSpace(body) != `{"error":"unavailable"}` {
		t.Fatalf("broken: %d %s", resp.StatusCode, body)
	}
	if resp, _ := b.do("GET", "/k/b1/changes", ""); resp.StatusCode != 502 {
		t.Fatalf("broken page: %d", resp.StatusCode)
	}
}

// TestHashedFontsServed: the page's woff fallbacks are assets too.
func TestHashedFontsServed(t *testing.T) {
	for name, ok := range map[string]bool{
		"assets/atkinson-hyperlegible-next-latin-400-normal-AbCd12_-.woff": true,
		"assets/geist-latin-wght-normal-AbCd12_-.woff2":                    true,
		"assets/index-AbCd12_-.js.map":                                     false,
		"assets/index.html":                                                false,
	} {
		if hashedAsset.MatchString(name) != ok {
			t.Errorf("%s: %v", name, !ok)
		}
	}
}

// TestForbiddenMeansSignIn (ruling R9): benchd's forbidden means the session
// is not live there. The page goes to sign-in, the data call gets its reauth
// reply, the cookie is cleared and the handle no longer admits anything.
func TestForbiddenMeansSignIn(t *testing.T) {
	for _, tc := range []struct {
		target, status, where string
		refuseRead            bool
	}{
		{"/api/k/b1/now", "401", `{"reauth":"/signin?return=%2Fk%2Fb1"}`, true},  // the read is forbidden
		{"/api/k/b1/now", "401", `{"reauth":"/signin?return=%2Fk%2Fb1"}`, false}, // the key's inventory is
		{"/api/benches", "401", `{"reauth":"/signin?return=%2F"}`, false},
		{"/k/b1/changes", "302", "/signin?return=%2Fk%2Fb1%2Fchanges", false},
	} {
		o := &observer{benches: map[string]string{"b1": benchB1}, refuse: map[string]string{}}
		_, b := pageRig(t, o)
		stale := *b.jar["__Host-sb_session"]
		o.mu.Lock()
		if tc.refuseRead {
			o.refuse["b1"] = webproto.CodeForbidden
		} else {
			o.dead = true
		}
		o.mu.Unlock()
		resp, body := b.do("GET", tc.target, "")
		got := strings.TrimSpace(body)
		if resp.StatusCode == 302 {
			got = resp.Header.Get("Location")
		}
		if strconv.Itoa(resp.StatusCode) != tc.status || got != tc.where {
			t.Fatalf("%s: %d %q", tc.target, resp.StatusCode, got)
		}
		if line := setCookieLine(resp, "__Host-sb_session"); !strings.Contains(line, "Max-Age=0") {
			t.Fatalf("%s: cookie not cleared: %q", tc.target, line)
		}
		// The old handle, sent again, is a stranger now: no call reaches benchd.
		b.jar["__Host-sb_session"] = &stale
		before := o.count()
		if resp, _ := b.do("GET", "/api/me", ""); resp.StatusCode != 401 {
			t.Fatalf("%s: old handle still admitted: %d", tc.target, resp.StatusCode)
		}
		if o.count() != before {
			t.Fatalf("%s: a forgotten session reached benchd", tc.target)
		}
	}
}

// TestResolvePagesTheInventory: a key on a later page resolves with each
// page's cursor and snapshot carried; past 20 pages the key is not found.
func TestResolvePagesTheInventory(t *testing.T) {
	benches := map[string]string{}
	for i := range 25 {
		benches[fmt.Sprintf("k%02d", i)] = fmt.Sprintf("%032x", i+1)
	}
	o := &observer{benches: benches, pageSize: 2}
	_, b := pageRig(t, o)
	if resp, body := b.do("GET", "/api/k/k05/now", ""); resp.StatusCode != 200 {
		t.Fatalf("k05: %d %s", resp.StatusCode, body)
	}
	o.mu.Lock()
	var pages []webproto.Observation
	for _, seen := range o.seen {
		if seen.Operation == "inventory" {
			pages = append(pages, seen)
		}
	}
	o.mu.Unlock()
	snap := snapshotFor("ada", "inventory")
	want := []webproto.Observation{{Operation: "inventory"}, {Operation: "inventory", Cursor: "p2", Snapshot: snap}, {Operation: "inventory", Cursor: "p4", Snapshot: snap}}
	if !slices.Equal(pages, want) {
		t.Fatalf("pages %+v", pages)
	}

	// One bench a page: k20 is on page 21, past the cap.
	o.mu.Lock()
	o.pageSize, o.seen = 1, nil
	o.mu.Unlock()
	if resp, body := b.do("GET", "/api/k/k19/now", ""); resp.StatusCode != 200 {
		t.Fatalf("k19 (page 20): %d %s", resp.StatusCode, body)
	}
	o.mu.Lock()
	o.seen = nil
	o.mu.Unlock()
	if resp, body := b.do("GET", "/api/k/k20/now", ""); resp.StatusCode != 404 || !strings.Contains(body, `"not_found"`) {
		t.Fatalf("k20 (page 21): %d %s", resp.StatusCode, body)
	}
	if n := o.count(); n != maxInventoryPages {
		t.Fatalf("%d inventory pages read, want %d", n, maxInventoryPages)
	}
}

// The stream handler's accessor: the cookie's viewer and a key's bench ID,
// from Outer, which gets each request behind the security headers.
func TestViewerAccessor(t *testing.T) {
	r, b := pageRig(t, &observer{benches: map[string]string{"b1": benchB1}})
	var id string
	r.s.Outer = func(routes http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if v, ok := r.s.ViewerOf(q); ok && v.Principal == "ada" {
				id, _ = r.s.Resolve(q.Context(), v, "b1")
			}
			routes.ServeHTTP(w, q)
		})
	}
	b.h = r.s.Handler()
	if resp, _ := b.do("GET", "/healthz", ""); id != benchB1 || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("accessor: %q %v", id, resp.Header)
	}
}
