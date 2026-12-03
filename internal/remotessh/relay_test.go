package remotessh

import (
	"context"
	"net/netip"
	"testing"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// oneRelay lists a single relay key and serves nothing.
type oneRelay struct{ r remotepolicy.Relay }

func (o oneRelay) Lookup(fp string) (remotepolicy.Relay, bool) { return o.r, fp == o.r.Fingerprint }
func (oneRelay) Serve(context.Context, *ssh.ServerConn, <-chan ssh.NewChannel, <-chan *ssh.Request, remotepolicy.Relay, netip.Addr) {
}
func (oneRelay) Sweep() {}

// A relay key authenticates on the fleet listener only: even with a Relay
// set, the public listener treats it as no relay's.
func TestRelayKeyNeverOnPublic(t *testing.T) {
	r := remotepolicy.Relay{Name: "front", Fingerprint: "SHA256:front"}
	c := Config{Relay: oneRelay{r}}
	if p, ok := c.relayKey(r.Fingerprint); !ok || p.ExtraData[relayIdentityKey{}] != r {
		t.Fatal("fleet listener refused the relay key")
	}
	if _, ok := c.relayKey("SHA256:other"); ok {
		t.Fatal("unlisted key taken as a relay")
	}
	c.Public = true
	if p, ok := c.relayKey(r.Fingerprint); ok || p != nil {
		t.Fatal("public listener took a relay key")
	}
}
