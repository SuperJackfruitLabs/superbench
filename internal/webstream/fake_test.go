package webstream_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webstream"
)

// host is a fake benchd's /v2/web/stream: one byte log per bench from
// offset 0, held long-polls woken by any change, refusals per session, and
// the counts the tests check.
type host struct {
	mu       sync.Mutex
	data     map[string][]byte
	refuse   map[string]string // session → refusal code for every call
	fail     map[string]error  // session → the relay's error for every call
	hang     map[string]bool   // session → every zero-wait call hangs until its context ends
	bare404  bool              // a host without the route
	skew     int64             // added to each reply's cursor, not its data
	watchers int
	gen      chan struct{} // closed and replaced on every change
	held     map[string]int
	maxHeld  map[string]int
	calls    []call
}

type call struct {
	session, bench string
	cursor         int64
	wait           int
	on             string // the host webserver.WithHost named
}

func newHost() *host {
	return &host{data: map[string][]byte{}, refuse: map[string]string{}, fail: map[string]error{}, hang: map[string]bool{}, gen: make(chan struct{}), held: map[string]int{}, maxHeld: map[string]int{}, watchers: 1}
}

// bumpLocked wakes every held call.
func (h *host) bumpLocked() { close(h.gen); h.gen = make(chan struct{}) }

func (h *host) write(bench string, p []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.data[bench] = append(h.data[bench], p...)
	h.bumpLocked()
}

// tick wakes every held call with nothing new.
func (h *host) tick() { h.mu.Lock(); defer h.mu.Unlock(); h.bumpLocked() }

func (h *host) set(f func(h *host)) { h.mu.Lock(); defer h.mu.Unlock(); f(h); h.bumpLocked() }

func (h *host) Do(ctx context.Context, method, path, session string, body []byte) (int, []byte, error) {
	req, err := webproto.ParseStreamRequest(body)
	if method != "POST" || path != "/v2/web/stream" || err != nil {
		panic("fake host: unexpected call " + method + " " + path + " " + string(body))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call{session, req.BenchID, req.Cursor, req.WaitMS, webserver.HostOf(ctx)})
	if req.WaitMS > 0 {
		h.held[req.BenchID]++
		h.maxHeld[req.BenchID] = max(h.maxHeld[req.BenchID], h.held[req.BenchID])
		defer func() { h.held[req.BenchID]-- }()
	}
	if req.WaitMS == 0 && h.hang[session] {
		h.mu.Unlock()
		<-ctx.Done()
		h.mu.Lock()
		return 0, nil, ctx.Err()
	}
	refusal := func() (int, []byte, error, bool) {
		if err := h.fail[session]; err != nil {
			return 0, nil, err, true
		}
		if h.bare404 {
			return 404, []byte("not found\n"), nil, true
		}
		if code := h.refuse[session]; code != "" {
			raw, status, err := webproto.EncodeStreamRefusal(code)
			return status, raw, err, true
		}
		return 0, nil, nil, false
	}
	if status, raw, err, done := refusal(); done {
		return status, raw, err
	}
	if req.WaitMS > 0 && int64(len(h.data[req.BenchID])) <= req.Cursor {
		gen := h.gen
		h.mu.Unlock()
		select {
		case <-gen:
		case <-ctx.Done():
			h.mu.Lock()
			return 0, nil, ctx.Err()
		}
		h.mu.Lock()
		if status, raw, err, done := refusal(); done {
			return status, raw, err
		}
	}
	all := h.data[req.BenchID]
	from := min(req.Cursor, int64(len(all)))
	to := min(from+webproto.MaxStreamData, int64(len(all)))
	principals := []string{}
	for i := range h.watchers {
		principals = append(principals, "p"+string(rune('a'+i)))
	}
	raw, err := webproto.EncodeStream(webproto.Stream{Cursor: to, Start: from, Data: all[from:to], Count: h.watchers, Principals: principals})
	if err == nil && h.skew != 0 {
		// Off the contract on purpose: the encoder would refuse it.
		raw = []byte(strings.Replace(string(raw), `"cursor":`+strconv.FormatInt(to, 10)+`,`, `"cursor":`+strconv.FormatInt(to+h.skew, 10)+`,`, 1))
	}
	return 200, raw, err
}

func (h *host) SignIn(context.Context, netip.Addr, string, []byte) (int, []byte, error) {
	panic("fake host: sign-in")
}

// checks counts session's wait_ms 0 calls.
func (h *host) checks(session string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if c.session == session && c.wait == 0 {
			n++
		}
	}
	return n
}

// polls are the sessions of the long-polls made so far, in order.
func (h *host) polls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, c := range h.calls {
		if c.wait > 0 {
			out = append(out, c.session)
		}
	}
	return out
}

// viewers stands in for webserver's accessor: the cookie "sid" is the
// session handle; keys map to bench IDs.
type viewers struct {
	mu      sync.Mutex
	benches map[string]string
	status  map[string]int // key → a Resolve status other than 200
}

func (v *viewers) ViewerOf(r *http.Request) (webserver.Viewer, bool) {
	c, err := r.Cookie("sid")
	if err != nil {
		return webserver.Viewer{}, false
	}
	return webserver.Viewer{Handle: c.Value, Principal: "p:" + c.Value}, true
}

func (v *viewers) Resolve(_ context.Context, _ webserver.Viewer, key string) (string, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if s, ok := v.status[key]; ok {
		return "", s
	}
	id, ok := v.benches[key]
	if !ok {
		return "", 404
	}
	return id, 200
}

// clock is the fake timer source the 10 s checks wait on.
type clock struct {
	mu     sync.Mutex
	now    time.Duration
	timers []timer
}

type timer struct {
	at, d time.Duration
	c     chan time.Time
}

func (c *clock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.timers = append(c.timers, timer{c.now + d, d, ch})
	return ch
}

// time is the clock's now: the epoch plus the time advanced.
func (c *clock) time() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Unix(0, 0).Add(c.now)
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now += d
	kept := c.timers[:0]
	for _, t := range c.timers {
		if t.at <= c.now {
			t.c <- time.Unix(0, int64(t.at))
		} else {
			kept = append(kept, t)
		}
	}
	c.timers = kept
}

// pending counts the timers waiting, but the streams' 20 s keep-alives.
func (c *clock) pending() int {
	return c.count(func(d time.Duration) bool { return d != 20*time.Second })
}

// keepAlives counts the keep-alive timers waiting.
func (c *clock) keepAlives() int {
	return c.count(func(d time.Duration) bool { return d == 20*time.Second })
}

func (c *clock) count(match func(time.Duration) bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if match(t.d) {
			n++
		}
	}
	return n
}

// rig is the handler on a real HTTP server, the fake host and viewers.
type rig struct {
	h   *host
	v   *viewers
	clk *clock
	s   *webstream.Streams
	srv *httptest.Server
}

const benchA = "0123456789abcdef0123456789abcdef"

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigOn(t, false)
}

// front is a workspace front over the fake host, with hosts h1 and h2.
type front struct{ *host }

func (front) Known(name string) bool                               { return name == "h1" || name == "h2" }
func (front) Find(context.Context, string, string) (string, error) { return "", nil }
func (front) Benches(context.Context, string) ([]byte, error)      { return nil, nil }

// newRigOn is newRig, in workspace mode when workspace is set.
func newRigOn(t *testing.T, workspace bool) *rig {
	t.Helper()
	r := &rig{h: newHost(), v: &viewers{benches: map[string]string{"a": benchA}, status: map[string]int{}}, clk: &clock{}}
	var relay webserver.Relayer = r.h
	if workspace {
		relay = front{r.h}
	}
	r.s = webstream.New(relay, r.v, r.clk.time, r.clk.after)
	r.srv = httptest.NewServer(r.s.Front(http.NotFoundHandler()))
	t.Cleanup(func() {
		r.s.Close()
		r.srv.Close()
	})
	return r
}

type event struct{ name, data string }

// viewer is one EventSource: its events in order, closed at EOF.
type viewer struct {
	t      *testing.T
	events chan event
	cancel context.CancelFunc
}

func (r *rig) open(t *testing.T, sid, key string) *viewer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	path := "/api/k/" + key + "/stream"
	if strings.HasPrefix(key, "/") { // a whole path
		path = key
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", r.srv.URL+path, nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: "sid", Value: sid})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("open: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	v := &viewer{t: t, events: make(chan event, 4096), cancel: cancel}
	t.Cleanup(cancel)
	go func() {
		defer resp.Body.Close()
		defer close(v.events)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
		var e event
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if e.name != "" {
					v.events <- e
				}
				e = event{}
			case strings.HasPrefix(line, "event: "):
				e.name = line[len("event: "):]
			case strings.HasPrefix(line, "data: "):
				e.data = line[len("data: "):]
			case line == "retry: 3000":
			case line == ": keep-alive":
				e.name = "keep-alive"
			default:
				panic("unexpected SSE line " + line)
			}
		}
	}()
	return v
}

// next is the viewer's next event, or a failure after 5 s.
func (v *viewer) next() event {
	v.t.Helper()
	select {
	case e, ok := <-v.events:
		if !ok {
			v.t.Fatal("stream closed")
		}
		return e
	case <-time.After(5 * time.Second):
		v.t.Fatal("no event within 5 s")
	}
	return event{}
}

// expect is the next event, which must be named name.
func (v *viewer) expect(name string) event {
	v.t.Helper()
	e := v.next()
	if e.name != name {
		v.t.Fatalf("got event %s %s, want %s", e.name, e.data, name)
	}
	return e
}

// ended checks the viewer's next event is end with reason, then EOF.
func (v *viewer) ended(reason string) {
	v.t.Helper()
	for {
		e := v.next()
		if e.name == "end" {
			if e.data != `{"reason":"`+reason+`"}` {
				v.t.Fatalf("end %s, want %s", e.data, reason)
			}
			break
		}
	}
	select {
	case e, ok := <-v.events:
		if ok {
			v.t.Fatalf("event after end: %+v", e)
		}
	case <-time.After(5 * time.Second):
		v.t.Fatal("stream not closed after end")
	}
}

// quiet checks the viewer's stream closes with no end event and no output:
// the browser then connects again by itself.
func (v *viewer) quiet() {
	v.t.Helper()
	for {
		select {
		case e, ok := <-v.events:
			if !ok {
				return
			}
			if e.name == "end" || e.name == "out" {
				v.t.Fatalf("event %s %s before a quiet close", e.name, e.data)
			}
		case <-time.After(5 * time.Second):
			v.t.Fatal("stream not closed")
		}
	}
}

// read collects out bytes until it has n, skipping state events.
func (v *viewer) read(n int) []byte {
	v.t.Helper()
	var got []byte
	for len(got) < n {
		e := v.next()
		switch e.name {
		case "state":
		case "out":
			raw, err := base64.StdEncoding.DecodeString(e.data)
			if err != nil {
				v.t.Fatal(err)
			}
			got = append(got, raw...)
		default:
			v.t.Fatalf("event %s %s while reading", e.name, e.data)
		}
	}
	return got
}

type stateEvent struct {
	Live, Gap bool
	Watchers  struct {
		Count      int
		Principals []string
	}
}

func parseState(t *testing.T, e event) stateEvent {
	t.Helper()
	var s stateEvent
	if err := json.Unmarshal([]byte(e.data), &s); err != nil {
		t.Fatal(e.data, err)
	}
	return s
}

// eventually waits up to 5 s for cond.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(time.Millisecond)
	}
}
