package remoteaccess

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
)

// Serve refuses a host missing a requirement before it opens the key
// directory, and closes its listener, so benchd does not start.
func TestServeRefusesAHostMissingARequirement(t *testing.T) {
	h := meetsRequirements()
	h.MountSetattr = func() error { return syscall.ENOSYS }
	root := t.TempDir()
	store := bench.Store{State: filepath.Join(root, "state"), Data: filepath.Join(root, "data")}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(store, activation.Switches{RemoteAccess: true, FreshPayload: true, RemoteFleetAddress: netip.MustParseAddrPort(l.Addr().String())}, nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	a.listener, a.host = l, h
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.Serve(ctx); !errors.Is(err, ErrHost) || !strings.Contains(err.Error(), "mount_setattr") {
		t.Fatalf("want a refusal naming mount_setattr, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(store.State, "remote")); !os.IsNotExist(err) {
		t.Fatal("key directory created on a refused host", err)
	}
	if c, err := net.Dial("tcp", l.Addr().String()); err == nil {
		c.Close()
		t.Fatal("listener left open on a refused host")
	}
}
