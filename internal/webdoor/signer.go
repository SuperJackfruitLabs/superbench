package webdoor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/crypto/ssh"
)

// Signer is the front's relay key, as the hosts' doors see it.
type Signer = ssh.Signer

// maxKeyFile bounds the key file read; an ed25519 key is under 1 KiB.
const maxKeyFile = 16 << 10

// LoadSigner reads the relay private key at path: an absolute, clean path to
// a regular file with mode exactly 0600, owned by the running user, holding
// an unencrypted ed25519 key. It never follows a symlink, and every error
// leaves the key's bytes out.
func LoadSigner(path string) (Signer, error) { return loadSigner(path, os.Getuid()) }

func loadSigner(path string, uid int) (Signer, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("must be an absolute, clean path")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot be opened: %v", err)
	}
	f := os.NewFile(uintptr(fd), "relay key")
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("cannot be read: %v", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.Mode().IsRegular():
		return nil, errors.New("must be a regular file")
	case fi.Mode().Perm() != 0o600 || fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0:
		return nil, errors.New("must have mode 0600")
	case !ok || int(st.Uid) != uid:
		return nil, errors.New("must be owned by the user running bench-web")
	case fi.Size() < 1 || fi.Size() > maxKeyFile:
		return nil, errors.New("has an unusable size")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil || len(raw) > maxKeyFile {
		return nil, errors.New("cannot be read")
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil, errors.New("must be an unencrypted OpenSSH or PEM private key")
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return nil, errors.New("must be an ed25519 key")
	}
	return signer, nil
}
