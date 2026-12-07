package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteaccess"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/service"
)

// countNew replaces newRemote for one test and counts its calls.
func countNew(t *testing.T) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	real := newRemote
	newRemote = func(store bench.Store, s activation.Switches, operators, readers map[uint32]bool, relay uint32) (*remoteaccess.Access, error) {
		calls.Add(1)
		return real(store, s, operators, readers, relay)
	}
	t.Cleanup(func() { newRemote = real })
	return &calls
}

// benchd builds remote access only when activation enables it, and hands
// the server exactly that adapter; only then do supervised runs get a tap.
func TestRunBuildsRemoteAccessOnlyWhenOn(t *testing.T) {
	calls := countNew(t)
	output.Tap = nil
	t.Cleanup(func() { output.Tap = nil })
	c := daemonConfig(t, activation.Switches{})
	var got *service.Config
	serve := func(_ context.Context, config service.Config) error { got = &config; return nil }
	off := activation.Switches{FreshPayload: true, Cancellation: true}
	if err := run(daemonArgs(c), func() (activation.Switches, error) { return off, nil }, serve); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Remote != nil || calls.Load() != 0 || output.Tap != nil {
		t.Fatalf("off: remote %v, New called %d times", got, calls.Load())
	}
	on := off
	on.RemoteAccess, on.RemoteFleetAddress = true, netip.MustParseAddrPort("127.0.0.1:2222")
	if err := run(daemonArgs(c), func() (activation.Switches, error) { return on, nil }, serve); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Remote.(*remoteaccess.Access); !ok || calls.Load() != 1 || got.Activation != on || output.Tap == nil {
		t.Fatalf("on: remote %T, New called %d times", got.Remote, calls.Load())
	}
	if _, err := os.Lstat(filepath.Join(c.Store.State, "remote")); !os.IsNotExist(err) {
		t.Fatal("building remote access opened its key directory", err)
	}
}

// remote_access without fresh_payload refuses before any socket.
func TestBenchdRefusesRemoteWithoutFresh(t *testing.T) {
	c := daemonConfig(t, activation.Switches{})
	if err := c.Store.Migrate(); err != nil {
		t.Fatal(err)
	}
	load := func() (activation.Switches, error) {
		return activation.Switches{RemoteAccess: true, Cancellation: true, RemoteFleetAddress: netip.MustParseAddrPort("127.0.0.1:2222")}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := run(daemonArgs(c), load, func(_ context.Context, config service.Config) error { return service.Serve(ctx, config) })
	if err == nil || !strings.Contains(err.Error(), "remote_access requires fresh_payload") {
		t.Fatal("start not refused", err)
	}
	for _, p := range []string{c.Socket, filepath.Join(c.Store.State, "remote")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatal(p, "created before the refusal", err)
		}
	}
}

type fakeRemote struct {
	serve func(context.Context) error
}

func (fakeRemote) Route(w http.ResponseWriter, _ *http.Request, _ uint32, _ func(*http.Request) error) {
	w.WriteHeader(http.StatusTeapot)
}
func (f fakeRemote) Serve(ctx context.Context) error { return f.serve(ctx) }

// A remote failure stops benchd and is its error; a clean shutdown waits
// for the remote listener to finish before the server returns.
func TestServerRunsRemoteAccessForItsLifetime(t *testing.T) {
	c := daemonConfig(t, activation.Switches{})
	boom := errors.New("fleet address unavailable")
	c.Remote = fakeRemote{serve: func(context.Context) error { return boom }}
	done := make(chan error, 1)
	go func() { done <- service.Serve(context.Background(), c) }()
	select {
	case err := <-done:
		if !errors.Is(err, boom) {
			t.Fatal("remote failure", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("benchd kept running after its remote listener failed")
	}

	c = daemonConfig(t, activation.Switches{})
	var finished atomic.Bool
	started := make(chan struct{})
	c.Remote = fakeRemote{serve: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		time.Sleep(200 * time.Millisecond)
		finished.Store(true)
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- service.Serve(ctx, c) }()
	<-started
	cancel()
	if err := <-done; err != nil || !finished.Load() {
		t.Fatalf("shutdown returned %v before the remote finished (%t)", err, finished.Load())
	}
}

// web on without a relay uid, or with one that is an operator or reader,
// refuses to start before remote access is built; the uid reaches New.
func TestBenchdWebNeedsRelayUID(t *testing.T) {
	calls := countNew(t)
	t.Setenv("BENCHD_WEB_RELAY_UID", "")
	c := daemonConfig(t, activation.Switches{})
	serve := func(context.Context, service.Config) error { return nil }
	on := activation.Switches{FreshPayload: true, RemoteAccess: true, RemoteWatchers: true, RemoteKeys: true, Web: true,
		RemoteFleetAddress: netip.MustParseAddrPort("127.0.0.1:2222"), WebAddress: netip.MustParseAddrPort("127.0.0.1:8443")}
	load := func() (activation.Switches, error) { return on, nil }
	if err := run(daemonArgs(c), load, serve); err == nil || !strings.Contains(err.Error(), "--web-relay-uid") || calls.Load() != 0 {
		t.Fatal("web without a relay uid", err, calls.Load())
	}
	self := strconv.Itoa(os.Geteuid())
	if err := run(append(daemonArgs(c), "-web-relay-uid", self), load, serve); err == nil || !strings.Contains(err.Error(), "neither an operator") || calls.Load() != 0 {
		t.Fatal("operator as relay", err)
	}
	if err := run(append(daemonArgs(c), "-reader-uids", "4243", "-web-relay-uid", "4243"), load, serve); err == nil || calls.Load() != 0 {
		t.Fatal("reader as relay", err)
	}
	if err := run(append(daemonArgs(c), "-web-relay-uid", "x"), func() (activation.Switches, error) { return activation.Switches{}, nil }, serve); err == nil {
		t.Fatal("a relay uid that is not a uid")
	}
	t.Setenv("BENCHD_WEB_RELAY_UID", "4242")
	var relay uint32
	built := errors.New("built")
	newRemote = func(_ bench.Store, _ activation.Switches, _, _ map[uint32]bool, r uint32) (*remoteaccess.Access, error) {
		relay = r
		return nil, built
	}
	if err := run(daemonArgs(c), load, serve); !errors.Is(err, built) || relay != 4242 {
		t.Fatal("relay from the environment", err, relay)
	}
}

// The service hands /v2/web/ to remote access for any peer (only the relay
// uid gets past the web routes' own check); /v2/remote/ stays behind the
// peer check. Without remote access, /v2/web/ is the service's own: 404 for
// an operator, 403 for a stranger.
func TestWebRouteReachesRemoteForAnyPeer(t *testing.T) {
	post := func(c service.Config, path string) int {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- service.Serve(ctx, c) }()
		defer func() { cancel(); <-done }()
		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", c.Socket)
		}
		client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: dial}}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if response, err := client.Post("http://local"+path, "application/json", strings.NewReader("{}")); err == nil {
				response.Body.Close()
				return response.StatusCode
			}
		}
		t.Fatal("no answer")
		return 0
	}
	remote := fakeRemote{serve: func(ctx context.Context) error { <-ctx.Done(); return nil }}
	stranger := daemonConfig(t, activation.Switches{})
	stranger.Operators = map[uint32]bool{}
	stranger.Remote = remote
	status := daemonConfig(t, activation.Switches{})
	status.Operators, status.Remote = map[uint32]bool{}, remote
	off := daemonConfig(t, activation.Switches{})
	off.Operators = map[uint32]bool{}
	operator := daemonConfig(t, activation.Switches{})
	web, remoteStatus, offStranger, offOperator := post(stranger, "/v2/web/observe"), post(status, "/v2/remote/status"), post(off, "/v2/web/observe"), post(operator, "/v2/web/observe")
	if web != http.StatusTeapot || remoteStatus != 403 || offStranger != 403 || offOperator != 404 {
		t.Fatal("web", web, "remote status", remoteStatus, "off", offStranger, offOperator)
	}
}

// The relay uid is neither root nor benchd's own uid, even when neither is
// an operator or reader.
func TestWebRelayRefusesRootAndSelf(t *testing.T) {
	for _, uid := range []string{"0", strconv.Itoa(os.Getuid()), strconv.Itoa(os.Geteuid())} {
		if _, err := webRelay(uid, true, nil, nil); err == nil || !strings.Contains(err.Error(), "neither root nor") {
			t.Fatalf("relay uid %s accepted: %v", uid, err)
		}
		if _, err := webRelay(uid, false, nil, nil); err != nil {
			t.Fatalf("web off checked relay uid %s: %v", uid, err)
		}
	}
	if got, err := webRelay("4242", true, nil, nil); err != nil || got != 4242 {
		t.Fatal(got, err)
	}
}
