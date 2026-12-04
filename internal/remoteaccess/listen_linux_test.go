package remoteaccess

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotehost"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// absent4 is a documentation address (RFC 5737): no host carries it, so it
// stands in for a tailnet address not yet up.
var absent4 = netip.MustParseAddr("192.0.2.77")

func requireNonlocalBindOff(t *testing.T) {
	t.Helper()
	// A host that allows every non-local bind would pass without freebind.
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_nonlocal_bind"); err == nil && strings.TrimSpace(string(b)) != "0" {
		t.Fatalf("net.ipv4.ip_nonlocal_bind is %q; this test needs it off", strings.TrimSpace(string(b)))
	}
}

// Serve itself starts on an address the host does not carry yet, and opens
// the routes, instead of failing the start.
func TestServeStartsBeforeTheAddressExists(t *testing.T) {
	requireNonlocalBindOff(t)
	f := newFixture(t, "card")
	f.access.listener = nil
	probe, err := remotehost.ListenOn(context.Background(), netip.AddrPortFrom(absent4, 0))
	if err != nil {
		t.Fatal(err)
	}
	f.access.address = probe.Addr().(*net.TCPAddr).AddrPort()
	probe.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.access.Serve(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, _ := f.route(t, reader, "/v2/remote/status", remoteproto.StatusRequest{Version: remoteproto.Version, Operation: remoteproto.OperationStatus})
		if code == http.StatusOK {
			break
		}
		select {
		case err := <-done:
			cancel()
			t.Fatal("Serve failed on an address not yet up:", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("routes never opened")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
