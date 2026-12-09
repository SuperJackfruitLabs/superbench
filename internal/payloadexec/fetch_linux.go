//go:build linux

package payloadexec

import (
	"context"
	"errors"
	"os"
	"syscall"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadfill"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
)

// fetchInstalled fills the shared store for one committed lockfile. As root it
// verifies the frame, the daemon's scope, the cache account and the store,
// then drops to the cache account for good. Everything after that, the fetch
// itself included, runs as that account in the store, which is the only place
// it can write. It reads no bench and runs no repository code: the files are
// the committed lockfile and manifest the daemon read from its own mirror,
// checked against the store's policy, and every manager runs with scripts off.
func fetchInstalled(phase *string, binding helperBinding, r payloadstore.Request) error {
	p := binding.policy
	*phase = "fetch-request"
	if err := r.Validate(); err != nil {
		return errors.Join(ErrRequest, err)
	}
	*phase = "scope"
	scope, err := verifyScope(p, r.PolicyDigest, r.Scope.ID, r.Scope.HostID, r.Scope.BootID)
	if err != nil {
		return err
	}
	defer scope.Close()
	*phase = "store"
	account, err := payloadfill.LookupAccount(p)
	if err != nil {
		return err
	}
	store, err := payloadfill.OpenStore(p, account, true)
	if err != nil {
		return err
	}
	defer store.Close()
	*phase = "executable"
	if err := verifyCommandDirectories(); err != nil {
		return err
	}
	*phase = "scope"
	if err := sameScope(scope, func() (*os.File, error) {
		return verifyScope(p, r.PolicyDigest, r.Scope.ID, r.Scope.HostID, r.Scope.BootID)
	}); err != nil {
		return err
	}
	*phase = "policy"
	if err := binding.recheck(); err != nil {
		return err
	}
	*phase = "stdio"
	if err := verifyStdio(p); err != nil {
		return err
	}
	*phase = "descriptors"
	if err := descriptorsCloseOnExec(); err != nil {
		return err
	}
	*phase = "boundary"
	if err := syscall.Fchdir(int(store.Fd())); err != nil {
		return errors.Join(ErrBoundary, err)
	}
	*phase = "credentials"
	if err := dropTo(account.UID, account.GID); err != nil {
		return err
	}
	*phase = "environment"
	os.Clearenv()
	if err := os.Setenv("PATH", payloadfill.FetchPath); err != nil {
		return errors.Join(ErrBoundary, err)
	}
	*phase = "fetch"
	result, err := payloadfill.Fill(context.Background(), p.DataRoot, account, p.PayloadGID, r, os.Stderr)
	if err != nil {
		return err
	}
	raw, err := result.Bytes()
	if err != nil {
		return err
	}
	return writeFD(1, string(raw)+"\n")
}
