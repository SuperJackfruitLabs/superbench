//go:build linux

package remoteaccess

import (
	"net/netip"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// Ruling R6: relay keys reach the relay path on the fleet listener only. On
// the public listener, with everything on, a relay key is a key the list
// does not name: refused (no issuer, so OIDC takes no unlisted key), no
// relay row, and each refusal a failed authentication that blocks the
// source. The fleet listener still serves it.
func TestRelayKeyRefusedOnPublicListener(t *testing.T) {
	front := newClient(t)
	public := "127.0.0.1:" + freePort(t)
	on := relayOn
	on.RemotePublic, on.RemotePublicAddress = true, netip.MustParseAddrPort(public)
	f := relayFixture(t, on, front)
	f.access.listener.Close()
	f.access.listener = nil
	f.serve(t)
	fleet := f.addr
	f.addr = public
	for i := 0; i < remotelimit.MaxFailures; i++ {
		if c, err := f.relayDial(front); err == nil {
			_ = c.Close()
			t.Fatalf("relay key authenticated on the public listener (attempt %d)", i+1)
		}
	}
	// The server counts a failure just after it closes, so the block may
	// land a few attempts late.
	blocked := false
	for i := 0; i < 3 && !blocked; i++ {
		blocked = !greeted(t, public)
	}
	if !blocked {
		t.Fatal("public listener did not count the relay key's refusals")
	}
	m, err := remotestate.ForStore(f.ops.Store, f.scopes)
	if err != nil {
		t.Fatal(err)
	}
	if rows := relayRows(t, m); len(rows) != 0 {
		t.Fatal("relay rows from the public listener", rows)
	}
	f.addr = fleet
	c, err := f.relayDial(front)
	if err != nil {
		t.Fatal("relay key on the fleet listener", err)
	}
	_ = c.Close()
}
