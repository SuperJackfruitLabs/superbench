package workspaceops

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacereclaim"
)

// remoteFor opens the remote state manager; tests count its calls.
var remoteFor = remotestate.ForStore

// reclaimWith runs a reclaim; tests stand in for the fixed helper's.
var reclaimWith = workspacereclaim.Manager.Reclaim

// archiveWith runs an archive; tests make one fail after its mark is saved.
var archiveWith = bench.Store.ArchiveWorkspaceContext

// warn writes to benchd's log (the service journal); tests capture it.
var warn = log.Printf

// fenceRemote closes the lease's remote writer sessions, killing their scope
// and clearing the remote execution, before checkpoint, release, stop or
// stop_admin moves the lease. A failed fence refuses the operation.
//
// It first reads the row without a write session. Only a lease that records
// a remote execution opens the remote state manager and its gate, so with no
// remote execution (always, while remote access is off) these operations
// take no extra session. It does not ask whether remote access is on: an
// execution left from before an operator turned it off is still fenced.
func (m Manager) fenceRemote(ctx context.Context, key, token string, admin bool) error {
	if remote, err := m.recordsRemote(key); err == nil && !remote {
		return nil
	}
	r, err := remoteFor(m.Store, m.RemoteScopes)
	if err == nil {
		err = r.Fence(ctx, key, token, admin)
	}
	if errors.Is(err, remotestate.ErrConflict) {
		err = errors.Join(ErrConflict, err)
	}
	return err
}

// recordsRemote reports whether key's lease records a remote execution. An
// unknown bench records none; the operation reports it. Any other read error
// leaves the decision to the fence, which reads again under its gate.
func (m Manager) recordsRemote(key string) (bool, error) {
	rows, err := m.Store.Snapshot(key)
	if errors.Is(err, bench.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, b := range rows {
		if b.Lease != nil && b.Lease.Execution != nil && b.Lease.Execution.Kind == execution.KindRemote {
			return true, nil
		}
	}
	return false, nil
}

// fenceWatchers kills every watcher connection's scope on key's bench before
// archive or reclaim (manual or idle) changes it. A failed fence refuses the
// operation. Without <state>/remote no CA ever existed, so no watcher did
// either, and it opens nothing. Release, stop and stop_admin never call it:
// watchers need no lease.
func (m Manager) fenceWatchers(key string) error {
	if _, err := os.Stat(filepath.Join(m.Store.State, "remote")); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return errors.Join(ErrUnavailable, err)
	}
	rows, err := m.Store.Snapshot(key)
	if errors.Is(err, bench.ErrNotFound) {
		return nil // the operation reports it
	}
	if err != nil {
		return errors.Join(ErrUnavailable, err)
	}
	for _, b := range rows {
		// An empty ID would fence every bench's watchers.
		if b.Workspace == nil || b.Workspace.ID == "" {
			continue
		}
		r, err := remoteFor(m.Store, m.RemoteScopes)
		if err == nil {
			err = r.FenceWatchers(b.Workspace.ID)
		}
		if err != nil {
			return errors.Join(ErrUnavailable, err)
		}
	}
	return nil
}

// refenceWatchers fences key's watchers again after archive or reclaim,
// whatever the store call returned: both save their mark before steps that
// can still fail (the freeze, the fixed helper). Admit refuses a marked
// bench, so a watcher admitted between the first fence and the mark does not
// survive this one. The operation's own result and error stand; a failure
// here goes to benchd's log, and the remote sweep is the backstop.
func (m Manager) refenceWatchers(op, key string) {
	if err := m.fenceWatchers(key); err != nil {
		warn("remote access: watchers of %s not fenced after %s: %v", strconv.Quote(key), op, err)
	}
}
