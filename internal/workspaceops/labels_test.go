package workspaceops

import (
	"context"
	"reflect"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
)

func labelled(r protocolv2.Request, kv ...string) protocolv2.Request {
	r.Labels = map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		r.Labels[kv[i]] = kv[i+1]
	}
	return r
}

func stored(t *testing.T, m Manager) (map[string]string, uint32) {
	t.Helper()
	rows := snapshot(t, m)
	if len(rows) != 1 {
		t.Fatal("expected one record", len(rows))
	}
	return rows[0].Workspace.Labels, rows[0].Workspace.LabelsBy
}

func TestLabelsDoNotChangeCreationID(t *testing.T) {
	_, r := fixture(t)
	plain, err := CreationID(r, 42)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []protocolv2.Request{labelled(r, "card", "a"), labelled(r, "board", "b", "card", "c")} {
		if id, err := CreationID(other, 42); err != nil || id != plain {
			t.Fatal("labels changed the creation ID", err)
		}
	}
	// The pre-labels identity of this exact request, so labels never move it.
	fixed := protocolv2.Request{Version: protocolv2.Version, Operation: "create", Key: "k", RequestID: "creation", CheckpointRepository: "api"}
	const golden = "5455c65a6eefaf8f7bd27696147740589b0448ba4765acc6d2fdb2939c2b9436"
	if id, _ := CreationID(fixed, 42); id != golden {
		t.Fatal("creation ID drifted:", id)
	}
}

func TestCreateRecordsLabelsAndCreator(t *testing.T) {
	m, r := fixture(t)
	r = labelled(r, "board", "brd_x1", "card", "card_ABC123")
	out, err := m.Execute(context.Background(), r, 997)
	if err != nil || out == nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out.Workspace.Workspace.Labels, r.Labels) || out.Workspace.Workspace.LabelsBy != 997 {
		t.Fatal("reply omitted labels", out.Workspace.Workspace.Labels)
	}
	if l, by := stored(t, m); !reflect.DeepEqual(l, r.Labels) || by != 997 {
		t.Fatal("record", l, by)
	}
}

func TestReplayKeepsLabels(t *testing.T) {
	m, r := fixture(t)
	r = labelled(r, "card", "a")
	create(t, m, r)
	create(t, m, r)
	if l, by := stored(t, m); !reflect.DeepEqual(l, map[string]string{"card": "a"}) || by != 42 {
		t.Fatal(l, by)
	}
}

func TestReplayWithOtherLabelsKeepsStored(t *testing.T) {
	m, r := fixture(t)
	create(t, m, labelled(r, "card", "a"))
	create(t, m, labelled(r, "card", "b", "board", "x"))
	create(t, m, r)
	if l, by := stored(t, m); !reflect.DeepEqual(l, map[string]string{"card": "a"}) || by != 42 {
		t.Fatal(l, by)
	}
}

func TestReplayAddsLabelsToUnlabelled(t *testing.T) {
	m, r := fixture(t)
	create(t, m, r)
	if l, _ := stored(t, m); l != nil {
		t.Fatal("unlabelled create stored labels", l)
	}
	out := create(t, m, labelled(r, "card", "a"))
	if out.Workspace.Workspace.Labels["card"] != "a" || out.Workspace.Workspace.LabelsBy != 42 {
		t.Fatal("reply omitted recorded labels")
	}
	if l, by := stored(t, m); !reflect.DeepEqual(l, map[string]string{"card": "a"}) || by != 42 {
		t.Fatal(l, by)
	}
	create(t, m, r)
	create(t, m, labelled(r, "card", "z"))
	if l, by := stored(t, m); !reflect.DeepEqual(l, map[string]string{"card": "a"}) || by != 42 {
		t.Fatal("labels changed on later replay", l, by)
	}
}

func TestRecoverRecordsLabels(t *testing.T) {
	m, r := fixture(t)
	source := create(t, m, r).Workspace
	yes := true
	rec := protocolv2.Request{Version: protocolv2.Version, Operation: "recover", Key: "recovered", RequestID: "recover-source", Initialize: &yes, Repositories: r.Repositories,
		Source: &protocolv2.Source{Repository: r.Repositories[0].Repository, BenchID: source.Workspace.ID, Commit: source.Workspace.Checkpoint.Seal, ManifestSHA256: source.Workspace.Checkpoint.Digest}}
	rec = labelled(rec, "board", "brd_x1")
	out, err := m.Execute(context.Background(), rec, 997)
	if err != nil || out == nil {
		t.Fatal(err)
	}
	w := out.Workspace.Workspace
	if !reflect.DeepEqual(w.Labels, rec.Labels) || w.LabelsBy != 997 {
		t.Fatal("recover omitted labels", w.Labels, w.LabelsBy)
	}
}
