package remotehost

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
)

// hostFixture is a host meeting every requirement, under one temporary
// directory: its own /var/tmp, /dev/shm and shared scratch, and roots
// outside them.
func hostFixture(t *testing.T) (Host, bench.Store) {
	t.Helper()
	base := t.TempDir()
	h := Host{VarTmp: filepath.Join(base, "var-tmp"), DevShm: filepath.Join(base, "dev-shm"), MountSetattr: func() error { return nil }}
	h.Shared = []string{filepath.Join(base, "tmp"), h.VarTmp, h.DevShm}
	for _, d := range h.Shared {
		if err := os.Mkdir(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	return h, bench.Store{State: filepath.Join(base, "srv", "state"), Data: filepath.Join(base, "srv", "data")}
}

func refusedFor(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, ErrHost) || !strings.Contains(err.Error(), want) {
		t.Fatalf("want a refusal naming %q, got %v", want, err)
	}
}

func TestHostMeetingEveryRequirementIsAccepted(t *testing.T) {
	h, store := hostFixture(t)
	if err := h.Check(store); err != nil {
		t.Fatal(err)
	}
}

func TestHostWithoutMountSetattrIsRefused(t *testing.T) {
	h, store := hostFixture(t)
	h.MountSetattr = func() error { return syscall.ENOSYS }
	refusedFor(t, h.Check(store), "mount_setattr")
}

func TestHostWithSymlinkedVarTmpIsRefused(t *testing.T) {
	h, store := hostFixture(t)
	real := h.VarTmp + "-real"
	if err := os.Rename(h.VarTmp, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, h.VarTmp); err != nil {
		t.Fatal(err)
	}
	refusedFor(t, h.Check(store), h.VarTmp+" must be a directory, not a symlink")
	if err := os.Remove(h.VarTmp); err != nil {
		t.Fatal(err)
	}
	refusedFor(t, h.Check(store), h.VarTmp) // missing entirely
}

func TestHostWithoutDevShmIsRefused(t *testing.T) {
	h, store := hostFixture(t)
	if err := os.Remove(h.DevShm); err != nil {
		t.Fatal(err)
	}
	refusedFor(t, h.Check(store), h.DevShm+" must exist")
}

func TestRootsUnderSharedScratchAreRefused(t *testing.T) {
	h, store := hostFixture(t)
	for _, shared := range h.Shared {
		for _, under := range []string{shared, filepath.Join(shared, "superbench", "x")} {
			s := store
			s.Data = under
			refusedFor(t, h.Check(s), "data root "+under+" must not be under "+shared)
			s = store
			s.State = under
			refusedFor(t, h.Check(s), "state root "+under+" must not be under "+shared)
		}
	}
	// A sibling that only shares a prefix is not under it.
	s := store
	s.Data = h.Shared[0] + "-data"
	if err := h.Check(s); err != nil {
		t.Fatal("prefix sibling refused:", err)
	}
}
