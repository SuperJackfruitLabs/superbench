package remotelimit

import (
	"net/netip"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func setup() (*Sources, *clock) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	return New(c.now), c
}

var ip = netip.MustParseAddr("192.0.2.1")

func TestBlocksAfterTenFailures(t *testing.T) {
	s, _ := setup()
	for i := 0; i < 9; i++ {
		if s.Fail(ip) {
			t.Fatalf("blocked at %d", i+1)
		}
	}
	if !s.Allow(ip) {
		t.Fatal("blocked after 9")
	}
	if !s.Fail(ip) {
		t.Fatal("10th must block")
	}
	if s.Allow(ip) {
		t.Fatal("allowed while blocked")
	}
	if s.Fail(ip) {
		t.Fatal("11th must not report a new block")
	}
}

func TestBlockLiftsAfterTenMinutes(t *testing.T) {
	s, c := setup()
	for i := 0; i < 10; i++ {
		s.Fail(ip)
	}
	c.add(BlockFor)
	if !s.Allow(ip) {
		t.Fatal("still blocked")
	}
	for i := 0; i < 9; i++ {
		if s.Fail(ip) {
			t.Fatal("count not fresh")
		}
	}
	if !s.Fail(ip) {
		t.Fatal("fresh count should block at 10")
	}
}

func TestWindowResets(t *testing.T) {
	s, c := setup()
	for i := 0; i < 9; i++ {
		s.Fail(ip)
	}
	c.add(FailureWindow + time.Second)
	for i := 0; i < 9; i++ {
		if s.Fail(ip) {
			t.Fatal("blocked across windows")
		}
	}
	if !s.Allow(ip) {
		t.Fatal("not allowed")
	}
}

func TestAllowDoesNotReset(t *testing.T) {
	s, _ := setup()
	blocked := false
	for i := 0; i < 10; i++ {
		if !s.Allow(ip) {
			t.Fatal("blocked early")
		}
		blocked = s.Fail(ip)
	}
	if !blocked || s.Allow(ip) {
		t.Fatal("interleaved Allow must not reset the count")
	}
}

func TestIPv6SharesSlash64(t *testing.T) {
	s, _ := setup()
	a, b, c := netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("2001:db8::ffff"), netip.MustParseAddr("2001:db8:0:1::1")
	for i := 0; i < 5; i++ {
		s.Fail(a)
		s.Fail(b)
	}
	if s.Allow(a) || s.Allow(b) {
		t.Fatal("same /64 should share")
	}
	if !s.Allow(c) {
		t.Fatal("other /64 affected")
	}
}

func TestIPv4MappedUnmapped(t *testing.T) {
	m := netip.MustParseAddr("::ffff:192.0.2.1")
	if SourceKey(m) != SourceKey(ip) {
		t.Fatal("keys differ")
	}
	if SourceKey(ip).String() != "192.0.2.1/32" {
		t.Fatal(SourceKey(ip).String())
	}
}

func addr(i int) netip.Addr {
	return netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)})
}

func TestTableFullRefusesUnknown(t *testing.T) {
	s, c := setup()
	for i := 0; i < MaxSources; i++ {
		for j := 0; j < MaxFailures; j++ {
			s.Fail(addr(i))
		}
	}
	nu := netip.MustParseAddr("198.51.100.9")
	if !s.Full() || s.Allow(nu) {
		t.Fatal("unknown must be refused when every entry is blocked")
	}
	if s.Fail(nu) || s.Allow(nu) {
		t.Fatal("Fail must do nothing when full")
	}
	if s.Allow(addr(0)) {
		t.Fatal("known blocked must stay blocked")
	}
	c.add(BlockFor)
	if !s.Allow(nu) {
		t.Fatal("new source refused after blocks expire")
	}
}

// The blocked count is kept, not scanned for: it must stay right as blocks
// end lazily, half the table at a time, and as new blocks start.
func TestAllBlockedAfterSomeExpire(t *testing.T) {
	s, c := setup()
	for i := 0; i < MaxSources; i++ {
		if i == MaxSources/2 {
			c.add(time.Minute)
		}
		for j := 0; j < MaxFailures; j++ {
			s.Fail(addr(i))
		}
	}
	nu, last := netip.MustParseAddr("198.51.100.9"), addr(MaxSources-1)
	if s.Allow(nu) || !s.Full() {
		t.Fatal("a new source admitted while every entry is blocked")
	}
	c.add(BlockFor - time.Minute) // the first half's blocks end
	if !s.Allow(nu) || s.Full() || !s.Allow(addr(0)) || s.Allow(last) {
		t.Fatal("after half the blocks ended")
	}
	for j := 0; j < MaxFailures; j++ { // evicts an ended entry, then blocks
		s.Fail(nu)
	}
	if s.Allow(nu) || s.Full() {
		t.Fatal("the newcomer's block")
	}
	c.add(time.Minute) // the second half's blocks end
	if !s.Allow(last) || s.Allow(nu) || s.Full() {
		t.Fatal("after the second half's blocks ended")
	}
	c.add(BlockFor)
	if !s.Allow(nu) {
		t.Fatal("the newcomer's block never ended")
	}
}

func TestFullTableEvictsOldestUnblocked(t *testing.T) {
	s, c := setup()
	for i := 0; i < MaxSources; i++ {
		s.Fail(addr(i))
		c.add(time.Millisecond)
	}
	nu := netip.MustParseAddr("198.51.100.9")
	if s.Full() || !s.Allow(nu) {
		t.Fatal("new source must be allowed by eviction")
	}
	s.Fail(nu)
	if len(s.m) != MaxSources {
		t.Fatalf("size %d", len(s.m))
	}
	if _, ok := s.m[SourceKey(addr(0))]; ok {
		t.Fatal("oldest not evicted")
	}
	if _, ok := s.m[SourceKey(addr(1))]; !ok {
		t.Fatal("second oldest evicted")
	}
	if _, ok := s.m[SourceKey(nu)]; !ok {
		t.Fatal("new source not tracked")
	}
}

func TestStaleEntriesEvicted(t *testing.T) {
	s, c := setup()
	for i := 0; i < MaxSources; i++ {
		s.Fail(addr(i))
	}
	c.add(FailureWindow + time.Second)
	nu := netip.MustParseAddr("198.51.100.9")
	if !s.Allow(nu) {
		t.Fatal("new source refused")
	}
	s.Fail(nu)
	if len(s.m) != 1 {
		t.Fatalf("stale entries not dropped: %d", len(s.m))
	}
}

func TestAllowDoesNotEvict(t *testing.T) {
	s, _ := setup()
	for i := 0; i < MaxSources; i++ {
		for j := 0; j < MaxFailures-1; j++ {
			s.Fail(addr(i))
		}
	}
	for i := 0; i < 100; i++ {
		if !s.Allow(netip.AddrFrom4([4]byte{198, 51, 100, byte(i)})) {
			t.Fatal("new source refused")
		}
	}
	if len(s.m) != MaxSources {
		t.Fatalf("Allow changed the table: %d", len(s.m))
	}
	for i := 0; i < MaxSources; i++ {
		if !s.Fail(addr(i)) {
			t.Fatalf("source %d lost its count", i)
		}
	}
}

func TestWindowEdge(t *testing.T) {
	s, c := setup()
	for i := 0; i < 9; i++ {
		if s.Fail(ip) {
			t.Fatalf("blocked at %d", i+1)
		}
		c.add(time.Minute)
	}
	// now is +9m: the 10th failure is inside the window.
	if !s.Fail(ip) {
		t.Fatal("10th failure inside the window must block")
	}
	other := netip.MustParseAddr("192.0.2.2")
	s2, c2 := setup()
	for i := 0; i < 9; i++ {
		s2.Fail(other)
	}
	c2.add(FailureWindow)
	if s2.Fail(other) || !s2.Allow(other) {
		t.Fatal("failure at exactly the window edge must start a fresh count")
	}
	if s2.m[SourceKey(other)].count != 1 {
		t.Fatal("count not fresh")
	}
}

func TestBlockedNotEvictedAfterWindow(t *testing.T) {
	s, c := setup()
	for i := 0; i < 9; i++ {
		s.Fail(ip)
		if i < 8 {
			c.add(time.Minute)
		}
	}
	c.add(time.Minute) // +9m
	if !s.Fail(ip) {
		t.Fatal("expected block at +9m")
	}
	c.add(time.Minute) // +10m: window elapsed, block still active
	for i := 1; i <= MaxSources; i++ {
		s.Fail(addr(i))
	}
	if s.Allow(ip) {
		t.Fatal("blocked source was evicted")
	}
}

func TestZeroAddrSharesKey(t *testing.T) {
	s, _ := setup()
	if SourceKey(netip.Addr{}) != SourceKey(netip.Addr{}) {
		t.Fatal("zero keys differ")
	}
	for i := 0; i < MaxFailures; i++ {
		s.Fail(netip.Addr{})
	}
	if s.Allow(netip.Addr{}) {
		t.Fatal("zero addr must fail closed")
	}
	if !s.Allow(ip) {
		t.Fatal("real source affected")
	}
}

func TestConcurrentUse(t *testing.T) {
	s, _ := setup()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				a := addr(i % 50)
				s.Allow(a)
				s.Fail(a)
				s.Full()
			}
		}(g)
	}
	wg.Wait()
}
