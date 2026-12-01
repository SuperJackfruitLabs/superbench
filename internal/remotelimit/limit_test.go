package remotelimit

import (
	"fmt"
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
		t.Fatal("unknown must be refused when full")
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

func TestStaleEntriesEvicted(t *testing.T) {
	s, c := setup()
	for i := 0; i < MaxSources; i++ {
		s.Fail(addr(i))
	}
	nu := netip.MustParseAddr("198.51.100.9")
	if s.Allow(nu) {
		t.Fatal("full table admitted unknown")
	}
	c.add(FailureWindow + time.Second)
	if !s.Allow(nu) {
		t.Fatal("stale entries not evicted")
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
	_ = fmt.Sprint(s.Full())
}
