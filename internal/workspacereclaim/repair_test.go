package workspacereclaim

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/initrepair"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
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
	for status, reclaimed := range map[string]bool{"completed": true, "active": false, "superseded": false, "missing": false, "other-approval": false} {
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
