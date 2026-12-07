// Package webread answers the web's read-only observations of benches for a
// signed-in viewer. Every call checks the viewer's current watch grants with
// remotegrant.Grant.Covers (mode read) before it reveals anything, and a bench
// outside the grants is the same ErrNotFound, through the same path, as a key
// that does not exist. Metadata (inventory, now, host, timeline) comes from the
// bench state and its history; file contents come from a ContentReader.
package webread

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// Refusals; Code gives each one's contract code. Any other error is
// unavailable.
var (
	ErrNotFound           = errors.New("observation not found")
	ErrInvalid            = errors.New("invalid observation")
	ErrStale              = errors.New("stale observation snapshot")
	ErrContentUnavailable = errors.New("observation content unavailable")
)

// Code is the contract's error code for an Observe error.
func Code(err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return webproto.CodeNotFound
	case errors.Is(err, ErrInvalid):
		return webproto.CodeInvalidRequest
	case errors.Is(err, ErrStale):
		return webproto.CodeStaleSnapshot
	case errors.Is(err, ErrContentUnavailable):
		return webproto.CodeContentUnavailable
	}
	return webproto.CodeUnavailable
}

// Viewer is the principal behind a web session with the grants it holds now.
// HostWide is the caller's statement that the session may see host totals;
// the host operation still needs a current operator-made host grant. Session
// names the web session: content reads run in its own watch scope per bench.
type Viewer struct {
	Principal string
	Grants    []remotegrant.Grant
	HostWide  bool
	Session   string
}

// ContentReader serves the content operations for a bench the viewer's
// grants cover; o carries the contract's request fields. It returns the
// operation's result, or ErrContentUnavailable, ErrStale or ErrInvalid.
type ContentReader interface {
	Tree(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.TreeResult, error)
	File(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.FileResult, error)
	Diff(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.DiffResult, error)
	Log(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.LogResult, error)
}

// Reader answers observations from the bench state under Store.State. Policy
// is read on every call (the coordinator ceilings Covers needs); a nil Policy
// is the empty policy, a nil Now the clock. Content nil makes every content
// operation ErrContentUnavailable.
type Reader struct {
	Store   bench.Store
	Policy  func() remotepolicy.Policy
	Now     func() time.Time
	Content ContentReader
	// Terminal measures now's last_write and terminal_live; nil leaves them
	// unknown and false.
	Terminal Terminal
}

// Terminal is the terminal mirror as now reads it, by bench ID: the latest
// input (false until one since benchd started) and whether a writer session
// or mirrored run is open. termmirror.Hub is one.
type Terminal interface {
	LastWrite(benchID string) (time.Time, bool)
	Live(benchID string) bool
}

// Visible returns nil when key is the workspace benchID and v's grants cover
// it now; otherwise the same ErrNotFound, through the same check, as an
// observation of it.
func (r Reader) Visible(ctx context.Context, v Viewer, key, benchID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now, p := r.now(), r.policy()
	return r.read(func(s state) error {
		_, err := r.lookup(s, v, key, benchID, now, p)
		return err
	})
}

const (
	// ttl is how long a reply's snapshot is offered for (the contract's
	// maximum).
	ttl = 5 * time.Minute
	// pageSize is the contract's largest page, used when limit is absent.
	pageSize = 100
)

// Host is the logical host every reply names. Its ID and label are display
// values, never a machine ID or host name.
var Host = webproto.HostRef{ID: "local", Label: "This host"}

// loadRecords reads the bench records; tests replace it to skip lifecycle
// validation of their projection fixtures.
var loadRecords = benchstate.Load

// state is one consistent read of the bench records and their database
// (nil when no state exists yet), under the shared host lock.
type state struct {
	records benchstate.Database
	db      *sql.DB
}

// Observe answers one parsed observation for v: a webproto.Observed whose
// Result is the operation's result type. Refusals are the package's errors.
func (r Reader) Observe(ctx context.Context, v Viewer, o webproto.Observation) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := r.now()
	policy := r.policy()
	var result any
	var snapshot string
	var target model.Bench
	err := r.read(func(s state) (err error) {
		switch o.Operation {
		case webproto.OpInventory:
			result, snapshot, err = r.inventory(s, v, o, now, policy)
		case webproto.OpHost:
			result, snapshot, err = r.host(s, v, now, policy)
		case webproto.OpNow:
			result, snapshot, err = r.present(s, v, o, now, policy)
		case webproto.OpTimeline:
			result, snapshot, err = r.timeline(s, v, o, now, policy)
		case webproto.OpTree, webproto.OpFile, webproto.OpDiff, webproto.OpLog:
			var b *model.Bench
			if b, err = r.lookup(s, v, o.Key, o.BenchID, now, policy); err == nil {
				snapshot = benchSnapshot(v.Principal, o.Key, o.BenchID)
				err = sameSnapshot(o.Snapshot, snapshot)
				target = *b
			}
		default:
			err = ErrInvalid
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if contentOps[o.Operation] {
		// A content read runs outside the state lock, then the grants are
		// checked again: one removed or expired meanwhile ends the view.
		if result, err = r.content(ctx, v, target, o); err != nil {
			return nil, err
		}
		now = r.now()
		if !r.covers(v, &target, now, r.policy()) {
			return nil, ErrNotFound
		}
	}
	return webproto.Success(o.Operation, snapshot, now, now.Add(ttl), result), nil
}

// content names the operations a ContentReader serves.
var contentOps = map[string]bool{webproto.OpTree: true, webproto.OpFile: true, webproto.OpDiff: true, webproto.OpLog: true}

func (r Reader) content(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (any, error) {
	if r.Content == nil {
		return nil, ErrContentUnavailable
	}
	switch o.Operation {
	case webproto.OpTree:
		return r.Content.Tree(ctx, v, b, o)
	case webproto.OpFile:
		return r.Content.File(ctx, v, b, o)
	case webproto.OpDiff:
		return r.Content.Diff(ctx, v, b, o)
	}
	return r.Content.Log(ctx, v, b, o)
}

func (r Reader) now() time.Time {
	if r.Now == nil {
		return time.Now().UTC()
	}
	return r.Now().UTC()
}

func (r Reader) policy() remotepolicy.Policy {
	if r.Policy == nil {
		return remotepolicy.Policy{}
	}
	return r.Policy()
}

// read runs fn on one read of the state, as cmd/bench's event reader does:
// no state is no benches, and a state of another schema is refused.
func (r Reader) read(fn func(state) error) error {
	return statestore.Read(r.Store.State, func(db *sql.DB) error {
		if db == nil {
			return fn(state{records: benchstate.Database{}})
		}
		if err := benchstate.CheckVersion(db); err != nil {
			return err
		}
		records, err := loadRecords(db)
		if err != nil {
			return err
		}
		return fn(state{records, db})
	})
}

// nobody is what the grant check sees for a key that does not exist or names
// another bench: no ID, no labels.
var nobody = model.Bench{Workspace: &model.Workspace{}}

// lookup returns key's bench when it is the workspace benchID and v's grants
// cover it. A missing key, another bench ID and an uncovered bench all run
// the same grant check (a missing one against nobody) and return the same
// ErrNotFound.
func (r Reader) lookup(s state, v Viewer, key, benchID string, now time.Time, p remotepolicy.Policy) (*model.Bench, error) {
	b := s.records[key]
	found := b != nil && b.Workspace != nil && b.Workspace.ID == benchID
	subject := &nobody
	if found {
		subject = b
	}
	covered := r.covers(v, subject, now, p)
	if !found || !covered {
		return nil, ErrNotFound
	}
	return b, nil
}

// covers is the one grant check: some grant of v covers b in read mode now.
func (r Reader) covers(v Viewer, b *model.Bench, now time.Time, p remotepolicy.Policy) bool {
	subject := remotegrant.Bench{ID: b.Workspace.ID, Labels: b.Workspace.Labels, LabelsBy: b.Workspace.LabelsBy}
	return slices.ContainsFunc(v.Grants, func(g remotegrant.Grant) bool {
		return g.Covers(subject, v.Principal, remotegrant.ModeRead, now, p)
	})
}

// snapshotOf is the opaque snapshot identity of an observed set: a SHA-256
// over the viewer and what was selected. It binds no content, so it lets a
// viewer page through a set while the set itself is unchanged.
func snapshotOf(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(append([]string{"superbench.web.snapshot.v1"}, parts...), "\x00")))
	return hex.EncodeToString(sum[:])
}

// benchSnapshot is the snapshot of one bench for one principal: now,
// timeline and the content reads share it.
func benchSnapshot(principal, key, benchID string) string {
	return snapshotOf(principal, "bench", key, benchID)
}

// sameSnapshot accepts an absent snapshot or the one this observation has.
func sameSnapshot(asked, current string) error {
	if asked != "" && asked != current {
		return ErrStale
	}
	return nil
}

// cursorFor makes a page cursor: position, prefixed with a check value tied
// to the snapshot it was made in. The check is an unkeyed hash, so it only
// catches a cursor used with another snapshot by mistake; it authenticates
// nothing. A cursor confers no access: every page re-checks the grants.
func cursorFor(snapshot, position string) string {
	sum := sha256.Sum256([]byte("superbench.web.cursor.v1\x00" + snapshot + "\x00" + position))
	return hex.EncodeToString(sum[:8]) + "_" + position
}

// position reads a cursor made by cursorFor for snapshot.
func position(snapshot, cursor string) (string, error) {
	_, pos, ok := strings.Cut(cursor, "_")
	if !ok || cursorFor(snapshot, pos) != cursor {
		return "", ErrInvalid
	}
	return pos, nil
}

func limit(o webproto.Observation) int {
	if o.Limit < 1 || o.Limit > pageSize {
		return pageSize
	}
	return o.Limit
}
