package remoterelay_test

import (
	"bytes"
	"encoding/binary"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoterelay"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// Review Focus 1: a relay key gets the superbench-web subsystem on the
// credential user and nothing else: no exec, shell, pty, env, agent or X11
// forwarding, SFTP or another subsystem, no second request on a channel, no
// other channel type, no global request, no other user, and never the
// credential door's answer.
func TestRelayKeyOnlyGetsTheSubsystem(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.serve(t)
	c := r.dial(t, k, 1)
	refused := []struct {
		kind    string
		payload []byte
	}{
		{"exec", ssh.Marshal(struct{ Command string }{"oidc_credential"})},
		{"shell", nil},
		{"pty-req", ssh.Marshal(struct {
			Term          string
			Cols, Rows    uint32
			Width, Height uint32
			Modes         string
		}{"xterm", 80, 24, 0, 0, ""})},
		{"env", ssh.Marshal(struct{ Name, Value string }{"LANG", "C"})},
		{"auth-agent-req@openssh.com", nil},
		{"x11-req", ssh.Marshal(struct {
			Single        bool
			Proto, Cookie string
			Screen        uint32
		}{false, "MIT-MAGIC-COOKIE-1", "00", 0})},
		{"subsystem", ssh.Marshal(struct{ Name string }{"sftp"})},
		{"subsystem", ssh.Marshal(struct{ Name string }{webproto.RelaySubsystem + " "})},
	}
	for _, x := range refused {
		ch, reqs, err := c.OpenChannel("session", nil)
		if err != nil {
			t.Fatal(x.kind, err)
		}
		go ssh.DiscardRequests(reqs)
		if ok, err := ch.SendRequest(x.kind, true, x.payload); ok || err != nil {
			t.Fatal(x.kind, "granted", ok, err)
		}
		// Once refused, the channel never gets the subsystem either.
		if ok, _ := ch.SendRequest("subsystem", true, subsystem); ok {
			t.Fatal(x.kind, "then subsystem granted")
		}
		_ = ch.Close()
	}
	// A granted subsystem is the channel's only grant.
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(reqs)
	if ok, err := ch.SendRequest("subsystem", true, subsystem); !ok || err != nil {
		t.Fatal("subsystem", ok, err)
	}
	if ok, _ := ch.SendRequest("exec", true, ssh.Marshal(struct{ Command string }{"id"})); ok {
		t.Fatal("exec after the subsystem granted")
	}
	_ = ch.Close()
	for _, kind := range []string{"direct-tcpip", "direct-streamlocal@openssh.com", "x11", "auth-agent@openssh.com"} {
		if _, _, err := c.OpenChannel(kind, nil); rejection(err) != ssh.Prohibited {
			t.Fatal(kind, err)
		}
	}
	if ok, _, _ := c.SendRequest("tcpip-forward", true, ssh.Marshal(struct {
		Addr string
		Port uint32
	}{"127.0.0.1", 0})); ok {
		t.Fatal("tcpip-forward granted")
	}
	if _, err := r.dialAs(remoteca.Principal("0123456789abcdef0123456789abcdef"), k); err == nil {
		t.Fatal("relay key authenticated as a bench user")
	}
	mustAsk(t, c, "hello", "front")
	if got := r.handler.seen(); !slices.Equal(got, []string{"front"}) {
		t.Fatal("handler calls", got)
	}
	if n := r.door.answered(); n != 0 {
		t.Fatal("credential door answered a relay key", n)
	}
}

// Review Focus 2: removing a relay from the policy closes its connections
// within a sweep, a request in its handler included, and leaves other
// relays' connections open; a key now listed under another name is gone too.
func TestReloadClosesRelay(t *testing.T) {
	a, b, c := newKey(t), newKey(t), newKey(t)
	r := newRig(t, a.relay("front-a"), b.relay("front-b"), c.relay("front-c"))
	r.serve(t)
	ca := r.dial(t, a, 1)
	cb := r.dial(t, b, 2)
	cc := r.dial(t, c, 3)
	r.handler.mu.Lock()
	r.handler.block = true
	r.handler.mu.Unlock()
	go func() { _, _ = ask(ca, "slow") }()
	select {
	case <-r.handler.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handler not entered")
	}
	r.handler.mu.Lock()
	r.handler.block = false
	r.handler.mu.Unlock()
	// front-a is removed; c's key now names another relay.
	r.policy.Store(remotepolicy.Policy{Relays: []remotepolicy.Relay{b.relay("front-b"), c.relay("front-renamed")}})
	reloaded := time.Now()
	if !closedWithin(ca, remoterelay.RequestTimeout) || !closedWithin(cc, remoterelay.RequestTimeout) {
		t.Fatal("removed relays still connected")
	}
	if took := time.Since(reloaded); took > 1500*time.Millisecond {
		t.Fatal("closed after", took)
	}
	select {
	case <-r.handler.ended:
	case <-time.After(time.Second):
		t.Fatal("handler context did not end")
	}
	r.audit.waitRow(t, 1, "revoked")
	r.audit.waitRow(t, 3, "revoked")
	r.waitLen(t, 1)
	mustAsk(t, cb, "still", "front-b")
}

// Review Focus 4: a fifth relay connection, a third from one key and a
// seventeenth channel are refused while the others keep working, and relay
// connections take none of the credential door's slots.
func TestRelayLimits(t *testing.T) {
	a, b, c, listed := newKey(t), newKey(t), newKey(t), newKey(t)
	r := newRig(t, a.relay("front-a"), b.relay("front-b"), c.relay("front-c"))
	r.door.listed[listed.fp] = true
	r.serve(t)
	a1 := r.dial(t, a, 1)
	a2 := r.dial(t, a, 2)
	third := r.dial(t, a, 2)
	if !closedWithin(third, 3*time.Second) {
		t.Fatal("third connection from one key served")
	}
	r.audit.waitRow(t, 3, "limit")
	b1 := r.dial(t, b, 3)
	r.dial(t, b, 4)
	fifth := r.dial(t, c, 4)
	if !closedWithin(fifth, 3*time.Second) {
		t.Fatal("fifth relay connection served")
	}
	r.audit.waitRow(t, 6, "limit")
	for _, x := range []*ssh.Client{a1, a2, b1} {
		mustAsk(t, x, "ok", map[*ssh.Client]string{a1: "front-a", a2: "front-a", b1: "front-b"}[x])
	}
	// Sixteen open channels, then the seventeenth is refused.
	var held []ssh.Channel
	for i := range remoterelay.MaxRelayChannels {
		ch, reqs, err := a1.OpenChannel("session", nil)
		if err != nil {
			t.Fatal("channel", i, err)
		}
		go ssh.DiscardRequests(reqs)
		held = append(held, ch)
	}
	if _, _, err := a1.OpenChannel("session", nil); rejection(err) != ssh.ResourceShortage {
		t.Fatal("seventeenth channel", err)
	}
	mustAsk(t, a2, "other", "front-a")
	_ = held[0].Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := ask(a1, "freed"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a freed channel slot was not reusable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Every credential slot is still free for listed keys.
	for i := range 8 {
		d, err := r.dialAs("credential", listed)
		if err != nil {
			t.Fatal("door", i, err)
		}
		t.Cleanup(func() { _ = d.Close() })
		if _, _, err := d.OpenChannel("session", nil); err != nil {
			t.Fatal("door channel", i, err)
		}
	}
}

// Review Focus 5: with OIDC on, a key no relay entry names authenticates on
// the credential user as an unlisted key and never gets the subsystem.
func TestUnlistedKeyNoSubsystem(t *testing.T) {
	relay, stranger := newKey(t), newKey(t)
	r := newRig(t, relay.relay("front"))
	r.door.oidc = true
	r.serve(t)
	c, err := r.dialAs("credential", stranger)
	if err != nil {
		t.Fatal("unlisted key with OIDC on", err)
	}
	defer c.Close()
	if _, err := ask(c, "x"); err == nil {
		t.Fatal("unlisted key got the subsystem")
	}
	if r.relay.Len() != 0 || len(r.audit.snapshot()) != 0 || len(r.handler.seen()) != 0 {
		t.Fatal("unlisted key reached the relay path")
	}
}

// The relay path off (Relay nil, as with web_relay or remote_keys off):
// a relay key is refused like an unlisted key, and with OIDC on it is an
// unlisted key, which gets no subsystem.
func TestRelayPathOffRefusesRelayKey(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.cfg.Relay = nil
	r.serve(t)
	if c, err := r.dialAs("credential", k); err == nil {
		_ = c.Close()
		t.Fatal("relay key authenticated with the relay path off")
	}
	r.door.mu.Lock()
	r.door.oidc = true
	r.door.mu.Unlock()
	c, err := r.dialAs("credential", k)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := ask(c, "x"); err == nil {
		t.Fatal("relay key got the subsystem with the relay path off")
	}
	if len(r.audit.snapshot()) != 0 || len(r.handler.seen()) != 0 {
		t.Fatal("relay path reached")
	}
}

// One audit row per connection: the relay, its key's fingerprint, the
// source address, the channels it opened and why it ended. A connection
// whose row cannot be written is not served.
func TestRelayConnAudited(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.serve(t)
	c := r.dial(t, k, 1)
	for _, body := range []string{"one", "two", "three"} {
		mustAsk(t, c, body, "front")
	}
	_ = c.Close()
	row := r.audit.waitRow(t, 1, "closed")
	if row.Relay != "front" || row.Fingerprint != k.fp || row.Source != "127.0.0.1" || row.Channels != 3 || row.StartedAt.IsZero() {
		t.Fatalf("row %+v", row)
	}
	r.audit.mu.Lock()
	r.audit.fail = true
	r.audit.mu.Unlock()
	refused, err := r.dialAs("credential", k)
	if err != nil {
		t.Fatal(err)
	}
	defer refused.Close()
	if !closedWithin(refused, 3*time.Second) {
		t.Fatal("served without an audit row")
	}
	if n := len(r.audit.snapshot()); n != 1 || len(r.handler.seen()) != 3 {
		t.Fatal("rows", n, "calls", r.handler.seen())
	}
}

// Connections lists an open connection as its audit row reads now, with the
// channels opened so far and never the key, and drops it once it closed.
func TestConnectionsListsOpenRelays(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.serve(t)
	if got := r.relay.Connections(); got == nil || len(got) != 0 {
		t.Fatal("before dialing", got)
	}
	c := r.dial(t, k, 1)
	mustAsk(t, c, "one", "front")
	mustAsk(t, c, "two", "front")
	got := r.relay.Connections()
	if len(got) != 1 || got[0].Relay != "front" || got[0].Fingerprint != k.fp || got[0].Source != "127.0.0.1" || got[0].Channels != 2 || got[0].StartedAt.IsZero() || got[0].EndReason != "" {
		t.Fatalf("open %+v", got)
	}
	_ = c.Close()
	r.audit.waitRow(t, 1, "closed")
	r.waitLen(t, 0)
	if got := r.relay.Connections(); len(got) != 0 {
		t.Fatal("after close", got)
	}
}

// Review Focus 3: a request the framing refuses (undecodable, another path,
// a method the path does not serve, a bad header value, a header outside the
// allow-list, a body over webproto.MaxBody) is answered 400 and never reaches
// the handler; a well-formed request on the same connection does.
func TestSubsystemRefusesBeforeHandler(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.serve(t)
	c := r.dial(t, k, 1)
	frame := func(msg *bytes.Buffer, b []byte) {
		_ = binary.Write(msg, binary.BigEndian, uint32(len(b)))
		msg.Write(b)
	}
	config := `{"method":"POST","path":"/v2/web/config","headers":{}}`
	for _, m := range []struct{ header, body string }{
		{`{}`, ""},
		{`{"method":"POST","path":"/v2/remote/status","headers":{}}`, ""},
		{`{"method":"POST","path":"/v2/web/","headers":{}}`, ""},
		{`{"method":"GET","path":"/v2/web/config","headers":{}}`, ""},
		{`{"method":"POST","path":"/v2/web/observe","headers":{"Superbench-Web-Session":"not-a-handle"}}`, ""},
		{`{"method":"POST","path":"/v2/web/sessions","headers":{"Superbench-Web-Source":"localhost"}}`, ""},
		{`{"method":"POST","path":"/v2/web/config","headers":{"Cookie":"x"}}`, ""},
		{`{"method":"POST","path":"/v2/web/config","headers":{"Superbench-Web-Relay":"front"}}`, ""},
		{config, strings.Repeat("x", webproto.MaxBody+1)},
	} {
		ch, reqs, err := c.OpenChannel("session", nil)
		if err != nil {
			t.Fatal(err)
		}
		go ssh.DiscardRequests(reqs)
		if ok, _ := ch.SendRequest("subsystem", true, subsystem); !ok {
			t.Fatal("subsystem refused")
		}
		var msg bytes.Buffer
		frame(&msg, []byte(m.header))
		frame(&msg, []byte(m.body))
		go func() {
			_, _ = ch.Write(msg.Bytes())
			_ = ch.CloseWrite()
		}()
		reply, err := webproto.ReadRelayReply(ch)
		if err != nil || reply.Status != 400 || len(r.handler.seen()) != 0 {
			t.Fatal(m.header, len(m.body), reply, err, r.handler.seen())
		}
		_ = ch.Close()
	}
	if reply, err := ask(c, strings.Repeat("x", webproto.MaxBody)); err != nil || reply.Status != 200 || len(r.handler.seen()) != 1 {
		t.Fatal("a well-formed request", reply.Status, err, r.handler.seen())
	}
}

// A front that closes a channel while its request is in the handler ends
// the handler's context; the connection and its other channels stay.
func TestClosedChannelStopsHandler(t *testing.T) {
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.serve(t)
	c := r.dial(t, k, 1)
	r.handler.mu.Lock()
	r.handler.block = true
	r.handler.mu.Unlock()
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(reqs)
	if ok, _ := ch.SendRequest("subsystem", true, subsystem); !ok {
		t.Fatal("subsystem refused")
	}
	if err := webproto.WriteRelayRequest(ch, webproto.RelayRequest{Method: "POST", Path: "/v2/web/config"}); err != nil {
		t.Fatal(err)
	}
	_ = ch.CloseWrite()
	select {
	case <-r.handler.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handler not entered")
	}
	r.handler.mu.Lock()
	r.handler.block = false
	r.handler.mu.Unlock()
	_ = ch.Close()
	select {
	case <-r.handler.ended:
	case <-time.After(time.Second):
		t.Fatal("handler context did not end with its channel")
	}
	mustAsk(t, c, "still", "front")
	if n := r.relay.Len(); n != 1 {
		t.Fatal("connections", n)
	}
}

// The host's keepalive closes ("closed") a connection whose peer stopped
// answering, freeing its slot, and leaves an answering peer connected.
func TestRelayKeepaliveClosesHalfOpenPeer(t *testing.T) {
	t.Cleanup(remoterelay.SetKeepalive(50 * time.Millisecond))
	live, silent := newKey(t), newKey(t)
	r := newRig(t, live.relay("front-live"), silent.relay("front-silent"))
	r.serve(t)
	c := r.dial(t, live, 1)
	nc, err := net.Dial("tcp", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	// The silent peer never reads its global requests, so it never replies.
	cfg := &ssh.ClientConfig{User: "credential", Auth: []ssh.AuthMethod{ssh.PublicKeys(silent.signer)}, HostKeyCallback: ssh.FixedHostKey(r.auth.HostSigner().PublicKey()), Timeout: 5 * time.Second}
	sc, _, _, err := ssh.NewClientConn(nc, r.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	r.waitLen(t, 2)
	r.audit.waitRow(t, 2, "closed")
	r.waitLen(t, 1)
	time.Sleep(300 * time.Millisecond)
	mustAsk(t, c, "alive", "front-live")
	if rows := r.audit.snapshot(); rows[0].EndReason != "" {
		t.Fatal("answering peer closed", rows[0])
	}
}

// A row whose end cannot be recorded is logged in fixed words, without the
// relay's key or fingerprint.
func TestRelayEndFailureLogged(t *testing.T) {
	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	k := newKey(t)
	r := newRig(t, k.relay("front"))
	r.audit.failEnd = true
	r.serve(t)
	c := r.dial(t, k, 1)
	_ = c.Close()
	r.waitLen(t, 0)
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(logged.String(), "remote relay: connection end not recorded") {
		if time.Now().After(deadline) {
			t.Fatalf("log %q", logged.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if text := logged.String(); strings.Contains(text, k.fp) || strings.Contains(text, "ssh-ed25519") {
		t.Fatal("key material logged", text)
	}
}
