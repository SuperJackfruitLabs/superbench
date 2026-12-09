//go:build linux

package payloadfill

import (
	"errors"
	"io"
	"os"
	"syscall"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/registeredinspection"
)

type Policy = payloadpolicy.Policy

func openPhysicalDirectory(path string, daemonUID uint32) (*os.File, error) {
	return registeredinspection.OpenPhysicalDirectory(path, daemonUID)
}

const maxAccountFile = 1 << 20

// readAccountFile reads a root-owned, not group- or world-writable regular
// file directly beneath /etc, bounded, through descriptors only.
func readAccountFile(p Policy, name string) ([]byte, error) {
	etc, err := openPhysicalDirectory("/etc", p.DaemonUID)
	if err != nil {
		return nil, errors.Join(ErrStore, err)
	}
	defer etc.Close()
	fd, err := syscall.Openat(int(etc.Fd()), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Join(ErrStore, err)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 || info.Size() > maxAccountFile {
		return nil, errors.Join(ErrStore, err)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxAccountFile+1))
	if err != nil || len(raw) > maxAccountFile {
		return nil, errors.Join(ErrStore, err)
	}
	return raw, nil
}

// LookupAccount reads the cache account from the host's account files.
func LookupAccount(p Policy) (Account, error) {
	passwd, err := readAccountFile(p, "passwd")
	if err != nil {
		return Account{}, err
	}
	group, err := readAccountFile(p, "group")
	if err != nil {
		return Account{}, err
	}
	return ParseAccount(p, passwd, group)
}

// storeMode is the store's and each manager directory's exact mode: the
// cache account writes, the payload group reads, and new entries inherit the
// payload group. Nobody else may even list it.
const storeMode = os.ModeDir | os.ModeSetgid | 0o750

// StoreDirectory reports a store or manager directory in its exact mode.
func StoreDirectory(info os.FileInfo, a Account, payloadGID uint32) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode() == storeMode && st.Uid == a.UID && st.Gid == payloadGID
}

// OpenStore opens <data>/payload-store. The quota helper creates it as root's
// own empty 0700 directory in its quota project; with initialize, its first
// fetch hands it to the cache account: owner the account, group the payload's,
// mode 2750. Anything else (absent, another owner or mode, a symlink) is
// ErrStore and changes nothing.
func OpenStore(p Policy, a Account, initialize bool) (*os.File, error) {
	data, err := openPhysicalDirectory(p.DataRoot, p.DaemonUID)
	if err != nil {
		return nil, errors.Join(ErrStore, err)
	}
	defer data.Close()
	fd, err := syscall.Openat(int(data.Fd()), payloadstore.Dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Join(ErrStore, err)
	}
	store := os.NewFile(uintptr(fd), payloadstore.Dir)
	fail := func(err error) (*os.File, error) {
		_ = store.Close()
		return nil, errors.Join(ErrStore, err)
	}
	info, err := store.Stat()
	if err != nil {
		return fail(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if initialize && st.Uid == 0 && st.Gid == 0 && info.Mode() == os.ModeDir|0o700 {
		if _, err := store.Readdirnames(1); err != io.EOF {
			return fail(errors.Join(errors.New("a new payload store must be empty"), err))
		}
		if err := store.Chown(int(a.UID), int(p.PayloadGID)); err != nil {
			return fail(err)
		}
		if err := syscall.Fchmod(fd, syscall.S_ISGID|0o750); err != nil {
			return fail(err)
		}
		if info, err = store.Stat(); err != nil {
			return fail(err)
		}
	}
	if !StoreDirectory(info, a, p.PayloadGID) {
		return fail(nil)
	}
	return store, nil
}

// GoStore reports whether the payload may read Go modules from the store:
// the account and the store are valid and its module download cache is a
// chain of the account's directories nobody else can write. It creates and
// changes nothing; any doubt is false, and the payload keeps its own cache.
func GoStore(p Policy) bool {
	a, err := LookupAccount(p)
	if err != nil {
		return false
	}
	store, err := OpenStore(p, a, false)
	if err != nil {
		return false
	}
	current := store
	defer func() { _ = current.Close() }()
	for _, name := range []string{payloadstore.Go.Dir(), "cache", "download"} {
		fd, err := syscall.Openat(int(current.Fd()), name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			return false
		}
		_ = current.Close()
		current = os.NewFile(uintptr(fd), name)
		info, err := current.Stat()
		if err != nil {
			return false
		}
		st := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() || st.Uid != a.UID || st.Gid != p.PayloadGID || info.Mode().Perm()&0o022 != 0 || info.Mode().Perm()&0o050 != 0o050 {
			return false
		}
	}
	return true
}
