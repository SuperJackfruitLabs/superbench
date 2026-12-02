package workspacereclaim

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/initrepair"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/statestore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacepolicy"
)

// repairing is a repair continuation's owner just before readiness.
func repairing(t *testing.T) *model.Bench {
	b := released(t)
	b.Workspace.Phase = "prepared"
	b.Lease = &model.Lease{Holder: "initialization", Token: strings.Repeat("a", 48), Continuation: strings.Repeat("b", 32)}
	b.Workspace.InitializationRepair = &model.WorkspaceInitializationRepair{ID: "repair1", Digest: strings.Repeat("6", 64)}
	if err := workspacepolicy.Validate(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// A workspace finished by initialization repair is released like any other:
// readiness drops the marker, reclaim proceeds, and the key may be created again.
func TestAWorkspaceFinishedByRepairIsReclaimed(t *testing.T) {
	h := newHarness(t, repairing(t))
	if err := h.s.within(func(update func(func(benchstate.Database, *sql.Tx) error) error) error {
		return update(func(rows benchstate.Database, _ *sql.Tx) error {
			b := rows["card"]
			b.Lease, b.Workspace.Phase, b.Workspace.InitializationRepair = nil, "ready", nil
			return nil
		})
	}); err != nil {
		t.Fatal("readiness could not drop the repair marker:", err)
	}
	got, err := h.m.Reclaim(context.Background(), "card")
	if err != nil || got.Workspace.Phase != "reclaimed" || !workspacepolicy.Predecessor(got) {
		t.Fatalf("repaired workspace was not reclaimed for a new create: %v", err)
	}
}

// A record an older release finished keeps its marker; the token that could
// settle it may be gone. Reclaim settles it from the completed journal row,
// dropping the marker as it records reclaiming, and needs no token.
func TestAWorkspaceAnOlderReleaseLeftMarkedIsReclaimedWithoutAToken(t *testing.T) {
	for status, reclaimed := range map[string]bool{"completed": true, "active": false, "superseded": false, "missing": false, "other-approval": false, "other-key": false} {
		t.Run(status, func(t *testing.T) {
			b := repairing(t)
			b.Lease, b.Workspace.Phase = nil, "ready"
			h := newHarness(t, b)
			h.m.Journal = func(_ *sql.Tx, benchID, id string) (initrepair.Record, error) {
				if benchID != b.Workspace.ID || id != "repair1" || status == "missing" {
					return initrepair.Record{}, sql.ErrNoRows
				}
				j := initrepair.Record{BenchID: benchID, ID: id, Key: "card", Digest: b.Workspace.InitializationRepair.Digest, Status: status}
				if status == "other-approval" {
					j.Digest, j.Status = strings.Repeat("7", 64), "completed"
				}
				if status == "other-key" {
					j.Key, j.Status = "other", "completed"
				}
				return j, nil
			}
			got, err := h.m.Reclaim(context.Background(), "card")
			if !reclaimed {
				if !errors.Is(err, ErrConflict) || h.s.commits != 0 || h.s.rows["card"].Workspace.InitializationRepair == nil {
					t.Fatalf("an unfinished repair was reclaimed: %v", err)
				}
				return
			}
			if err != nil || got.Workspace.Phase != "reclaimed" || got.Workspace.InitializationRepair != nil || !workspacepolicy.Predecessor(got) {
				t.Fatalf("a completed repair's workspace was not reclaimed: %v", err)
			}
		})
	}
}

// A journal read failure is reported as itself, not as a repair refusal.
func TestReclaimReturnsAJournalReadFailure(t *testing.T) {
	b := repairing(t)
	b.Lease, b.Workspace.Phase = nil, "ready"
	h := newHarness(t, b)
	failure := errors.New("database is locked")
	h.m.Journal = func(*sql.Tx, string, string) (initrepair.Record, error) { return initrepair.Record{}, failure }
	if _, err := h.m.Reclaim(context.Background(), "card"); !errors.Is(err, failure) || errors.Is(err, ErrConflict) || h.s.commits != 0 {
		t.Fatalf("journal failure was not returned unchanged: %v", err)
	}
}

// The installed journal lookup reads the real row, in the reclaim's own transaction.
func TestReclaimReadsTheRealRepairJournal(t *testing.T) {
	for name, reclaimed := range map[string]bool{"completed": true, "active": false, "other-key": false} {
		t.Run(name, func(t *testing.T) {
			b := repairing(t)
			b.Lease, b.Workspace.Phase = nil, "ready"
			db, err := statestore.Open(filepath.Join(t.TempDir(), "bench.db"), false)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			r := initrepair.Record{BenchID: b.Workspace.ID, ID: "repair1", Key: "card", Digest: b.Workspace.InitializationRepair.Digest, OwnerDigest: strings.Repeat("5", 64), Plan: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(), Status: "active"}
			if name == "other-key" {
				r.Key = "other"
			}
			tx, err := db.Begin()
			if err == nil {
				err = errors.Join(initrepair.Schema(tx), initrepair.Start(tx, r))
			}
			if err == nil && name != "active" {
				err = initrepair.Complete(tx, r.BenchID, r.ID, r.Digest)
			}
			if err == nil {
				err = tx.Commit()
			}
			if err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, b)
			h.m.Within = func(fn func(workspace.Update) error) error {
				return h.s.within(func(update workspace.Update) error {
					return fn(func(change workspace.Change) error {
						tx, err := db.Begin()
						if err != nil {
							return err
						}
						defer tx.Rollback()
						return update(func(rows benchstate.Database, _ *sql.Tx) error { return change(rows, tx) })
					})
				})
			}
			got, err := h.m.Reclaim(context.Background(), "card")
			if !reclaimed {
				if !errors.Is(err, ErrConflict) || h.s.commits != 0 || h.s.rows["card"].Workspace.InitializationRepair == nil {
					t.Fatalf("an unsettled repair was reclaimed: %v", err)
				}
				return
			}
			if err != nil || got.Workspace.Phase != "reclaimed" || got.Workspace.InitializationRepair != nil {
				t.Fatalf("a completed repair's workspace was not reclaimed: %v", err)
			}
		})
	}
}
