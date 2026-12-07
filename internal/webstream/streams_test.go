package webstream_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

// opened waits until n viewers of bench a are fanned out to.
func (r *rig) opened(t *testing.T, n int) {
	t.Helper()
	eventually(t, fmt.Sprint(n, " viewers"), func() bool { return r.s.Watching("", benchA) == n })
}

// held waits until the poller's long-poll of bench a is held.
func (r *rig) held(t *testing.T) {
	t.Helper()
	eventually(t, "a held long-poll", func() bool { r.h.mu.Lock(); defer r.h.mu.Unlock(); return r.h.held[benchA] == 1 })
}

// Three viewers of one bench share one upstream long-poll at a time, and
// each sees every byte once.
func TestOnePollerPerBench(t *testing.T) {
	r := newRig(t)
	var vs []*viewer
	for i, sid := range []string{"s1", "s2", "s3"} {
		v := r.open(t, sid, "a")
		v.expect("state")
		r.opened(t, i+1)
		vs = append(vs, v)
	}
	for _, text := range []string{"hello", " world", "!"} {
		r.h.write(benchA, []byte(text))
		for _, v := range vs {
			if got := v.read(len(text)); string(got) != text {
				t.Fatalf("got %q, want %q", got, text)
			}
		}
	}
	r.h.mu.Lock()
	most := r.h.maxHeld[benchA]
	r.h.mu.Unlock()
	if most != 1 {
		t.Fatalf("%d long-polls of one bench at once", most)
	}
	for _, sid := range []string{"s1", "s2", "s3"} {
		if n := r.h.checks(sid); n != 1 {
			t.Fatalf("%s: %d own calls at connect, want 1", sid, n)
		}
	}
	if polls := r.h.polls(); len(polls) < 3 || slices.ContainsFunc(polls, func(s string) bool { return s != "s1" }) {
		t.Fatalf("long-polls %v: want the first viewer's session only", polls)
	}
}

// Output arrives in out events of at most 32 KiB raw each, in order.
func TestEventsSplitAt32KiB(t *testing.T) {
	r := newRig(t)
	v := r.open(t, "s1", "a")
	v.expect("state")
	r.opened(t, 1)
	data := make([]byte, 100<<10+7)
	for i := range data {
		data[i] = byte(i * 7)
	}
	r.h.write(benchA, data)
	var got []byte
	var sizes []int
	for len(got) < len(data) {
		raw, err := base64.StdEncoding.DecodeString(v.expect("out").data)
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(raw))
		got = append(got, raw...)
	}
	if !bytes.Equal(got, data) || !slices.Equal(sizes, []int{32 << 10, 32 << 10, 32 << 10, 4<<10 + 7}) {
		t.Fatalf("sizes %v, equal %v", sizes, bytes.Equal(got, data))
	}
}

// A state event is sent first and then only when live, gap or the watchers
// change; an identical reply sends nothing.
func TestStateOnChangeOnly(t *testing.T) {
	r := newRig(t)
	v := r.open(t, "s1", "a")
	first := parseState(t, v.expect("state"))
	if first.Live || first.Gap || first.Watchers.Count != 1 || !slices.Equal(first.Watchers.Principals, []string{"pa"}) {
		t.Fatalf("first state %+v", first)
	}
	r.opened(t, 1)
	quiet := func() {
		t.Helper()
		r.held(t)
		n := len(r.h.polls())
		r.h.tick()
		eventually(t, "the next long-poll", func() bool { return len(r.h.polls()) > n })
		r.h.write(benchA, []byte("x"))
		if got := v.expect("out"); got.data != base64.StdEncoding.EncodeToString([]byte("x")) {
			t.Fatalf("out %q", got.data)
		}
	}
	quiet()
	r.held(t) // the fake answers a change only to a held call
	r.h.set(func(h *host) { h.watchers = 2 })
	if s := parseState(t, v.expect("state")); s.Watchers.Count != 2 || !slices.Equal(s.Watchers.Principals, []string{"pa", "pb"}) {
		t.Fatalf("changed state %+v", s)
	}
	quiet()
}

// Each viewer makes its own call at connect and one every 10 s after.
func TestViewerCheckedAtConnectAndEvery10s(t *testing.T) {
	r := newRig(t)
	v := r.open(t, "s1", "a")
	v.expect("state")
	r.opened(t, 1)
	if n := r.h.checks("s1"); n != 1 {
		t.Fatalf("%d calls at connect", n)
	}
	for want := 2; want <= 4; want++ {
		eventually(t, "the check's timer", func() bool { return r.clk.pending() == 1 })
		r.clk.advance(9 * time.Second)
		if n := r.h.checks("s1"); n != want-1 {
			t.Fatalf("checked after 9 s: %d", n)
		}
		r.clk.advance(time.Second)
		eventually(t, fmt.Sprint("check ", want), func() bool { return r.h.checks("s1") == want })
	}
}

// Review Focus 3: a viewer whose grant went is ended (revoked) at its next
// check, within 10 s; the other viewers of the bench keep streaming.
func TestRevokeEndsOnlyThatViewer(t *testing.T) {
	r := newRig(t)
	a := r.open(t, "s1", "a") // the poller's session
	a.expect("state")
	r.opened(t, 1)
	b, c := r.open(t, "s2", "a"), r.open(t, "s3", "a")
	b.expect("state")
	c.expect("state")
	r.opened(t, 3)
	eventually(t, "three checks waiting", func() bool { return r.clk.pending() == 3 })
	r.h.set(func(h *host) { h.refuse["s2"] = webproto.CodeNotFound })
	r.clk.advance(10 * time.Second)
	b.ended("revoked")
	r.opened(t, 2)
	r.h.write(benchA, []byte("after"))
	for _, v := range []*viewer{a, c} {
		if got := v.read(5); string(got) != "after" {
			t.Fatalf("got %q", got)
		}
	}
}

// When the poller's session is refused, that viewer is ended and the
// poller carries on with another viewer's session.
func TestPollerSwitchesSessionWhenRefused(t *testing.T) {
	r := newRig(t)
	a := r.open(t, "s1", "a")
	a.expect("state")
	r.opened(t, 1)
	b := r.open(t, "s2", "a")
	b.expect("state")
	r.opened(t, 2)
	r.held(t)
	r.h.set(func(h *host) { h.refuse["s1"] = webproto.CodeNotFound })
	a.ended("revoked")
	r.h.write(benchA, []byte("data"))
	if got := b.read(4); string(got) != "data" {
		t.Fatalf("got %q", got)
	}
	polls := r.h.polls()
	if i := slices.Index(polls, "s2"); i < 0 || slices.Contains(polls[i:], "s1") {
		t.Fatalf("long-polls %v", polls)
	}
	// A key that now names another bench: that bench is gone.
	r.v.mu.Lock()
	r.v.benches["a"] = "ffffffffffffffffffffffffffffffff"
	r.v.mu.Unlock()
	r.h.set(func(h *host) { h.refuse["s2"] = webproto.CodeNotFound })
	b.ended("bench_gone")
}

// At most 8 benches stream per host; a viewer of a ninth is ended busy,
// while another viewer of a streamed bench is not.
func TestNinthBenchBusy(t *testing.T) {
	r := newRig(t)
	for i := range 9 {
		r.v.benches[fmt.Sprint("k", i)] = fmt.Sprintf("%032x", i+1)
	}
	var vs []*viewer
	for i := range 8 {
		v := r.open(t, fmt.Sprint("s", i), fmt.Sprint("k", i))
		v.expect("state")
		vs = append(vs, v)
	}
	eventually(t, "8 pollers", func() bool { return r.s.Pollers() == 8 })
	r.open(t, "s8", "k8").ended("busy")
	r.open(t, "s9", "k0").expect("state")
	eventually(t, "a second viewer", func() bool { return r.s.Watching("", fmt.Sprintf("%032x", 1)) == 2 })
	vs[7].cancel()
	eventually(t, "7 pollers", func() bool { return r.s.Pollers() == 7 })
	r.open(t, "s8", "k8").expect("state")
}

// A host without the stream route answers a bare 404: unavailable, at
// connect and mid-stream.
func TestHost404IsUnavailable(t *testing.T) {
	r := newRig(t)
	v := r.open(t, "s1", "a")
	v.expect("state")
	r.opened(t, 1)
	r.held(t)
	r.h.set(func(h *host) { h.bare404 = true })
	v.ended("unavailable")
	r.open(t, "s2", "a").ended("unavailable")
	if r.s.Pollers() != 0 {
		t.Fatal("a poller outlived its viewers")
	}
}

// Review Focus 1: a viewer that stops reading is dropped and its
// connection closed; the poller and the other viewer carry on.
func TestSlowViewerDropped(t *testing.T) {
	r := newRig(t)
	conn, err := net.Dial("tcp", r.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/k/a/stream HTTP/1.1\r\nHost: bench\r\nCookie: sid=slow\r\n\r\n")
	r.opened(t, 1)
	fast := r.open(t, "fast", "a")
	fast.expect("state")
	r.opened(t, 2)
	chunk := bytes.Repeat([]byte("z"), webproto.MaxStreamData)
	for i := 0; r.s.Watching("", benchA) == 2; i++ {
		if i == 400 {
			t.Fatal("a viewer that never reads was never dropped")
		}
		r.h.write(benchA, chunk)
		fast.read(len(chunk))
	}
	if n := r.s.Watching("", benchA); n != 1 {
		t.Fatalf("%d viewers after the drop", n)
	}
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	_, err = io.Copy(io.Discard, conn)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("the dropped viewer's connection stayed open")
	}
	r.h.write(benchA, []byte("still"))
	if got := fast.read(5); string(got) != "still" {
		t.Fatalf("got %q", got)
	}
}

// No session, a session benchd no longer has (forbidden), or one that needs
// a sign-in: signed_out.
func TestSignedOutEnds(t *testing.T) {
	r := newRig(t)
	r.open(t, "", "a").ended("signed_out")
	r.v.mu.Lock()
	r.v.status["gone"] = 401
	r.v.status["quiet"] = -1
	r.v.mu.Unlock()
	r.open(t, "s1", "gone").ended("signed_out")
	r.open(t, "s1", "quiet").ended("signed_out")
	r.open(t, "s1", "nope").ended("revoked")
	a := r.open(t, "s2", "a")
	a.expect("state")
	r.opened(t, 1)
	b := r.open(t, "s3", "a")
	b.expect("state")
	r.opened(t, 2)
	eventually(t, "two checks waiting", func() bool { return r.clk.pending() == 2 })
	r.h.set(func(h *host) { h.refuse["s3"] = webproto.CodeForbidden })
	r.clk.advance(10 * time.Second)
	b.ended("signed_out")
	r.opened(t, 1)
}

// Close ends every stream without an end event (the browser reconnects to
// the next process); paths of the other mode and other methods are refused.
func TestCloseAndRefusedRequests(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct{ method, path string }{{"GET", "/api/h/x/k/a/stream"}, {"POST", "/api/k/a/stream"}, {"GET", "/api/k/a/streams"}} {
		req, _ := http.NewRequest(c.method, r.srv.URL+c.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 && resp.StatusCode != 405 || resp.Header.Get("Content-Type") == "text/event-stream" {
			t.Fatalf("%s %s: %d", c.method, c.path, resp.StatusCode)
		}
	}
	v := r.open(t, "s1", "a")
	v.expect("state")
	r.opened(t, 1)
	r.s.Close()
	select {
	case e, ok := <-v.events:
		if ok {
			t.Fatalf("event at close: %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream not closed")
	}
	if r.s.Pollers() != 0 {
		t.Fatal("a poller outlived Close")
	}
}

// benchd's busy (its holds also serve other fronts) is retried by the
// poller after a second, as is a check the host did not answer; no viewer
// is ended for either while its last good check is recent.
func TestHostBusyRetried(t *testing.T) {
	r := newRig(t)
	v := r.open(t, "s1", "a")
	v.expect("state")
	r.opened(t, 1)
	r.held(t)
	r.h.set(func(h *host) { h.refuse["s1"] = webproto.CodeBusy })
	eventually(t, "the poller's retry and the check", func() bool { return r.clk.pending() == 2 })
	r.clk.advance(10 * time.Second)
	eventually(t, "both retries", func() bool { return r.h.checks("s1") == 2 && r.clk.pending() == 2 })
	r.h.set(func(h *host) { delete(h.refuse, "s1") })
	r.clk.advance(time.Second)
	eventually(t, "the retried check", func() bool { return r.h.checks("s1") == 3 })
	r.h.write(benchA, []byte("ok"))
	if got := v.read(2); string(got) != "ok" {
		t.Fatalf("got %q", got)
	}
}

// In workspace mode each stream names its host: one poller per (host,
// bench), each call sent to its host; an unknown host, or a path without
// one, is not a stream.
func TestWorkspaceStreamsPerHost(t *testing.T) {
	r := newRigOn(t, true)
	for _, p := range []string{"/api/h/h3/k/a/stream", "/api/k/a/stream"} {
		resp, err := http.Get(r.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("%s: %d", p, resp.StatusCode)
		}
	}
	one, two := r.open(t, "s1", "/api/h/h1/k/a/stream"), r.open(t, "s2", "/api/h/h2/k/a/stream")
	one.expect("state")
	two.expect("state")
	eventually(t, "a poller per host", func() bool { return r.s.Watching("h1", benchA) == 1 && r.s.Watching("h2", benchA) == 1 })
	eventually(t, "both hosts polled", func() bool {
		r.h.mu.Lock()
		defer r.h.mu.Unlock()
		on := map[string]string{}
		for _, c := range r.h.calls {
			if c.wait > 0 {
				on[c.on] = c.session
			}
		}
		return len(on) == 2 && on["h1"] == "s1" && on["h2"] == "s2"
	})
}

// Fail closed: a viewer whose own calls keep failing other than by a
// refusal (a workspace host the front can no longer reach for that viewer)
// stops receiving and is closed with no end once its last good check is
// 12 s old (the browser connects again and is checked then), while the
// other viewer keeps streaming.
func TestFailedChecksFailClosed(t *testing.T) {
	r := newRig(t)
	a := r.open(t, "s1", "a") // the poller's session
	a.expect("state")
	r.opened(t, 1)
	b := r.open(t, "s2", "a")
	b.expect("state")
	r.opened(t, 2)
	r.h.set(func(h *host) { h.fail["s2"] = errors.New("door: the host could not be read") })
	for i, step := range []time.Duration{10 * time.Second, time.Second, time.Second} {
		eventually(t, "both checks waiting", func() bool { return r.clk.pending() == 2 })
		r.clk.advance(step)
		eventually(t, fmt.Sprint("check ", i+2), func() bool { return r.h.checks("s2") == i+2 })
	}
	b.quiet() // at 12 s
	r.opened(t, 1)
	r.h.write(benchA, []byte("after"))
	if got := a.read(5); string(got) != "after" {
		t.Fatalf("got %q", got)
	}
}

// A host that refuses to reopen the viewer's session there (the workspace
// front's webserver.ErrRefused) ends that viewer signed_out at its check.
func TestRefusedHostSessionSignsOut(t *testing.T) {
	r := newRig(t)
	a := r.open(t, "s1", "a")
	a.expect("state")
	r.opened(t, 1)
	b := r.open(t, "s2", "a")
	b.expect("state")
	r.opened(t, 2)
	eventually(t, "two checks waiting", func() bool { return r.clk.pending() == 2 })
	r.h.set(func(h *host) { h.fail["s2"] = fmt.Errorf("webfront: %w: h1", webserver.ErrRefused) })
	r.clk.advance(10 * time.Second)
	b.ended("signed_out")
	r.opened(t, 1)
}

// A poller whose session's call fails moves on to the next viewer's
// session after a second, so the others keep streaming.
func TestPollerRotatesPastAFailingSession(t *testing.T) {
	r := newRig(t)
	a := r.open(t, "s1", "a")
	a.expect("state")
	r.opened(t, 1)
	b := r.open(t, "s2", "a")
	b.expect("state")
	r.opened(t, 2)
	r.held(t)
	r.h.set(func(h *host) { h.fail["s1"] = errors.New("door: the host could not be read") })
	eventually(t, "the poller's retry", func() bool { return r.clk.pending() == 3 })
	r.clk.advance(time.Second)
	r.held(t)
	r.h.write(benchA, []byte("data"))
	if got := b.read(4); string(got) != "data" {
		t.Fatalf("got %q", got)
	}
	if polls := r.h.polls(); polls[len(polls)-1] != "s2" {
		t.Fatalf("long-polls %v", polls)
	}
}

// An idle stream gets a keep-alive comment every 20 s; one that carried an
// event in those 20 s (the first state, then an out) does not.
func TestKeepAliveWhenIdle(t *testing.T) {
	r := newRig(t)
	v := r.open(t, "s1", "a")
	v.expect("state")
	r.opened(t, 1)
	// 10 s at a time, each check made, so the viewer's last good check
	// stays recent.
	steps := func(n int) {
		for range n {
			checked := r.h.checks("s1")
			eventually(t, "the timers", func() bool { return r.clk.keepAlives() == 1 && r.clk.pending() == 1 })
			r.clk.advance(10 * time.Second)
			eventually(t, "the check", func() bool { return r.h.checks("s1") > checked })
		}
	}
	steps(4)
	v.expect("keep-alive")
	r.h.write(benchA, []byte("z"))
	v.expect("out")
	steps(2)
	eventually(t, "the timer after a busy interval", func() bool { return r.clk.keepAlives() == 1 })
	r.h.write(benchA, []byte("w"))
	if e := v.expect("out"); e.data != base64.StdEncoding.EncodeToString([]byte("w")) {
		t.Fatalf("out %q", e.data)
	}
}

// A host whose reply's data does not span start to cursor (the contract's
// schema cannot say so) is answering off the contract: unavailable, and
// nothing is sliced by it.
func TestInconsistentReplyUnavailable(t *testing.T) {
	r := newRig(t)
	v := r.open(t, "s1", "a")
	v.expect("state")
	r.opened(t, 1)
	r.held(t)
	r.h.set(func(h *host) { h.skew = 1000 })
	v.ended("unavailable")
}

// Review Focus: a viewer past its last good check gets nothing, checked
// where bytes are delivered, however long its check takes. Here s2's check
// hangs (as a workspace reopen can stall) across 12 s of the clock; output
// written then reaches s1 only, and s2's stream closes with no out and no
// end, so the browser connects again. That reconnect is checked with s2's
// own call at join: still failing, it closes again with nothing; answered,
// it streams.
func TestStaleViewerGetsNoBytes(t *testing.T) {
	r := newRig(t)
	a := r.open(t, "s1", "a") // the poller's session
	a.expect("state")
	r.opened(t, 1)
	b := r.open(t, "s2", "a")
	b.expect("state")
	r.opened(t, 2)
	r.h.write(benchA, []byte("early"))
	for _, v := range []*viewer{a, b} {
		if got := v.read(5); string(got) != "early" {
			t.Fatalf("got %q", got)
		}
	}
	eventually(t, "both checks waiting", func() bool { return r.clk.pending() == 2 })
	r.h.set(func(h *host) { h.hang["s2"] = true })
	r.clk.advance(10 * time.Second)
	// s2's check hangs; s1's is done and its next one waits.
	eventually(t, "the checks", func() bool { return r.h.checks("s2") == 2 && r.h.checks("s1") == 2 && r.clk.pending() == 1 })
	r.clk.advance(2 * time.Second) // s2's last good check is now 12 s old
	r.held(t)
	r.h.write(benchA, []byte("late"))
	if got := a.read(4); string(got) != "late" {
		t.Fatalf("got %q", got)
	}
	b.quiet()
	r.opened(t, 1)

	r.h.set(func(h *host) {
		delete(h.hang, "s2")
		h.fail["s2"] = errors.New("door: the host could not be read")
	})
	checked := r.h.checks("s2")
	r.open(t, "s2", "a").quiet()
	if r.h.checks("s2") != checked+1 {
		t.Fatal("the reconnect was not checked at join")
	}
	r.opened(t, 1)
	r.h.set(func(h *host) { delete(h.fail, "s2") })
	again := r.open(t, "s2", "a")
	if got := again.read(9); string(got) != "earlylate" {
		t.Fatalf("got %q", got)
	}
	r.opened(t, 2)
}
