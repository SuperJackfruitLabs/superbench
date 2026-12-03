package webdoor_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// Review Focus 1: a host whose key fingerprint differs from the pinned one
// is never sent a request or a token: the handshake ends before the client
// authenticates, so the door never sees the relay key, no relay row starts
// and no handler runs. The refusal is logged by host name only, and the
// host stays refused (no trust on first use) through its backoff.
func TestPinnedHostKey(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	var logs bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(orig) })
	other := newKey(t).fp
	for _, pinned := range []string{other, "", "SHA256:"} {
		p := webdoor.New(k.signer, []webdoor.Host{{Name: "a", Door: r.addr, HostKey: pinned}}, nil)
		before := r.listener.n.Load()
		for range 2 {
			if _, err := p.Do(context.Background(), "a", request("secret-token")); !errors.Is(err, webdoor.ErrHostKey) {
				t.Fatalf("pinned %q: %v, want ErrHostKey", pinned, err)
			}
		}
		if n := r.listener.n.Load() - before; n != 1 {
			t.Fatalf("pinned %q: %d connections, want 1 (then backoff)", pinned, n)
		}
		_ = p.Close()
	}
	if calls := r.handler.calls(); len(calls) != 0 {
		t.Fatalf("handler ran for a mispinned host: %v", calls)
	}
	if rows := r.audit.snapshot(); len(rows) != 0 {
		t.Fatalf("relay authenticated to a mispinned host: %+v", rows)
	}
	if r.credential.answers.Load() != 0 {
		t.Fatal("credential door answered")
	}
	out := logs.String()
	if !strings.Contains(out, "host a: host key does not match") {
		t.Fatalf("refusal not logged: %q", out)
	}
	real := r.host("a").HostKey
	for _, secret := range []string{other, real, strings.TrimPrefix(other, "SHA256:"), strings.TrimPrefix(real, "SHA256:"), "ssh-ed25519", "secret-token"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log carries key material or a request: %q", out)
		}
	}
	// The same door, pinned to its real key, answers.
	p := webdoor.New(k.signer, []webdoor.Host{r.host("a")}, nil)
	defer p.Close()
	mustDo(t, p, "a", "x", "front")
}

// One connection per host carries every request, each on its own channel;
// Close ends it cleanly.
func TestOneConnectionChannelPerRequest(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	p := webdoor.New(k.signer, []webdoor.Host{r.host("a")}, nil)
	for i := range 5 {
		mustDo(t, p, "a", strings.Repeat("s", i+1), "front")
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { mustDo(t, p, "a", "c", "front") })
	}
	wg.Wait()
	if n := r.listener.n.Load(); n != 1 {
		t.Fatalf("%d connections, want 1", n)
	}
	r.waitLen(t, 1)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	r.waitLen(t, 0)
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows := r.audit.snapshot()
		if len(rows) == 1 && rows[0].EndReason != "" {
			if rows[0].EndReason != "closed" || rows[0].Channels != 15 {
				t.Fatalf("row %+v, want closed with 15 channels", rows[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rows %+v", rows)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := p.Do(context.Background(), "a", request("x")); !errors.Is(err, webdoor.ErrUnreachable) {
		t.Fatalf("Do after Close: %v", err)
	}
	if _, err := p.Do(context.Background(), "nope", request("x")); !errors.Is(err, webdoor.ErrUnknownHost) {
		t.Fatalf("unknown host: %v", err)
	}
	if _, err := p.Do(context.Background(), "a", webproto.RelayRequest{Method: "POST", Path: "/v2/web/observe", Body: make([]byte, webproto.MaxBody+1)}); !errors.Is(err, webproto.ErrRelayFrame) {
		t.Fatalf("oversized request: %v", err)
	}
	if n := r.listener.n.Load(); n != 1 {
		t.Fatalf("%d connections after Close, want 1", n)
	}
}

// The client never holds more than MaxChannels channels open on a host: a
// request past the cap waits for a slot instead of being refused by the
// host.
func TestChannelCap(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.handler.gate = make(chan struct{})
	p := webdoor.New(k.signer, []webdoor.Host{r.host("a")}, nil)
	defer p.Close()
	const n = webdoor.MaxChannels + 1
	errs := make(chan error, n)
	for range n {
		go func() {
			reply, err := p.Do(context.Background(), "a", request("q"))
			if err == nil && reply.Status != 200 {
				err = errors.New("status " + string(reply.Body))
			}
			errs <- err
		}()
	}
	for range webdoor.MaxChannels {
		select {
		case <-r.handler.entered:
		case err := <-errs:
			t.Fatalf("request ended before the cap filled: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("cap not reached")
		}
	}
	select {
	case <-r.handler.entered:
		t.Fatal("a 17th channel reached the host")
	case err := <-errs:
		t.Fatalf("the 17th request ended: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	r.handler.gate <- struct{}{}
	select {
	case <-r.handler.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the queued request never reached the host")
	}
	close(r.handler.gate)
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if peak := r.handler.peak.Load(); peak != webdoor.MaxChannels {
		t.Fatalf("peak %d channels, want %d", peak, webdoor.MaxChannels)
	}
	if c := r.listener.n.Load(); c != 1 {
		t.Fatalf("%d connections, want 1", c)
	}
}

// A host that fails to connect is not dialled again before its backoff
// (5 s doubling to 60 s): requests meanwhile fail at once. A success resets
// the backoff.
func TestReconnectBackoff(t *testing.T) {
	k := newKey(t)
	r := newRig(t) // the key is not listed: authentication fails
	clk := &clock{t: time.Unix(1_000_000, 0)}
	p := webdoor.New(k.signer, []webdoor.Host{r.host("a")}, clk.now)
	defer p.Close()
	fail := func(dials int32) {
		t.Helper()
		start := time.Now()
		if _, err := p.Do(context.Background(), "a", request("x")); !errors.Is(err, webdoor.ErrUnreachable) {
			t.Fatalf("Do: %v, want ErrUnreachable", err)
		}
		if n := r.listener.n.Load(); n != dials {
			t.Fatalf("%d dials, want %d", n, dials)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("failure took %v", d)
		}
	}
	fail(1)
	fail(1)
	dials := int32(1)
	for _, wait := range []time.Duration{5, 10, 20, 40, 60, 60} {
		clk.add(wait*time.Second - time.Millisecond)
		fail(dials)
		clk.add(time.Millisecond)
		dials++
		fail(dials)
	}
	// Listed now: the next dial after the backoff connects.
	r.policy.Store(remotepolicy.Policy{Relays: []remotepolicy.Relay{k.relay("front")}})
	clk.add(59 * time.Second)
	fail(dials)
	clk.add(time.Second)
	mustDo(t, p, "a", "x", "front")
	dials++
	// Dropped by the host, then refused: the backoff starts again at 5 s.
	r.policy.Store(remotepolicy.Policy{})
	r.relay.Sweep()
	r.waitLen(t, 0)
	dials++
	fail(dials)
	clk.add(5 * time.Second)
	dials++
	fail(dials)
}

// A connection the host closed is replaced on the next request, which
// succeeds.
func TestReconnectAfterHostClosed(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	p := webdoor.New(k.signer, []webdoor.Host{r.host("a")}, nil)
	defer p.Close()
	mustDo(t, p, "a", "x", "front")
	r.policy.Store(remotepolicy.Policy{Relays: []remotepolicy.Relay{k.relay("front2")}})
	r.relay.Sweep()
	r.waitLen(t, 0)
	mustDo(t, p, "a", "y", "front2")
	if n := r.listener.n.Load(); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
}

// A door that accepts TCP but never speaks SSH fails within the connect
// timeout; a request the host does not answer fails within the request
// timeout, stops the host's handler, and leaves the connection in use.
func TestTimeouts(t *testing.T) {
	defer webdoor.SetTimeouts(200*time.Millisecond, 600*time.Millisecond)()
	t.Run("connect", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		var held []net.Conn
		var mu sync.Mutex
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				mu.Lock()
				held = append(held, c)
				mu.Unlock()
			}
		}()
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			for _, c := range held {
				_ = c.Close()
			}
		}()
		p := webdoor.New(newKey(t).signer, []webdoor.Host{{Name: "a", Door: l.Addr().String(), HostKey: newKey(t).fp}}, nil)
		defer p.Close()
		start := time.Now()
		if _, err := p.Do(context.Background(), "a", request("x")); !errors.Is(err, webdoor.ErrUnreachable) {
			t.Fatalf("Do: %v", err)
		}
		if d := time.Since(start); d < 150*time.Millisecond || d > 550*time.Millisecond {
			t.Fatalf("connect failed after %v, want about 200ms", d)
		}
	})
	t.Run("request", func(t *testing.T) {
		k := newKey(t)
		r := newRig(t, k.relay("front"))
		r.handler.gate = make(chan struct{})
		p := webdoor.New(k.signer, []webdoor.Host{r.host("a")}, nil)
		defer p.Close()
		start := time.Now()
		if _, err := p.Do(context.Background(), "a", request("x")); !errors.Is(err, webdoor.ErrUnreachable) {
			t.Fatalf("Do: %v", err)
		}
		if d := time.Since(start); d < 500*time.Millisecond || d > 2*time.Second {
			t.Fatalf("request failed after %v, want about 600ms", d)
		}
		deadline := time.Now().Add(3 * time.Second)
		for r.handler.active.Load() != 0 {
			if time.Now().After(deadline) {
				t.Fatal("the host's handler did not stop")
			}
			time.Sleep(5 * time.Millisecond)
		}
		r.handler.mu.Lock()
		r.handler.gate = nil
		r.handler.mu.Unlock()
		time.Sleep(300 * time.Millisecond) // past the probe
		mustDo(t, p, "a", "y", "front")
		if n := r.listener.n.Load(); n != 1 {
			t.Fatalf("%d connections, want 1", n)
		}
	})
}

// The client answers the host's keepalive requests, authenticates as the
// credential user and refuses every channel the host opens.
func TestAnswersKeepalive(t *testing.T) {
	f := newFake(t)
	p := webdoor.New(f.client.signer, []webdoor.Host{f.host()}, nil)
	defer p.Close()
	if reply, err := p.Do(context.Background(), "a", request("ping")); err != nil || string(reply.Body) != "ping" {
		t.Fatalf("Do: %+v %v", reply, err)
	}
	sc := <-f.conns
	if sc.User() != "credential" {
		t.Fatalf("user %q", sc.User())
	}
	for range 3 {
		done := make(chan error, 1)
		go func() {
			_, _, err := sc.SendRequest("keepalive@openssh.com", true, nil)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("keepalive: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("keepalive unanswered")
		}
	}
	if _, _, err := sc.OpenChannel("session", nil); err == nil {
		t.Fatal("the client accepted a channel from the host")
	}
}

// The cap is the client's own: a door that would accept any number of
// channels still never has more than MaxChannels requests from it at once.
func TestChannelCapClientSide(t *testing.T) {
	f := newFake(t)
	f.gate = make(chan struct{})
	p := webdoor.New(f.client.signer, []webdoor.Host{f.host()}, nil)
	defer p.Close()
	const n = webdoor.MaxChannels + 4
	errs := make(chan error, n)
	for range n {
		go func() {
			_, err := p.Do(context.Background(), "a", request("q"))
			errs <- err
		}()
	}
	for range webdoor.MaxChannels {
		select {
		case <-f.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("cap not reached")
		}
	}
	select {
	case <-f.entered:
		t.Fatalf("more than %d channels reached the door", webdoor.MaxChannels)
	case <-time.After(300 * time.Millisecond):
	}
	close(f.gate)
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if peak := f.peak.Load(); peak != webdoor.MaxChannels {
		t.Fatalf("peak %d, want %d", peak, webdoor.MaxChannels)
	}
}
