package remotessh

import (
	"bufio"
	"bytes"
	"log"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
)

type fromConn struct {
	net.Conn
	addr net.Addr
}

func (c fromConn) RemoteAddr() net.Addr { return c.addr }

// public makes the harness config the public listener's, its pipes from one source.
func (h *Harness) public() *remotelimit.Sources {
	h.Cfg.Public, h.Cfg.Sources, h.From = true, remotelimit.New(nil), netip.MustParseAddr("192.0.2.1")
	return h.Cfg.Sources
}

// counts: total, unauth, public unauth, its sources, creds, public creds,
// their sources, public total.
func (r *Registry) counts() [8]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return [8]int{r.total, r.unauth, r.publicUnauth, len(r.sources), r.creds, r.publicCreds, len(r.doors), r.publicTotal}
}

func TestPublicConfigNeedsSources(t *testing.T) {
	h := NewHarness(t, nil)
	for _, public := range []bool{true, false} {
		c := h.Cfg
		if c.Public = public; !public {
			c.Sources = remotelimit.New(nil)
		}
		if c.valid() != ErrConfig {
			t.Fatalf("public %v with sources %v accepted", public, c.Sources != nil)
		}
	}
}

// Every count a public connection takes is given back on an early close, a
// recovered panic and a door connection's end; only the early close counts
// as a failed authentication.
func TestPublicCountsReleased(t *testing.T) {
	h, _ := NewCredential(t)
	sources := h.public()
	c, done := h.Pipe(t)
	if _, err := bufio.NewReader(c).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if got := h.Reg.counts(); got != [8]int{1, 1, 1, 1, 0, 0, 0, 1} {
		t.Fatalf("in the handshake: %v", got)
	}
	_ = c.Close()
	<-done
	if got := h.Reg.counts(); got != [8]int{} {
		t.Fatalf("after an early close: %v", got)
	}

	h.Lease.SetPanics(true)
	before := panics.Load()
	if _, done, err := h.DialPipe(t, remoteca.Principal(TestBench), h.CertAuth(t)); err == nil {
		t.Fatal("authenticated through a panic")
	} else {
		<-done
	}
	if panics.Load() != before+1 {
		t.Fatal("no panic recovered")
	}
	panics.Add(^uint64(0)) // the one expected panic
	h.Lease.SetPanics(false)
	if got := h.Reg.counts(); got != [8]int{} {
		t.Fatalf("after a panic in the handshake: %v", got)
	}

	door, done := h.ConnectCredential(t)
	if _, err := door.NewSession(); err != nil {
		t.Fatal(err)
	}
	if got := h.Reg.counts(); got != [8]int{1, 0, 0, 0, 1, 1, 1, 1} {
		t.Fatalf("a door connection: %v", got)
	}
	_ = door.Close()
	<-done
	if got := h.Reg.counts(); got != [8]int{} {
		t.Fatalf("after a door connection: %v", got)
	}

	for range remotelimit.MaxFailures - 2 {
		if sources.Fail(h.From) {
			t.Fatal("blocked early: more than the early close counted")
		}
	}
	if !sources.Fail(h.From) {
		t.Fatal("not blocked: the early close did not count")
	}
}

func TestPublicTableFullLogged(t *testing.T) {
	h := NewHarness(t, nil)
	sources := h.public()
	for i := range remotelimit.MaxSources {
		a := netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1})
		for range remotelimit.MaxFailures {
			sources.Fail(a)
		}
	}
	if !sources.Full() {
		t.Fatal("the table is not full")
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	gate := func() {
		nc := fromConn{addr: net.TCPAddrFromAddrPort(netip.MustParseAddrPort("198.51.100.1:40000"))}
		if _, ok := h.Cfg.gate(nc); ok {
			t.Fatal("a new source admitted to a full table")
		}
	}
	gate()
	gate()
	h.Clock.Set(fullLogEvery - time.Second)
	gate()
	h.Clock.Set(fullLogEvery)
	gate()
	if n := strings.Count(logged.String(), "remote public: source table full, refusing new sources\n"); n != 2 || strings.Count(logged.String(), "\n") != 2 {
		t.Fatalf("log:\n%s", logged.String())
	}
}

// An unlisted key's public door connection that ends unanswered (here at the
// timeout, with no session or no exec) counts; a listed key's does not.
func TestPublicDoorSilenceCounts(t *testing.T) {
	for _, listed := range []bool{true, false} {
		h, d := NewCredential(t)
		sources := h.public()
		h.Cfg.credentialTimeout = 100 * time.Millisecond
		if !listed {
			d.oidc = true
			clear(d.listed)
		}
		for i := range remotelimit.MaxFailures {
			c, done := h.ConnectCredential(t)
			if i%2 == 1 {
				if _, err := c.NewSession(); err != nil {
					t.Fatal(err)
				}
			}
			<-done
		}
		if sources.Allow(h.From) != listed {
			t.Fatalf("listed %v: blocked %v", listed, !sources.Allow(h.From))
		}
	}
}
