package termmirror

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func write(t *testing.T, w interface{ Write([]byte) (int, error) }, s string) {
	t.Helper()
	if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
		t.Fatalf("write %q: %d %v", s, n, err)
	}
}

func readAll(t *testing.T, h *Hub, bench string, cursor int64) Chunk {
	t.Helper()
	c, err := h.Read(context.Background(), bench, cursor, 0, RingBytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// recv reads from a Sub until want bytes arrived or the deadline passes.
func recv(t *testing.T, s *Sub, want int) []byte {
	t.Helper()
	var got []byte
	deadline := time.After(10 * time.Second)
	for len(got) < want {
		select {
		case b, ok := <-s.C:
			if !ok {
				t.Fatalf("C closed after %q", got)
			}
			got = append(got, b...)
		case <-deadline:
			t.Fatalf("timed out after %q", got)
		}
	}
	return got
}

func TestReadFromCursorThenWaits(t *testing.T) {
	h := New(time.Now)
	h.Touch("b1", "alice")
	w := h.Writer("b1")
	write(t, w, "hello ")
	c := readAll(t, h, "b1", 0)
	if string(c.Data) != "hello " || c.Start != 0 || c.Cursor != 6 || c.Gap {
		t.Fatalf("first read: %+v", c)
	}

	done := make(chan Chunk, 1)
	start := time.Now()
	go func() {
		c, err := h.Read(context.Background(), "b1", 6, 5*time.Second, RingBytes)
		if err != nil {
			t.Error(err)
		}
		done <- c
	}()
	select {
	case c := <-done:
		t.Fatalf("read at the end returned before a write: %+v", c)
	case <-time.After(50 * time.Millisecond):
	}
	write(t, w, "world")
	c = <-done
	if string(c.Data) != "world" || c.Cursor != 11 {
		t.Fatalf("woken read: %+v", c)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("read waited for the timeout, not the write")
	}

	// Nothing arrives: the read returns empty at the same cursor after wait.
	start = time.Now()
	c, err := h.Read(context.Background(), "b1", 11, 100*time.Millisecond, RingBytes)
	if err != nil || len(c.Data) != 0 || c.Cursor != 11 {
		t.Fatalf("empty wait: %+v %v", c, err)
	}
	if el := time.Since(start); el < 90*time.Millisecond {
		t.Fatalf("returned after %v, before the wait", el)
	}

	// ctx ends the wait.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	if c, err := h.Read(ctx, "b1", 11, 5*time.Second, RingBytes); err == nil || c.Cursor != 11 {
		t.Fatalf("cancelled read: %+v %v", c, err)
	}

	// A cursor beyond the end clamps; max bounds the data.
	if c := readAll(t, h, "b1", 999); c.Cursor != 11 || len(c.Data) != 0 || c.Gap {
		t.Fatalf("clamped: %+v", c)
	}
	c, _ = h.Read(context.Background(), "b1", 0, 0, 4)
	if string(c.Data) != "hell" || c.Cursor != 4 {
		t.Fatalf("max: %+v", c)
	}
}

func TestRingKeepsNewest256KiB(t *testing.T) {
	h := New(time.Now)
	h.Touch("b1", "alice")
	w := h.Writer("b1")
	block := bytes.Repeat([]byte("0123456789abcdef"), 1024) // 16 KiB
	for i := 0; i < 20; i++ {                               // 320 KiB
		block[0] = byte('A' + i)
		if _, err := w.Write(block); err != nil {
			t.Fatal(err)
		}
	}
	total := int64(20 * len(block))
	c := readAll(t, h, "b1", 0)
	if !c.Gap || c.Start != total-RingBytes || c.Cursor != total || len(c.Data) != RingBytes {
		t.Fatalf("old cursor: gap=%v start=%d cursor=%d len=%d", c.Gap, c.Start, c.Cursor, len(c.Data))
	}
	// The ring holds the newest bytes: the last block starts with 'T'.
	if c.Data[len(c.Data)-len(block)] != 'T' {
		t.Fatalf("newest block missing: %q", c.Data[len(c.Data)-len(block)])
	}
	// A cursor inside the ring has no gap.
	if c := readAll(t, h, "b1", total-10); c.Gap || len(c.Data) != 10 {
		t.Fatalf("inside ring: %+v", c)
	}
	// One write bigger than the ring keeps its tail.
	big := bytes.Repeat([]byte{'z'}, RingBytes+100)
	big[len(big)-1] = '!'
	w.Write(big)
	c = readAll(t, h, "b1", 0)
	if c.Cursor != total+int64(len(big)) || len(c.Data) != RingBytes || c.Data[len(c.Data)-1] != '!' {
		t.Fatalf("big write: cursor=%d len=%d", c.Cursor, len(c.Data))
	}
}

func TestNewSubscriberGetsRingThenLive(t *testing.T) {
	h := New(time.Now)
	h.Touch("b1", "alice")
	w := h.Writer("b1")
	write(t, w, "before;")
	s, err := h.Subscribe("b1", "bob")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	write(t, w, "after")
	if got := recv(t, s, 12); string(got) != "before;after" {
		t.Fatalf("got %q", got)
	}
	if _, err := h.Subscribe("", "bob"); err == nil {
		t.Fatal("subscribe without a bench accepted")
	}
}

func TestNothingCopiedWhileUnwatched(t *testing.T) {
	h := New(time.Now)
	w := h.Writer("b1")
	buf := bytes.Repeat([]byte("x"), 4096)
	allocs := testing.AllocsPerRun(10000, func() {
		if _, err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("%v allocations per unwatched write", allocs)
	}
	// Nothing was kept; the unmirrored output is only a break (one offset).
	if c := readAll(t, h, "b1", 0); len(c.Data) != 0 || c.Cursor != 1 || !c.Gap {
		t.Fatalf("unwatched bytes were kept: %+v", c)
	}
	h.Header("b1", "make test")
	if c := readAll(t, h, "b1", 1); len(c.Data) != 0 {
		t.Fatalf("unwatched header kept: %q", c.Data)
	}
}

func TestUnwatchedLeaseKeepsNothing(t *testing.T) {
	h := New(time.Now)
	old := h.Writer("b1")
	holders := [2]string{"alice", "bob"}
	i := 0
	allocs := testing.AllocsPerRun(1000, func() {
		i++
		h.Lease("b1", holders[i%2])
	})
	if allocs != 0 {
		t.Fatalf("%v allocations per unwatched lease change", allocs)
	}
	if b := h.lookup("b1"); b.ring.buf != nil {
		t.Fatal("an unwatched lease allocated the ring")
	}
	// The holder still changed: the old holder's writer stays muted.
	h.Touch("b1", "web")
	write(t, old, "late")
	write(t, h.Writer("b1"), "new")
	if c := readAll(t, h, "b1", 0); string(c.Data) != "new" || !c.Gap {
		t.Fatalf("ring %+v", c)
	}
}

func TestTouchMakesAWatcherFor15s(t *testing.T) {
	clk := newClock()
	h := New(clk.now)
	w := h.Writer("b1")
	h.Touch("b1", "alice")
	write(t, w, "a")
	clk.add(WebWatchTTL - time.Second)
	write(t, w, "b")
	if c := readAll(t, h, "b1", 0); string(c.Data) != "ab" {
		t.Fatalf("mirrored %q", c.Data)
	}
	if n, p := h.Watchers("b1"); n != 1 || len(p) != 1 || p[0] != "alice" {
		t.Fatalf("watchers at 14s: %d %v", n, p)
	}
	clk.add(time.Second)
	write(t, w, "c")
	if n, p := h.Watchers("b1"); n != 0 || len(p) != 0 {
		t.Fatalf("watchers at 15s: %d %v", n, p)
	}
	// "c" went unmirrored: a reader from 0 gets a gap, not "ab".
	if c := readAll(t, h, "b1", 0); len(c.Data) != 0 || !c.Gap || c.Cursor != 3 {
		t.Fatalf("after the lapse %+v", c)
	}
	h.Touch("b1", "alice")
	write(t, w, "d")
	// "c" went unmirrored: the ring does not stitch "ab" to "d".
	if c := readAll(t, h, "b1", 0); string(c.Data) != "d" || !c.Gap || c.Start != 3 || c.Cursor != 4 {
		t.Fatalf("after a new touch %+v", c)
	}
}

func TestSlowWatcherDroppedAgentUnaffected(t *testing.T) {
	h := New(time.Now)
	w := h.Writer("b1")
	slow, err := h.Subscribe("b1", "slow")
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	h.Touch("b1", "web")

	// slow never reads. Each write must return promptly; the bound is
	// generous for -race on a shared host, and the real proof is that the
	// writes complete at all while nobody drains slow.C.
	chunk := bytes.Repeat([]byte("y"), 4096)
	n := 2 * MaxQueued / len(chunk)
	var worst time.Duration
	for i := 0; i < n; i++ {
		start := time.Now()
		if _, err := w.Write(chunk); err != nil {
			t.Fatal(err)
		}
		if el := time.Since(start); el > worst {
			worst = el
		}
	}
	if worst > 250*time.Millisecond {
		t.Fatalf("a write took %v while a watcher stalled", worst)
	}
	select {
	case reason := <-slow.Done:
		if reason != "dropped" {
			t.Fatalf("slow ended %q", reason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow watcher was not dropped past MaxQueued")
	}
	if n, p := h.Watchers("b1"); n != 1 || len(p) != 1 || p[0] != "web" {
		t.Fatalf("watchers after drop: %d %v", n, p)
	}
	for range slow.C { // C closes once the sub ended
	}
	// A watcher that reads still gets live bytes after the drop.
	next, err := h.Subscribe("b1", "next")
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	recv(t, next, RingBytes)
	write(t, w, "tail")
	if got := recv(t, next, 4); string(got) != "tail" {
		t.Fatalf("after drop %q", got)
	}
	if c := readAll(t, h, "b1", 0); c.Cursor != int64(n*len(chunk)+4) {
		t.Fatalf("ring cursor %d", c.Cursor)
	}
}

func TestLeaseChangeMarksRing(t *testing.T) {
	h := New(time.Now)
	h.Touch("b1", "web")
	s, err := h.Subscribe("b1", "att")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old := h.Writer("b1")
	write(t, old, "old1;")
	h.Header("b1", "go test\x1b[2J")
	h.Lease("b1", "bob")
	fresh := h.Writer("b1")
	write(t, old, "late;") // the old holder's session, after the lease moved
	write(t, fresh, "new1")
	want := "old1;── go test?[2J ──\r\n── lease: bob ──\r\nnew1"
	if c := readAll(t, h, "b1", 0); string(c.Data) != want {
		t.Fatalf("ring %q", c.Data)
	}
	if got := recv(t, s, len(want)); string(got) != want {
		t.Fatalf("sub %q", got)
	}
}

func TestWatchersRoster(t *testing.T) {
	h := New(time.Now)
	h.Touch("b1", "carol")
	h.Touch("b1", "alice")
	h.Touch("b1", "alice")
	s1, _ := h.Subscribe("b1", "bob")
	s2, _ := h.Subscribe("b1", "alice")
	h.Touch("b2", "zed")
	n, p := h.Watchers("b1")
	if n != 4 || fmt.Sprint(p) != "[alice bob carol]" {
		t.Fatalf("roster %d %v", n, p)
	}
	s1.Close()
	s1.Close()
	s2.Close()
	if n, p := h.Watchers("b1"); n != 2 || fmt.Sprint(p) != "[alice carol]" {
		t.Fatalf("after close %d %v", n, p)
	}
	if n, p := h.Watchers("none"); n != 0 || len(p) != 0 {
		t.Fatalf("unknown bench %d %v", n, p)
	}
}

func TestEndEndsEverySub(t *testing.T) {
	h := New(time.Now)
	s1, _ := h.Subscribe("b1", "a")
	s2, _ := h.Subscribe("b1", "b")
	h.End("b1", "revoked")
	for _, s := range []*Sub{s1, s2} {
		if r := <-s.Done; r != "revoked" {
			t.Fatalf("reason %q", r)
		}
		for range s.C {
		}
	}
	if n, _ := h.Watchers("b1"); n != 0 {
		t.Fatalf("watchers after end %d", n)
	}
}

func TestLiveWhileOpen(t *testing.T) {
	clk := newClock()
	h := New(clk.now)
	if h.Live("b1") {
		t.Fatal("live with nothing open")
	}
	if _, ok := h.LastWrite("b1"); ok {
		t.Fatal("last write known before any input")
	}
	d1 := h.Open("b1")
	d2 := h.Open("b1")
	if !h.Live("b1") || h.Live("b2") {
		t.Fatal("open marks only its bench")
	}
	d1()
	d1()
	if !h.Live("b1") {
		t.Fatal("a second done call closed another session")
	}
	d2()
	if h.Live("b1") {
		t.Fatal("live after every done")
	}
	h.Input("b1")
	at := clk.now()
	clk.add(time.Minute)
	if got, ok := h.LastWrite("b1"); !ok || !got.Equal(at) {
		t.Fatalf("last write %v %v", got, ok)
	}
}

func TestSubCloseLeavesNoGoroutines(t *testing.T) {
	h := New(time.Now)
	before := runtime.NumGoroutine()
	for i := 0; i < 50; i++ {
		s, _ := h.Subscribe("b1", "a")
		h.Writer("b1").Write([]byte("x"))
		s.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("%d goroutines left, %d before", n, before)
	}
}

func TestConcurrentWritersReadersSubscribers(t *testing.T) {
	h := New(time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := h.Writer("b1")
			for j := 0; j < 2000; j++ {
				fmt.Fprintf(w, "w%d:%d\r\n", i, j)
				h.Input("b1")
				if j%500 == 0 {
					h.Header("b1", "step")
				}
			}
		}(i)
	}
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var cursor int64
			for ctx.Err() == nil {
				h.Touch("b1", fmt.Sprintf("web%d", i))
				c, _ := h.Read(ctx, "b1", cursor, 5*time.Millisecond, 1024)
				if c.Cursor < cursor && !c.Gap {
					t.Errorf("cursor went back %d -> %d", cursor, c.Cursor)
				}
				cursor = c.Cursor
				h.Watchers("b1")
				h.LastWrite("b1")
				h.Live("b1")
			}
		}(i)
	}
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for ctx.Err() == nil {
				s, err := h.Subscribe("b1", fmt.Sprintf("att%d", i))
				if err != nil {
					t.Error(err)
					return
				}
				done := h.Open("b1")
				for k := 0; k < 3; k++ {
					select {
					case <-s.C:
					case <-s.Done:
					case <-time.After(5 * time.Millisecond):
					}
				}
				done()
				s.Close()
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; ctx.Err() == nil; j++ {
			h.Lease("b1", fmt.Sprintf("holder%d", j))
			if j%5 == 0 {
				h.End("b1", "revoked")
			}
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(300 * time.Millisecond)
	cancel()
	wg.Wait()
}

func TestLapsedViewerGetsGap(t *testing.T) {
	clk := newClock()
	h := New(clk.now)
	w := h.Writer("b1")
	h.Touch("b1", "alice")
	write(t, w, "a")
	c := readAll(t, h, "b1", 0)
	if c.Cursor != 1 {
		t.Fatalf("first read %+v", c)
	}
	clk.add(16 * time.Second)
	write(t, w, "b") // unwatched
	h.Touch("b1", "alice")
	write(t, w, "c")
	c = readAll(t, h, "b1", 1)
	if !c.Gap || string(c.Data) != "c" {
		t.Fatalf("resumed read %+v", c)
	}
	// A skipped header is a break too.
	clk.add(16 * time.Second)
	h.Header("b1", "make")
	h.Touch("b1", "alice")
	write(t, w, "d")
	if c2 := readAll(t, h, "b1", c.Cursor); !c2.Gap || string(c2.Data) != "d" {
		t.Fatalf("after skipped header %+v", c2)
	}
}

func TestSubscriberAfterLapseSeesNoStitch(t *testing.T) {
	clk := newClock()
	h := New(clk.now)
	w := h.Writer("b1")
	h.Touch("b1", "alice")
	write(t, w, "before;")
	clk.add(16 * time.Second)
	write(t, w, "missed;")
	s, err := h.Subscribe("b1", "bob")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	write(t, w, "after")
	if got := recv(t, s, 5); string(got) != "after" {
		t.Fatalf("sub got %q", got)
	}
	if c := readAll(t, h, "b1", 0); string(c.Data) != "after" || !c.Gap {
		t.Fatalf("ring %+v", c)
	}
}

func TestSameHolderLeaseKeepsWriters(t *testing.T) {
	h := New(time.Now)
	h.Touch("b1", "web")
	h.Lease("b1", "alice")
	w := h.Writer("b1")
	h.Lease("b1", "alice") // a renewal
	write(t, w, "still")
	want := "── lease: alice ──\r\nstill"
	if c := readAll(t, h, "b1", 0); string(c.Data) != want {
		t.Fatalf("ring %q", c.Data)
	}
}

func TestReadAtWrapBoundary(t *testing.T) {
	h := New(time.Now)
	h.Touch("b1", "web")
	w := h.Writer("b1")
	total := RingBytes + 10
	all := make([]byte, total)
	for i := range all {
		all[i] = byte(i % 251)
	}
	for i := 0; i < total; i += 1000 { // writes that cross the wrap too
		end := i + 1000
		if end > total {
			end = total
		}
		write(t, w, string(all[i:end]))
	}
	for _, tc := range []struct {
		cursor int64
		max    int
	}{{RingBytes, 4}, {RingBytes + 1, 3}, {RingBytes - 5, 8}, {RingBytes - 1, 2}, {10, RingBytes}} {
		c, err := h.Read(context.Background(), "b1", tc.cursor, 0, tc.max)
		if err != nil || c.Gap || c.Start != 10 {
			t.Fatalf("%+v: %v gap=%v start=%d", tc, err, c.Gap, c.Start)
		}
		want := all[tc.cursor:]
		if len(want) > tc.max {
			want = want[:tc.max]
		}
		if !bytes.Equal(c.Data, want) || c.Cursor != tc.cursor+int64(len(want)) {
			t.Fatalf("%+v: got %v cursor %d, want %v", tc, c.Data, c.Cursor, want)
		}
	}
}

func TestLongPollAfterLapseKeepsGap(t *testing.T) {
	clk := newClock()
	h := New(clk.now)
	w := h.Writer("b1")
	h.Touch("b1", "alice")
	write(t, w, "a")
	clk.add(16 * time.Second)
	write(t, w, "b") // unwatched
	h.Touch("b1", "alice")
	got := make(chan Chunk, 1)
	go func() {
		c, err := h.Read(context.Background(), "b1", 1, 5*time.Second, RingBytes)
		if err != nil {
			t.Error(err)
		}
		got <- c
	}()
	time.Sleep(50 * time.Millisecond) // let the read start waiting
	write(t, w, "c")
	select {
	case c := <-got:
		if !c.Gap || string(c.Data) != "c" {
			t.Fatalf("long-poll after a lapse %+v", c)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("long-poll never returned")
	}
}
