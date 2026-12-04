package webfront_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webfront"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

// The routing tests drive bench-web in workspace mode over HTTP: a real
// webserver whose relay is the front's Sessions, a fake issuer's token
// endpoint, and the fake hosts of sessions_test.go answering observations
// with contract replies.

// TestMain trusts httptest's TLS certificate (the same for every httptest
// server) through SSL_CERT_FILE, so bench-web's token client, which uses
// the system roots, reaches the fake issuer. SSL_CERT_FILE is read where
// Go reads system roots from files (Linux and the other Unix systems but
// macOS); elsewhere the sign-in tests skip.
func TestMain(m *testing.M) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	dir, err := os.MkdirTemp("", "webfront")
	if err != nil {
		panic(err)
	}
	pemFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(pemFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		panic(err)
	}
	srv.Close()
	os.Setenv("SSL_CERT_FILE", pemFile)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func needFileRoots(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		t.Skip("SSL_CERT_FILE is not read on " + runtime.GOOS)
	}
}

// bench is one bench on a fake host; granted says whether the viewer's
// grants there cover it (the host's inventory lists only those).
type bench struct {
	key     string
	granted bool
}

// hosts wraps the fake door: after the door has checked the host session,
// each host answers observations from its benches.
type hosts struct {
	*fakeDoor
	mu       sync.Mutex
	benches  map[string][]bench           // host → its benches, in key order
	totals   map[string]bool              // host → the viewer holds its host grant
	broken   map[string]bool              // host → replies off the contract
	slow     map[string]time.Duration     // host → answers unreachable after this
	pageSize map[string]int               // host → inventory page size (0: one page)
	reads    map[string]map[string]int    // host → operation → observations answered
	calls    atomic.Int32                 // every call to the door
	last     map[string]map[string][]byte // host → operation → the last reply body
}

func newHosts() *hosts {
	return &hosts{fakeDoor: newDoor(time.Now), benches: map[string][]bench{}, totals: map[string]bool{}, broken: map[string]bool{},
		slow: map[string]time.Duration{}, pageSize: map[string]int{}, reads: map[string]map[string]int{}, last: map[string]map[string][]byte{}}
}

func benchID(host, key string) string {
	sum := sha256.Sum256([]byte(host + "\x00" + key))
	return hex.EncodeToString(sum[:16])
}

func snapshot(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (h *hosts) Do(ctx context.Context, host string, r webproto.RelayRequest) (webproto.RelayReply, error) {
	h.calls.Add(1)
	h.mu.Lock()
	slow, isSlow := h.slow[host]
	h.mu.Unlock()
	if isSlow {
		select {
		case <-time.After(slow):
		case <-ctx.Done():
		}
		return webproto.RelayReply{}, errUnreachable
	}
	reply, err := h.fakeDoor.Do(ctx, host, r)
	if err != nil || r.Path != "/v2/web/observe" || reply.Status != 200 {
		return reply, err
	}
	return h.observe(host, r.Body), nil
}

func (h *hosts) observe(host string, raw []byte) webproto.RelayReply {
	h.mu.Lock()
	defer h.mu.Unlock()
	req, err := webproto.ParseObservation(raw)
	write := func(status int, v any) webproto.RelayReply {
		out, err := webproto.EncodeObservation(req, status, v)
		if err != nil {
			panic(err)
		}
		if h.last[host] == nil {
			h.last[host] = map[string][]byte{}
		}
		h.last[host][req.Operation] = out
		return webproto.RelayReply{Status: status, Body: out}
	}
	refuse := func(code string) webproto.RelayReply {
		return write(webproto.ObservationStatus(code), webproto.Refuse(req.Operation, code))
	}
	if err != nil {
		return refuse(webproto.CodeInvalidRequest)
	}
	if h.reads[host] == nil {
		h.reads[host] = map[string]int{}
	}
	h.reads[host][req.Operation]++
	if h.broken[host] {
		return webproto.RelayReply{Status: 200, Body: []byte(`{"version":"superbench.observation.v1","operation":"inventory","ok":true}`)}
	}
	now := time.Now()
	ok := func(snapshot string, result any) webproto.RelayReply {
		return write(200, webproto.Success(req.Operation, snapshot, now, now.Add(time.Minute), result))
	}
	ref := webproto.HostRef{ID: "host-" + host, Label: "bench host " + host}
	var visible []webproto.InventoryItem
	for _, b := range h.benches[host] {
		if b.granted {
			visible = append(visible, webproto.InventoryItem{Key: b.key, BenchID: benchID(host, b.key), Kind: "workspace", Phase: "ready",
				Availability: "unleased", MemberNames: []string{"api"}, History: "retained", Host: ref})
		}
	}
	snap := snapshot(host, "inventory")
	switch req.Operation {
	case webproto.OpInventory:
		size := h.pageSize[host]
		if size == 0 {
			return ok(snap, &webproto.InventoryResult{Items: append([]webproto.InventoryItem{}, visible...), Complete: true})
		}
		start := 0
		if req.Cursor != "" {
			if req.Snapshot != snap {
				return refuse(webproto.CodeStaleSnapshot)
			}
			start, _ = strconv.Atoi(strings.TrimPrefix(req.Cursor, "p"))
		}
		end := min(start+size, len(visible))
		page := &webproto.InventoryResult{Items: append([]webproto.InventoryItem{}, visible[start:end]...), Complete: end == len(visible)}
		if !page.Complete {
			page.NextCursor = "p" + strconv.Itoa(end)
		}
		return ok(snap, page)
	case webproto.OpHost:
		if !h.totals[host] {
			return refuse(webproto.CodeNotFound)
		}
		return ok(snap, &webproto.HostResult{Host: ref, Benches: uint64(len(h.benches[host])), BenchesHeld: 0})
	case webproto.OpNow:
		if !slices.ContainsFunc(visible, func(i webproto.InventoryItem) bool { return i.Key == req.Key && i.BenchID == req.BenchID }) {
			return refuse(webproto.CodeNotFound)
		}
		unknown := webproto.TimeObservation{}
		return ok(snapshot(host, req.Key), &webproto.NowResult{Key: req.Key, BenchID: req.BenchID, Phase: "ready", Availability: "unleased",
			HeldSince: unknown, LastWrite: unknown, NeedsPerson: []webproto.Need{}})
	}
	return refuse(webproto.CodeContentUnavailable)
}

func (h *hosts) set(f func(h *hosts)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *hosts) count(host, op string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads[host][op]
}

func (h *hosts) lastReply(host, op string) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last[host][op]
}

// issuer is the fake issuer's token endpoint: each code is one ID token.
type issuer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	codes map[string]string
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	i := &issuer{codes: map[string]string{}}
	i.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		i.mu.Lock()
		tok, ok := i.codes[r.PostForm.Get("code")]
		delete(i.codes, r.PostForm.Get("code"))
		i.mu.Unlock()
		if r.URL.Path != "/token" || !ok {
			http.Error(w, "invalid_grant", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id_token":%q,"token_type":"Bearer"}`, tok)
	}))
	t.Cleanup(i.srv.Close)
	return i
}

func (i *issuer) config() webfront.Issuer {
	return webfront.Issuer{Name: "accounts", Issuer: "https://accounts.example", ClientID: "front",
		AuthorizationEndpoint: "https://accounts.example/authorize", TokenEndpoint: i.srv.URL + "/token"}
}

// site is a workspace front serving over HTTP, with one browser.
type site struct {
	base   string
	door   *hosts
	mint   func(sub, nonce string, life time.Duration) string
	iss    *issuer
	cookie string // __Host-sb_session
	logs   *logBuffer
}

// workspaceConfig is the front's config for hosts a, b and c (c knows the
// issuer as "acme"), listening on a free loopback port.
func workspaceConfig(iss *issuer) webfront.Config {
	c := workspace()
	c.PublicURL, c.Listen, c.Issuer = "https://bench.example.com", netip.MustParseAddrPort("127.0.0.1:0"), iss.config()
	return c
}

// newSite serves a front for workspaceConfig over the fake door, as
// cmd/bench-web serves Config.Server() (its door swapped for the fake).
func newSite(t *testing.T) *site {
	t.Helper()
	door := newHosts()
	iss := newIssuer(t)
	cfg := workspaceConfig(iss)
	wc := cfg.Server()
	wc.Relay = webfront.NewSessions(cfg, door, time.Now)
	return startSite(t, wc, door, door.mint, iss)
}

func startSite(t *testing.T, wc webserver.Config, door *hosts, mint func(string, string, time.Duration) string, iss *issuer) *site {
	t.Helper()
	srv, err := webserver.New(wc)
	if err != nil {
		t.Fatal(err)
	}
	logs := logsFor(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return &site{base: "http://" + srv.Addr().String(), door: door, mint: mint, iss: iss, logs: logs}
}

// logBuffer is the log of one test: every front the test starts writes
// to it (log's output is process-wide).
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

var testLogs sync.Map // *testing.T → *logBuffer

// logsFor is t's log, which log writes to until t ends.
func logsFor(t *testing.T) *logBuffer {
	if l, ok := testLogs.Load(t); ok {
		return l.(*logBuffer)
	}
	l := &logBuffer{}
	testLogs.Store(t, l)
	log.SetOutput(l)
	t.Cleanup(func() {
		log.SetOutput(os.Stderr)
		testLogs.Delete(t)
	})
	return l
}

var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// do sends one request from the viewer's address (the proxy's
// X-Forwarded-For) with the session cookie and any extra cookies.
func (s *site) do(t *testing.T, method, path string, cookies ...*http.Cookie) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, s.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	if s.cookie != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-sb_session", Value: s.cookie})
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (s *site) get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()
	return s.do(t, "GET", path)
}

func cookieOf(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// signIn signs the viewer ("ada") in with the issuer through /signin and
// /callback, as a browser does.
func (s *site) signIn(t *testing.T) {
	t.Helper()
	needFileRoots(t)
	resp, _ := s.get(t, "/signin?issuer=accounts")
	to, err := url.Parse(resp.Header.Get("Location"))
	login := cookieOf(resp, "__Host-sb_login")
	if resp.StatusCode != 302 || err != nil || login == nil {
		t.Fatalf("start: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	q := to.Query()
	code := randomText(16)
	s.iss.mu.Lock()
	s.iss.codes[code] = s.mint("ada", q.Get("nonce"), time.Hour)
	s.iss.mu.Unlock()
	resp, body := s.do(t, "GET", "/callback?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), login)
	session := cookieOf(resp, "__Host-sb_session")
	if resp.StatusCode != 302 || session == nil {
		t.Fatalf("callback: %d %s", resp.StatusCode, body)
	}
	s.cookie = session.Value
}

// grant sets each host's benches; a key starting with "x" is on the host
// but outside the viewer's grants.
func (s *site) grant(benches map[string][]string) {
	s.door.set(func(h *hosts) {
		for host, keys := range benches {
			h.benches[host] = nil
			for _, k := range keys {
				h.benches[host] = append(h.benches[host], bench{key: k, granted: !strings.HasPrefix(k, "x")})
			}
		}
	})
}

// noSecrets: no session handle or ID token reached the log.
func (s *site) noSecrets(t *testing.T) {
	t.Helper()
	logs := s.logs.String()
	if s.cookie != "" && strings.Contains(logs, s.cookie) {
		t.Fatal("the front's handle was logged")
	}
	d := s.door.fakeDoor
	d.mu.Lock()
	defer d.mu.Unlock()
	for tok := range d.tokens {
		if strings.Contains(logs, tok) {
			t.Fatal("an ID token was logged")
		}
	}
	for _, live := range d.sessions {
		for h := range live {
			if strings.Contains(logs, h) {
				t.Fatal("a host handle was logged")
			}
		}
	}
}
