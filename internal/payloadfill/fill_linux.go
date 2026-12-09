//go:build linux

package payloadfill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
)

// fetchTimeout bounds one manager's fetch; the daemon's own bound and its
// fence of the scope end it sooner.
const fetchTimeout = 30 * time.Minute

// FetchPath is the fixed PATH every manager is found on, the payload's: the
// host's toolchains are linked into /usr/local/bin. The caller's never counts.
const FetchPath = "/usr/local/bin:/usr/bin:/bin"

// ErrFetch is a manager's failed fetch. The store keeps whatever the manager
// had checked in before it failed; nothing is recorded for the lockfile.
var ErrFetch = errors.New("the package manager's fetch failed")

const recordVersion = "superbench.payload-fetch-record.v1"

type record struct {
	Version string
	Manager payloadstore.Manager
	Digest  string
}

// storeLayout makes or checks the store's fixed directories as the cache account:
// each manager's directory (2750, the payload's group, inherited) and the
// account's own private state.
func storeLayout(root string, a Account, payloadGID uint32) error {
	for _, m := range payloadstore.Managers {
		path := filepath.Join(root, m.Dir())
		if err := os.Mkdir(path, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
			return errors.Join(ErrStore, err)
		}
		info, err := os.Lstat(path)
		if err != nil || !StoreDirectory(info, a, payloadGID) {
			return errors.Join(ErrStore, err)
		}
	}
	private := func(path string) error {
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return errors.Join(ErrStore, err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			return errors.Join(ErrStore, err)
		}
		st := info.Sys().(*syscall.Stat_t)
		if st.Gid != a.GID || info.Mode() != os.ModeDir|0o700 {
			// A new directory inherits the store's payload group and setgid
			// bit; the account's private state takes its own group, 0700.
			if err := os.Lchown(path, -1, int(a.GID)); err != nil {
				return errors.Join(ErrStore, err)
			}
			if err := os.Chmod(path, 0o700); err != nil {
				return errors.Join(ErrStore, err)
			}
			if info, err = os.Lstat(path); err != nil {
				return errors.Join(ErrStore, err)
			}
			st = info.Sys().(*syscall.Stat_t)
		}
		if st.Uid != a.UID || st.Gid != a.GID || info.Mode() != os.ModeDir|0o700 {
			return ErrStore
		}
		return nil
	}
	state := filepath.Join(root, payloadstore.State)
	for _, path := range []string{state, filepath.Join(state, "records"), filepath.Join(state, "locks"), filepath.Join(state, "scratch")} {
		if err := private(path); err != nil {
			return err
		}
	}
	return nil
}

// Fill runs as the cache account, after the helper's drop, and refuses
// otherwise. Fetches of one digest wait on each other
// through the digest's lock; a recorded digest is not fetched again.
func Fill(ctx context.Context, data string, a Account, payloadGID uint32, r payloadstore.Request, output *os.File) (payloadstore.Result, error) {
	var zero payloadstore.Result
	root := payloadstore.Root(data)
	if root == "" || os.Getuid() != int(a.UID) {
		return zero, ErrStore
	}
	// Whatever umask sudo left: the store's directories are 2750 and nothing
	// the account or a manager writes is group- or world-writable.
	syscall.Umask(0o027)
	if err := storeLayout(root, a, payloadGID); err != nil {
		return zero, err
	}
	digest := r.Digest()
	name := string(r.Manager) + "-" + digest
	state := filepath.Join(root, payloadstore.State)
	lock, err := os.OpenFile(filepath.Join(state, "locks", name+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return zero, errors.Join(ErrStore, err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return zero, errors.Join(ErrStore, err)
	}
	result := payloadstore.Result{Version: payloadstore.ResultVersion, Manager: r.Manager, Digest: digest}
	recordPath := filepath.Join(state, "records", name+".json")
	if recorded(recordPath, r.Manager, digest) {
		return result, nil
	}
	scratch := filepath.Join(state, "scratch", name)
	if err := os.RemoveAll(scratch); err != nil { // a killed fetch's leftovers
		return zero, errors.Join(ErrStore, err)
	}
	defer os.RemoveAll(scratch)
	for _, dir := range []string{scratch, filepath.Join(scratch, "home"), filepath.Join(scratch, "tmp")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return zero, errors.Join(ErrStore, err)
		}
	}
	for _, f := range r.Files {
		if err := writeNew(filepath.Join(scratch, f.Name), f.Data); err != nil {
			return zero, errors.Join(ErrStore, err)
		}
	}
	args, env := fetchCommand(data, r.Manager, scratch)
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env = scratch, env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	if err = cmd.Run(); err != nil {
		return zero, fmt.Errorf("%w: %s: %v", ErrFetch, r.Manager, err)
	}
	if err := harden(filepath.Join(root, r.Manager.Dir())); err != nil {
		return zero, err
	}
	if err := writeRecord(filepath.Join(state, "records"), recordPath, record{Version: recordVersion, Manager: r.Manager, Digest: digest}); err != nil {
		return zero, err
	}
	result.Fetched = true
	return result, nil
}

// fetchCommand is FetchCommand; unit tests stand in a command that needs no
// network. The installed helper never changes it.
var fetchCommand = FetchCommand

// FetchCommand is the fixed command and environment for one manager's fetch
// in a scratch directory. Scripts are off for every manager, the user's and
// project's npm settings are the scratch directory's empty ones, and Go fetches
// only through the public proxy and checksum database, never from a VCS.
func FetchCommand(data string, m payloadstore.Manager, scratch string) ([]string, []string) {
	home, tmp := filepath.Join(scratch, "home"), filepath.Join(scratch, "tmp")
	env := []string{"PATH=" + FetchPath, "HOME=" + home, "TMPDIR=" + tmp, "LANG=C.UTF-8", "CI=true",
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"), "XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"npm_config_userconfig=" + filepath.Join(home, ".npmrc"), "npm_config_ignore_scripts=true",
		"npm_config_update_notifier=false", "npm_config_audit=false", "npm_config_fund=false",
		"COREPACK_HOME=" + filepath.Join(home, "corepack"), "COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "COREPACK_ENABLE_AUTO_PIN=0",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	switch m {
	case payloadstore.Pnpm:
		return []string{"pnpm", "fetch", "--store-dir", payloadstore.Path(data, m)}, env
	case payloadstore.Npm:
		return []string{"npm", "ci", "--ignore-scripts", "--cache", payloadstore.Path(data, m), "--no-audit", "--no-fund", "--no-update-notifier", "--logs-dir", filepath.Join(home, "npm-logs")}, env
	}
	return []string{"go", "mod", "download"}, append(env, "GOMODCACHE="+payloadstore.Path(data, m), "GOPROXY=https://proxy.golang.org",
		"GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GOVCS=*:off", "GOENV=off", "GOWORK=off", "CGO_ENABLED=0",
		"GOCACHE="+filepath.Join(tmp, "go-build"), "GOTMPDIR="+tmp)
}

func recorded(path string, m payloadstore.Manager, digest string) bool {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 1024 {
		return false
	}
	var r record
	return json.Unmarshal(raw, &r) == nil && r == record{Version: recordVersion, Manager: m, Digest: digest}
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func writeRecord(dir, path string, r record) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".record-*")
	if err != nil {
		return errors.Join(ErrStore, err)
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return errors.Join(ErrStore, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return errors.Join(ErrStore, err)
	}
	return nil
}

// harden takes group and world write off everything in a manager's
// directory, whatever mode a manager chose: the payload group may only read.
func harden(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return errors.Join(ErrStore, err)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return errors.Join(ErrStore, err)
		}
		if info.Mode().Perm()&0o022 != 0 {
			mode := info.Mode().Perm() &^ 0o022
			if info.Mode()&os.ModeSetgid != 0 {
				mode |= os.ModeSetgid
			}
			if err := os.Chmod(path, mode); err != nil {
				return errors.Join(ErrStore, err)
			}
		}
		return nil
	})
}
