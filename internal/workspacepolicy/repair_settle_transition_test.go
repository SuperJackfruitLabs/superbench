package workspacepolicy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/checkpointset"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacepolicy"
)

// repairing is a repair continuation's owner just before readiness: prepared,
// held, its complete checkpoint recorded and its repair marker current.
func repairing(t *testing.T) *model.Bench {
	t.Helper()
	b := aggregate()
	b.ProjectID, b.QuotaBytes, b.QuotaInodes = 17, 1<<30, 1000
	b.Workspace.Phase = "prepared"
	b.Workspace.Preparation = []model.WorkspacePreparation{{Name: "api", Digest: strings.Repeat("1", 64)}}
	c := &model.WorkspaceCheckpoint{GenerationID: strings.Repeat("e", 32), Members: []model.WorkspaceCommit{{Name: "api", Commit: b.Workspace.Members[0].Source}}}
	m, err := workspacepolicy.Manifest(b, c)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m)
	c.Digest, c.Seal = checkpointset.Digest(raw), strings.Repeat("f", 40)
	b.Workspace.Checkpoint = c
	b.Workspace.InitializationRepair = &model.WorkspaceInitializationRepair{ID: "repair1", Digest: strings.Repeat("6", 64)}
	if err := workspacepolicy.Validate(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// settled is the readiness that drops the marker: ready, unleased.
func settled(b *model.Bench) *model.Bench {
	c := workspace.Clone(b)
	c.Lease, c.Workspace.Phase, c.Workspace.InitializationRepair = nil, "ready", nil
	return c
}

func transition(old, next *model.Bench) error {
	if err := benchstate.Validate(benchstate.Database{"card": next}); err != nil {
		return err
	}
	return benchstate.ValidateTransition(benchstate.Capture(benchstate.Database{"card": old}), benchstate.Database{"card": next})
}

func TestCompletedRepairDropsItsMarkerWithReadiness(t *testing.T) {
	old := repairing(t)
	if err := transition(old, settled(old)); err != nil {
		t.Fatal("readiness could not settle the repair marker:", err)
	}
	// A record an older release left ready with its marker settles in place.
	legacy := repairing(t)
	legacy.Lease, legacy.Workspace.Phase = nil, "ready"
	if err := transition(legacy, settled(legacy)); err != nil {
		t.Fatal("a ready record could not settle its repair marker:", err)
	}
	// So does its reclaim, in the write that records reclaiming.
	reclaiming := settled(legacy)
	reclaiming.Workspace.Phase = "reclaiming"
	if err := transition(legacy, reclaiming); err != nil {
		t.Fatal("reclaim could not settle the repair marker:", err)
	}
	// Reclaiming is never reached straight from an initialization owner.
	direct := settled(old)
	direct.Workspace.Phase = "reclaiming"
	if err := transition(old, direct); err == nil {
		t.Fatal("an initialization owner was reclaimed with its marker dropped")
	}
}

func TestRepairMarkerDropRefusesEveryOtherChange(t *testing.T) {
	for name, change := range map[string]func(old, next *model.Bench){
		"not-ready": func(_, next *model.Bench) {
			next.Workspace.Phase = "prepared"
			next.Lease = &model.Lease{Holder: "initialization", Token: strings.Repeat("a", 48), Continuation: strings.Repeat("b", 32)}
		},
		"lease-kept": func(old, next *model.Bench) { next.Lease = workspace.Clone(old).Lease },
		"ready-leased": func(old, next *model.Bench) {
			old.Workspace.Phase = "ready"
			old.Lease = &model.Lease{Holder: "worker", Token: strings.Repeat("8", 32), Continuation: strings.Repeat("9", 32)}
			next.Lease = workspace.Clone(old).Lease
		},
		"materializing": func(old, _ *model.Bench) { old.Workspace.Phase = "materializing" },
		"pending":       func(_, next *model.Bench) { next.Workspace.Pending = next.Workspace.Checkpoint },
		"archive":       func(_, next *model.Bench) { next.Workspace.Archive = &model.WorkspaceArchive{} },
		"checkpoint":    func(_, next *model.Bench) { next.Workspace.Checkpoint.Seal = strings.Repeat("0", 40) },
		"preparation": func(_, next *model.Bench) {
			next.Workspace.Preparation = []model.WorkspacePreparation{{Name: "api", Digest: strings.Repeat("2", 64)}}
		},
		"unmerged": func(_, next *model.Bench) {
			next.Workspace.Unmerged = []model.WorkspaceMergeEvidence{{Name: "api"}}
		},
		"quota":    func(_, next *model.Bench) { next.ProjectID, next.QuotaBytes, next.QuotaInodes = 9, 4096, 1024 },
		"identity": func(_, next *model.Bench) { next.Workspace.ID = strings.Repeat("f", 32) },
	} {
		t.Run(name, func(t *testing.T) {
			old := repairing(t)
			next := settled(old)
			change(old, next)
			if err := benchstate.ValidateTransition(benchstate.Capture(benchstate.Database{"card": old}), benchstate.Database{"card": next}); err == nil {
				t.Fatal("dropping the repair marker carried a forbidden change")
			}
		})
	}
	// No route adds a marker to a ready record.
	ready := settled(repairing(t))
	marked := workspace.Clone(ready)
	marked.Workspace.InitializationRepair = &model.WorkspaceInitializationRepair{ID: "repair1", Digest: strings.Repeat("6", 64)}
	if err := benchstate.ValidateTransition(benchstate.Capture(benchstate.Database{"card": ready}), benchstate.Database{"card": marked}); err == nil {
		t.Fatal("a ready record gained a repair marker")
	}
}
