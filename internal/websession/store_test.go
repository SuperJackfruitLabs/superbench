package websession

import (
	"errors"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time           { return c.t }
func (c *clock) add(d time.Duration)      { c.t = c.t.Add(d) }
func newClock() *clock                    { return &clock{t: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)} }
func sess(p string) Session               { return Session{Principal: p, Method: "key", Source: "127.0.0.1"} }
func grants(p string) []remotegrant.Grant { return []remotegrant.Grant{{ID: "g1", Principal: p}} }

func TestIdleAndAbsoluteLimits(t *testing.T) {
	c := newClock()
	st := New(c.now)
	s, err := st.Open(sess("a"))
	if err != nil {
		t.Fatal(err)
	}
	c.add(29 * time.Minute)
	if _, ok := st.Get(s.ID, ""); !ok {
		t.Fatal("29 min idle should be alive")
	}
	c.add(29 * time.Minute)
	if _, ok := st.Get(s.ID, ""); !ok {
		t.Fatal("Get should have refreshed LastSeen")
	}
	c.add(31 * time.Minute)
	if _, ok := st.Get(s.ID, ""); ok {
		t.Fatal("31 min idle should be gone")
	}

	s, _ = st.Open(sess("b"))
	for i := 0; i < 48; i++ {
		c.add(10 * time.Minute)
		if _, ok := st.Get(s.ID, ""); !ok {
			t.Fatalf("alive at %d0 min", i+1)
		}
	}
	// 8 h so far; one more second passes the limit.
	c.add(time.Second)
	if _, ok := st.Get(s.ID, ""); ok {
		t.Fatal("must be gone at 8 h 1 s despite activity")
	}
}

func TestRenew(t *testing.T) {
	c := newClock()
	st := New(c.now)
	s, _ := st.Open(sess("a"))
	until := c.now().Add(15 * time.Minute)
	if err := st.Renew(s.ID, grants("a"), until); err != nil {
		t.Fatal(err)
	}
	got, ok := st.Get(s.ID, "")
	if !ok || got.ID != s.ID || len(got.Grants) != 1 || !got.GrantsUntil.Equal(until) {
		t.Fatalf("renewed session %+v", got)
	}
	c.add(31 * time.Minute)
	if err := st.Renew(s.ID, grants("a"), until); err == nil {
		t.Fatal("renew of idle-expired session must fail")
	}
	s2, _ := st.Open(sess("b"))
	for i := 0; i < 48; i++ {
		c.add(10 * time.Minute)
		st.Get(s2.ID, "")
	}
	c.add(time.Second)
	if err := st.Renew(s2.ID, grants("b"), c.now()); err == nil {
		t.Fatal("renew past 8 h must fail")
	}
	if err := st.Renew("nope", nil, until); err == nil {
		t.Fatal("renew of unknown id must fail")
	}
}

func TestRenewDoesNotCountAgainstCaps(t *testing.T) {
	st := New(newClock().now)
	var first Session
	for i := 0; i < 8; i++ {
		s, err := st.Open(sess("a"))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = s
		}
	}
	if err := st.Renew(first.ID, grants("a"), time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestCaps(t *testing.T) {
	st := New(newClock().now)
	for i := 0; i < 8; i++ {
		if _, err := st.Open(sess("a")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Open(sess("a")); !errors.Is(err, ErrFull) {
		t.Fatalf("9th for one principal: %v", err)
	}
	for i := 0; i < 7; i++ {
		for j := 0; j < 8; j++ {
			if _, err := st.Open(sess(string(rune('b' + i)))); err != nil {
				t.Fatalf("p%d #%d: %v", i, j, err)
			}
		}
	}
	// 64 now.
	if _, err := st.Open(sess("z")); !errors.Is(err, ErrFull) {
		t.Fatalf("65th: %v", err)
	}
}

func TestEndAndSweep(t *testing.T) {
	c := newClock()
	st := New(c.now)
	a, _ := st.Open(sess("a"))
	b, _ := st.Open(sess("b"))
	if _, ok := st.End(a.ID, "signed_out"); !ok {
		t.Fatal("end failed")
	}
	if _, ok := st.End(a.ID, "signed_out"); ok {
		t.Fatal("double end")
	}
	if _, ok := st.End(b.ID, "bogus"); ok {
		t.Fatal("bad reason accepted")
	}
	c.add(31 * time.Minute)
	ended := st.Sweep()
	if len(ended) != 1 || ended[0].Reason != "idle" || ended[0].Session.ID != b.ID {
		t.Fatalf("sweep %+v", ended)
	}
	if len(st.Sweep()) != 0 {
		t.Fatal("sweep not idempotent")
	}
	d, _ := st.Open(sess("d"))
	for i := 0; i < 49; i++ {
		c.add(10 * time.Minute)
		if i < 47 {
			st.Get(d.ID, "")
		}
	}
	e := st.Sweep()
	if len(e) != 1 || e[0].Reason != "expired" {
		t.Fatalf("sweep %+v", e)
	}
}

func TestKeyCodeSingleUseAndExpiry(t *testing.T) {
	c := newClock()
	st := New(c.now)
	code, err := st.MintKeyCode("a", grants("a"))
	if err != nil || len(code) != 43 {
		t.Fatalf("code %q %v", code, err)
	}
	p, g, ok := st.RedeemKeyCode(code)
	if !ok || p != "a" || len(g) != 1 {
		t.Fatal("redeem failed")
	}
	if _, _, ok := st.RedeemKeyCode(code); ok {
		t.Fatal("second redeem must fail")
	}
	code, _ = st.MintKeyCode("a", nil)
	c.add(61 * time.Second)
	if _, _, ok := st.RedeemKeyCode(code); ok {
		t.Fatal("expired code redeemed")
	}
	if _, _, ok := st.RedeemKeyCode("garbage"); ok {
		t.Fatal("garbage redeemed")
	}
}

func TestKeyCodeCap(t *testing.T) {
	c := newClock()
	st := New(c.now)
	for i := 0; i < 256; i++ {
		if _, err := st.MintKeyCode("a", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.MintKeyCode("a", nil); !errors.Is(err, ErrFull) {
		t.Fatalf("257th: %v", err)
	}
	c.add(61 * time.Second)
	if _, err := st.MintKeyCode("a", nil); err != nil {
		t.Fatalf("expired codes should free room: %v", err)
	}
}

func TestSessionIDsUnique(t *testing.T) {
	c := newClock()
	st := New(c.now)
	seen := map[string]bool{}
	for i := 0; i < 10000; i++ {
		s, err := st.Open(sess("p"))
		if err != nil {
			// Free room without breaking the sequence.
			st.End(firstID(st), "revoked")
			i--
			continue
		}
		if len(s.ID) != 43 || seen[s.ID] {
			t.Fatalf("bad or duplicate id %q", s.ID)
		}
		seen[s.ID] = true
	}
}

func firstID(st *Store) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	for id := range st.sessions {
		return id
	}
	return ""
}

func TestListIsLiveOldestFirstAndRefreshesNothing(t *testing.T) {
	c := newClock()
	st := New(c.now)
	a, _ := st.Open(sess("a"))
	c.add(time.Minute)
	b, _ := st.Open(sess("b"))
	if l := st.List(); len(l) != 2 || l[0].ID != a.ID || l[1].ID != b.ID {
		t.Fatalf("%+v", l)
	}
	c.add(29 * time.Minute)
	if l := st.List(); len(l) != 2 {
		t.Fatalf("a at 30 minutes idle is still alive: %+v", l)
	}
	c.add(2 * time.Second)
	if l := st.List(); len(l) != 1 || l[0].ID != b.ID {
		t.Fatalf("List refreshed a, or listed it idle: %+v", l)
	}
}

func TestLiveRefreshesNothing(t *testing.T) {
	c := newClock()
	st := New(c.now)
	s, _ := st.Open(sess("a"))
	c.add(29 * time.Minute)
	if !st.Live(s.ID) || st.Live("nope") {
		t.Fatal("live")
	}
	c.add(2 * time.Minute)
	if st.Live(s.ID) {
		t.Fatal("Live refreshed the session, or an idle one is live")
	}
}

// A session is usable only through the path that opened it: through another
// it is unknown (not refreshed), and signing out through another leaves it.
func TestSessionBoundToItsPath(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	st := New(func() time.Time { return now })
	s, err := st.Open(Session{Principal: "alice", Method: "key", Via: "relay:a"})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(IdleLimit / 2)
	for _, via := range []string{"socket", "relay:b", "", "relay:A"} {
		if _, ok := st.Get(s.ID, via); ok {
			t.Fatal("used through", via)
		}
		if _, ok := st.SignOut(s.ID, via); ok {
			t.Fatal("signed out through", via)
		}
	}
	if got, ok := st.Get(s.ID, "relay:a"); !ok || got.Via != "relay:a" {
		t.Fatal("the opening path", got, ok)
	}
	now = now.Add(IdleLimit / 2)
	if _, ok := st.SignOut(s.ID, "relay:a"); !ok || st.Live(s.ID) {
		t.Fatal("sign-out through the opening path")
	}
	// A use through another path does not keep the session alive.
	c, _ := st.Open(Session{Principal: "alice", Method: "key", Via: "socket"})
	now = now.Add(IdleLimit - time.Minute)
	st.Get(c.ID, "relay:a")
	now = now.Add(2 * time.Minute)
	if _, ok := st.Get(c.ID, "socket"); ok {
		t.Fatal("refreshed through another path")
	}
}
