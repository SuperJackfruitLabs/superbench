//go:build linux

package activation

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	directoryFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	leafFlags      = syscall.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
)

var fixedNames = []string{"etc", "superbench", "activation.json"}

// Load reads FixedPath. An absent file, or an absent /etc/superbench, yields the
// all-false defaults whatever its directories look like. A present file that
// fails any check refuses startup.
func Load() (Switches, error) { return load("/", fixedNames, 0) }

func load(base string, names []string, owner uint32) (Switches, error) {
	raw, err := readFixed(base, names, owner, MaxSize)
	if errors.Is(err, fs.ErrNotExist) {
		return Switches{}, nil
	}
	if err != nil {
		return Switches{}, err
	}
	return Parse(raw)
}

// ReadFixed reads another root-owned installed file at the absolute path with
// the checks Load applies to FixedPath, the file at most max bytes. A missing
// file or directory gives fs.ErrNotExist; every other failure wraps
// ErrActivation, an unsafe file with its own ErrFixed* error.
func ReadFixed(path string, max int) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, refuse("the fixed path must be absolute and clean")
	}
	return readFixed("/", strings.Split(path[1:], "/"), 0, max)
}

type leafIdentity struct {
	Device, Inode, Links uint64
	Mode, UID, GID       uint32
	Size                 int64
	Modified, Changed    syscall.Timespec
}

// interleave runs at the two points where a concurrent writer could change the
// file ("read") or rebind its name ("checked"); only tests replace it.
var interleave = func(point string) {}

// Every ancestor from the base is held open while the name is resolved, and
// symlinks are never followed. Only a present file needs trusted ancestors: then
// each held directory must be owned by the owner (root in production) without
// group or world write, like the installed payload policy and service registry.
// The checks read the held descriptors, so they cover the directories actually
// walked, not a later binding of their names. The leaf is checked before its
// ancestors, so each leaf refusal is visible under a test user's directory.
func readFixed(base string, names []string, owner uint32, max int) ([]byte, error) {
	fd, err := syscall.Open(base, directoryFlags, 0)
	if err != nil {
		return nil, refuse("open " + base + ": " + err.Error())
	}
	held := []*os.File{os.NewFile(uintptr(fd), base)}
	defer func() {
		for _, f := range held {
			_ = f.Close()
		}
	}()
	for _, name := range names[:len(names)-1] {
		fd, err = syscall.Openat(int(held[len(held)-1].Fd()), name, directoryFlags, 0)
		if errors.Is(err, syscall.ENOENT) {
			return nil, fs.ErrNotExist
		}
		if err != nil {
			return nil, openRefusal("open directory "+name, err)
		}
		held = append(held, os.NewFile(uintptr(fd), name))
	}
	parent, name := held[len(held)-1], names[len(names)-1]
	fd, err = syscall.Openat(int(parent.Fd()), name, leafFlags, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, openRefusal("open "+name, err)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	before, err := trustedLeaf(file, owner, max)
	if err != nil {
		return nil, err
	}
	for _, directory := range held {
		if err = trustedDirectory(directory, owner); err != nil {
			return nil, err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(file, int64(max)+1))
	if err != nil {
		return nil, refuse("read: " + err.Error())
	}
	interleave("read")
	after, err := trustedLeaf(file, owner, max)
	if err != nil || after != before || int64(len(raw)) != before.Size {
		return nil, refuse("file changed while it was read")
	}
	interleave("checked")
	// The name must still bind to the file that was read.
	fd, err = syscall.Openat(int(parent.Fd()), name, leafFlags, 0)
	if err != nil {
		return nil, refuse("file was replaced while it was read")
	}
	named := os.NewFile(uintptr(fd), name)
	namedID, err := trustedLeaf(named, owner, max)
	_ = named.Close()
	if err != nil || namedID != before {
		return nil, refuse("file was replaced while it was read")
	}
	return raw, nil
}

// openRefusal names a symlink (O_NOFOLLOW gives ELOOP) by its own error.
func openRefusal(what string, err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return wrapFixed(ErrFixedSymlink, what)
	}
	return refuse(what + ": " + err.Error())
}

func wrapFixed(kind error, what string) error { return fmt.Errorf("%w (%s)", kind, what) }

func trustedDirectory(f *os.File, owner uint32) error {
	var s syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &s); err != nil {
		return refuse("stat " + f.Name() + ": " + err.Error())
	}
	if !directoryOK(&s, owner) {
		return refuse(f.Name() + " must be a root-owned directory without group or world write")
	}
	return nil
}

func directoryOK(s *syscall.Stat_t, owner uint32) bool {
	return s.Mode&syscall.S_IFMT == syscall.S_IFDIR && s.Uid == owner && s.Mode&0022 == 0
}

func trustedLeaf(f *os.File, owner uint32, max int) (leafIdentity, error) {
	var s syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &s); err != nil {
		return leafIdentity{}, refuse("stat: " + err.Error())
	}
	if err := leafError(&s, owner, max); err != nil {
		return leafIdentity{}, wrapFixed(err, f.Name())
	}
	return leafIdentity{uint64(s.Dev), s.Ino, uint64(s.Nlink), s.Mode, s.Uid, s.Gid, s.Size, s.Mtim, s.Ctim}, nil
}

// leafError checks a single-link regular file without group or world write,
// 1 to max bytes, owned by owner, in that order.
func leafError(s *syscall.Stat_t, owner uint32, max int) error {
	switch {
	case s.Mode&syscall.S_IFMT != syscall.S_IFREG:
		return ErrFixedType
	case s.Nlink != 1:
		return ErrFixedLinks
	case s.Mode&0022 != 0:
		return ErrFixedMode
	case s.Size < 1 || s.Size > int64(max):
		return ErrFixedSize
	case s.Uid != owner:
		return ErrFixedOwner
	}
	return nil
}
