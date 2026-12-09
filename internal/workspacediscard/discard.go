// Package workspacediscard returns a held workspace to its last confirmed
// checkpoint. It keeps everything it removes first, bounded, under state, and
// removes nothing it could not keep. It changes no persisted workspace row:
// the lease, its token and holder, the checkpoint and the execution record
// stay as they were. The retained record and the caller's receipt are the record.
package workspacediscard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/freshtree"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/memberinspect"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/repository"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statepath"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
)

// MaxBytes bounds the bundles of one discard together: the checkpoint
// export cap. Changes that do not fit are refused, never partly kept.
const MaxBytes = freshtree.MaxExport

// Refusal is a discard refused before anything changed. Its text is fixed
// and safe to return to the caller.
type Refusal struct{ Message string }

func (r *Refusal) Error() string { return r.Message }

var (
	ErrNoCheckpoint = &Refusal{"workspace has no confirmed checkpoint to return to"}
	ErrTooLarge     = &Refusal{"the changes are too large to keep; remove them yourself or ask an administrator"}
	ErrRootEntries  = &Refusal{"the workspace root holds entries outside its members; discard keeps only member changes, so remove those first"}
	ErrUnmerged     = &Refusal{"a member has unmerged paths that discard cannot keep; resolve or abort the merge first"}
	ErrNothing      = &Refusal{"workspace already matches its checkpoint; there is nothing to discard"}
	ErrNotFenced    = &Refusal{"discard_admin needs a lease already fenced by stop or stop_admin"}
	ErrState        = &Refusal{"discard needs a ready held workspace with no pending checkpoint, archive, transfer or initialization repair"}
)

// InDoubt is a discard that kept the changes but could not show every member
// clean at its checkpoint afterwards. The retained discard ID is never lost.
type InDoubt struct {
	ID    string
	Cause error
}

func (e *InDoubt) Error() string { return "discard " + e.ID + " in doubt: " + e.Cause.Error() }
func (e *InDoubt) Unwrap() error { return e.Cause }

// Message is the caller's text: it names the retained discard, nothing private.
func (e *InDoubt) Message() string {
	return "discard did not finish; the changes are retained as " + e.ID + "; inspect the workspace"
}

// Request names the workspace and its caller. A holder passes its token;
// Admin passes none and requires a lease already fenced.
type Request struct {
	Key, Token, RequestID string
	Admin                 bool
	UID                   uint32
}

// Member is one member's discard; FirstPaths names at most five of Paths.
type Member struct {
	Name, Checkpoint, Head string
	Paths                  int
	FirstPaths             []string
}

// Result is the unchanged workspace and what was kept where.
type Result struct {
	Bench    *model.Bench
	ID       string
	Retained string
	Members  []Member
}

// Manager discards through the lifecycle's own lock, owner guard,
// confirmation and member inspection.
type Manager struct {
	Lifecycle workspace.Lifecycle
	// Now stamps the record; nil is time.Now.
	Now func() time.Time
	// Bound replaces MaxBytes when positive; tests use a small one.
	Bound int64
	// AfterRetain runs once the discard is published, before the reset;
	// tests stop there as a crash would.
	AfterRetain func() error
}

func (m Manager) validate(r Request) error {
	l := m.Lifecycle
	if err := statepath.Validate(l.State, l.Data); err != nil {
		return err
	}
	if !keyPattern.MatchString(r.Key) || r.Admin != (r.Token == "") || l.Within == nil || l.Git == nil || l.Stopped == nil || filepath.Clean(l.State) != l.State {
		return errors.New("discard requires a key, one caller, normalized storage, managed Git and stopped-writer authority")
	}
	return nil
}

// ready refuses every workspace state discard does not act in.
func ready(b *model.Bench) error {
	if b == nil || b.Workspace == nil {
		return errors.New("workspace record missing")
	}
	w := b.Workspace
	if w.Phase != "ready" || b.ArchivedAt != "" || w.Archive != nil || w.Transfer != nil || w.InitializationRepair != nil || w.Pending != nil || b.Lease == nil {
		return ErrState
	}
	if w.Checkpoint == nil || len(w.Checkpoint.Members) != len(w.Members) {
		return ErrNoCheckpoint
	}
	return nil
}

// Discard captures every member's changes against its checkpoint commit,
// publishes them durably, and only then resets every member under a second
// owner check. A refusal changes nothing. After the reset the tree must
// inspect clean at the checkpoint, or the answer is InDoubt with the result.
func (m Manager) Discard(ctx context.Context, r Request) (*Result, error) {
	if err := m.validate(r); err != nil {
		return nil, err
	}
	l := m.Lifecycle
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = repository.DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, 4*timeout)
	defer cancel()
	var out *Result
	err := l.Within(func(update workspace.Update) error {
		var committed *model.Bench
		token := r.Token
		if err := update(func(rows benchstate.Database, tx *sql.Tx) error {
			b := rows[r.Key]
			if err := ready(b); err != nil {
				return err
			}
			if r.Admin {
				if !b.Lease.StopRequested {
					return ErrNotFenced
				}
				token = b.Lease.Token
			}
			if err := l.Guard(ctx, tx, b, token); err != nil {
				return err
			}
			committed = workspace.Clone(b)
			return ctx.Err()
		}); err != nil {
			return err
		}
		if err := l.Confirm(ctx, committed); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.Join(ErrNoCheckpoint, err)
		}
		tree, err := freshtree.Resolve(l.Fresh, l.State, committed)
		if err != nil {
			return err
		}
		i := memberinspect.Inspector{Data: l.Data, Git: l.Git, Tree: tree}
		if err := i.Root(ctx, committed, true); errors.Is(err, model.ErrDirty) {
			return ErrRootEntries
		} else if err != nil {
			return err
		}
		for _, member := range committed.Workspace.Members {
			if _, err := i.Member(ctx, committed, member, false); err != nil {
				return err
			}
		}
		result, err := m.retain(ctx, i, committed, r)
		if err != nil {
			return err
		}
		if m.AfterRetain != nil {
			if err := m.AfterRetain(); err != nil {
				return err
			}
		}
		final := filepath.Join(Directory(l.State, r.Key), result.ID)
		// Reset under the owner check again; a shutdown must not stop it halfway.
		resetCtx, cancelReset := context.WithTimeout(context.WithoutCancel(ctx), 2*timeout)
		defer cancelReset()
		reset := false
		err = update(func(rows benchstate.Database, tx *sql.Tx) error {
			if !reflect.DeepEqual(rows[r.Key], committed) {
				return errors.New("workspace changed during discard")
			}
			if err := l.Guard(ctx, tx, rows[r.Key], token); err != nil {
				return err
			}
			reset = true
			var errs []error
			for n, member := range committed.Workspace.Members {
				errs = append(errs, i.Reset(resetCtx, committed, member, committed.Workspace.Checkpoint.Members[n].Commit))
			}
			if err := errors.Join(errs...); err != nil {
				return err
			}
			vector, err := l.Inspect(resetCtx, committed, true)
			if err == nil && !reflect.DeepEqual(vector, committed.Workspace.Checkpoint.Members) {
				err = errors.New("workspace HEAD vector differs from its checkpoint after discard")
			}
			return err
		})
		if err != nil && !reset {
			// Nothing was removed: the retained copy would only take a slot.
			return errors.Join(err, os.RemoveAll(final))
		}
		out = result
		if err != nil {
			return &InDoubt{ID: result.ID, Cause: err}
		}
		return nil
	})
	return out, err
}

// retain captures every member into staging and publishes it as one discard.
func (m Manager) retain(ctx context.Context, i memberinspect.Inspector, b *model.Bench, r Request) (*Result, error) {
	l := m.Lifecycle
	dir, err := open(l.State, r.Key)
	if err != nil {
		return nil, err
	}
	id, err := model.Nonce()
	if err != nil {
		return nil, err
	}
	staging := filepath.Join(dir, ".staging-"+id)
	if err := os.Mkdir(staging, 0700); err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging) // gone by rename once published
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	caller := "admin"
	if !r.Admin {
		caller = b.Lease.Holder
	}
	record := Record{Version: Version, ID: id, Key: r.Key, BenchID: b.Workspace.ID, RequestID: r.RequestID, UID: r.UID, Caller: caller, Time: now().UTC().Format(time.RFC3339Nano)}
	result := &Result{Bench: b, ID: id, Retained: filepath.Join(dir, id)}
	var list strings.Builder
	budget, changed := int64(MaxBytes), false
	if m.Bound > 0 {
		budget = m.Bound
	}
	for n, member := range b.Workspace.Members {
		checkpoint := b.Workspace.Checkpoint.Members[n].Commit
		bundle := member.Name + ".bundle"
		got, err := i.Capture(ctx, b, member, checkpoint, staging, filepath.Join(staging, bundle), budget)
		switch {
		case errors.Is(err, memberinspect.ErrTooLarge):
			return nil, errors.Join(ErrTooLarge, err)
		case errors.Is(err, memberinspect.ErrUnmerged):
			return nil, errors.Join(ErrUnmerged, err)
		case err != nil:
			return nil, err
		}
		if got.Bytes == 0 {
			bundle = ""
		}
		budget -= got.Bytes
		changed = changed || got.Bytes != 0
		found := entries(got.Status)
		list.WriteString(lines(member.Name, found))
		record.Members = append(record.Members, RecordMember{Name: member.Name, Checkpoint: checkpoint, DiscardedHead: got.Head, Paths: len(found), Bundle: bundle, Bytes: got.Bytes})
		result.Members = append(result.Members, Member{Name: member.Name, Checkpoint: checkpoint, Head: got.Head, Paths: len(found), FirstPaths: first(found)})
	}
	if !changed {
		return nil, ErrNothing
	}
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFile(filepath.Join(staging, "paths.txt"), []byte(list.String())); err != nil {
		return nil, err
	}
	if err := writeFile(filepath.Join(staging, "discard.json"), append(raw, '\n')); err != nil {
		return nil, err
	}
	if err := publish(staging, result.Retained); err != nil {
		return nil, err
	}
	// The newest discard is kept; pruning only ever removes older ones, and a
	// failure to remove one loses nothing, so it does not stop this discard.
	_ = prune(l.State, r.Key)
	return result, nil
}
