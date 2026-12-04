// Package remotehost is what remote access needs of the host before it opens
// anything: the deploy requirements every session relies on, the mount
// table check that decides whether watchers may be served, and the one
// exact-address listener.
package remotehost

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
)

// ErrHost is a host that lacks what a remote session needs. Serve refuses it
// before it opens the CA, the host key or the listener, so benchd does not
// start with a door that would refuse every session.
var ErrHost = errors.New("remote access deploy requirement not met")

// Host is what Serve checks before it opens anything. Every session mounts a
// private tmpfs over each of Shared and moves the bench with mount_setattr,
// so these are what payloadsession.Enter needs, checked once at start.
type Host struct {
	VarTmp, DevShm string
	Shared         []string
	// MountSetattr reports whether the kernel has mount_setattr (Linux 5.12).
	MountSetattr func() error
	// Mountinfo reads benchd's mount table, which every session's copies.
	Mountinfo func() ([]byte, error)
}

// Installed is the real host.
func Installed() Host {
	return Host{VarTmp: "/var/tmp", DevShm: "/dev/shm", Shared: []string{"/tmp", "/var/tmp", "/dev/shm"}, MountSetattr: probeMountSetattr, Mountinfo: func() ([]byte, error) { return os.ReadFile("/proc/self/mountinfo") }}
}

// Watchable says why watchers may not be served on this host, or "": a
// mount table it cannot read, or another mount that exposes the data root
// (dataRootAlias). Writers are unaffected.
func (h Host) Watchable(data string) string {
	if h.Mountinfo == nil {
		return "no mount table to check /proc/self/mountinfo against"
	}
	table, err := h.Mountinfo()
	if err == nil {
		var alias string
		if alias, err = dataRootAlias(table, data); err == nil && alias != "" {
			return fmt.Sprintf("%s is another mount of the data root's filesystem and shows %s outside it; remove it to serve watchers", alias, data)
		}
	}
	if err != nil {
		return fmt.Sprintf("cannot check /proc/self/mountinfo for another mount of the data root %s: %v", data, err)
	}
	return ""
}

// Check refuses, naming the first requirement the host misses.
func (h Host) Check(store bench.Store) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrHost}, args...)...)
	}
	if h.MountSetattr == nil {
		return refuse("no mount_setattr probe")
	}
	if err := h.MountSetattr(); err != nil {
		return refuse("the kernel lacks mount_setattr (Linux 5.12 or later): %v", err)
	}
	if info, err := os.Lstat(h.VarTmp); err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return refuse("%s must be a directory, not a symlink", h.VarTmp)
	}
	if info, err := os.Lstat(h.DevShm); err != nil || !info.IsDir() {
		return refuse("%s must exist as a directory", h.DevShm)
	}
	for _, root := range []struct{ name, path string }{{"data root", store.Data}, {"state root", store.State}} {
		for _, shared := range h.Shared {
			// Lexically, as Enter checks the policy's roots: a root at or
			// under shared scratch would vanish under a session's tmpfs.
			rel, err := filepath.Rel(shared, root.path)
			if err != nil || rel != ".." && !strings.HasPrefix(rel, "../") {
				return refuse("the %s %s must not be under %s", root.name, root.path, shared)
			}
		}
	}
	return nil
}
