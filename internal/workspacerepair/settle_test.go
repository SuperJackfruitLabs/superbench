package workspacerepair_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/initrepair"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacerepair"
)

// repaired runs a whole repair and returns its continuation capability.
func (f *fixture) repaired() string {
	f.t.Helper()
	f.stop()
	r := f.claim(f.inspect(), "repair1")
	out, err := f.m.Continue(context.Background(), "card", "repair1", r.GrantToken)
	must(f.t, err)
	if out == nil || out.Phase != "ready" || out.GrantToken != "" || out.RootPath == "" {
		f.t.Fatal("repair did not publish readiness")
	}
	return r.GrantToken
}

func (f *fixture) journal(id string) initrepair.Record {
	f.t.Helper()
	var j initrepair.Record
	must(f.t, f.sql(func(tx *sql.Tx) (err error) { j, err = initrepair.Get(tx, f.initial.Workspace.ID, id); return err }))
	return j
}

// write replaces the record directly, as an older release left it.
func (f *fixture) write(b *model.Bench) {
	f.t.Helper()
	raw, err := json.Marshal(b)
	must(f.t, err)
	must(f.t, f.sql(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE benches SET record=? WHERE key='card'", string(raw))
		return err
	}))
}

func TestContinueSettlesTheRepairMarkerAndReplaysFromTheJournal(t *testing.T) {
	f := newFixture(t, nil)
	token := f.repaired()
	b := f.row()
	if b.Lease != nil || b.Workspace.Phase != "ready" || b.Workspace.InitializationRepair != nil {
		t.Fatal("completed repair kept its marker", b.Workspace.InitializationRepair)
	}
	if j := f.journal("repair1"); j.Status != "completed" {
		t.Fatal("repair journal not completed:", j.Status)
	}
	ready := f.stateBytes()
	for i := 0; i < 2; i++ {
		again, err := f.m.Continue(context.Background(), "card", "repair1", token)
		must(t, err)
		if again == nil || again.Phase != "ready" || again.RepairID != "repair1" || again.GrantToken != "" || again.RootPath == "" || !bytes.Equal(ready, f.stateBytes()) {
			t.Fatal("completed continuation did not replay unchanged")
		}
	}
	for name, call := range map[string]func() (*workspacerepair.Result, error){
		"wrong-token": func() (*workspacerepair.Result, error) {
			return f.m.Continue(context.Background(), "card", "repair1", strings.Repeat("f", 48))
		},
		"unknown-epoch": func() (*workspacerepair.Result, error) {
			return f.m.Continue(context.Background(), "card", "repair2", token)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := call(); err == nil || out != nil {
				t.Fatal("settled repair replayed for the wrong capability")
			}
			if !bytes.Equal(ready, f.stateBytes()) {
				t.Fatal("refused replay changed state")
			}
		})
	}
}

func TestContinueSettlesARecordAnOlderReleaseLeftMarked(t *testing.T) {
	f := newFixture(t, nil)
	token := f.repaired()
	legacy := f.row()
	legacy.Workspace.InitializationRepair = &model.WorkspaceInitializationRepair{ID: "repair1", Digest: f.journal("repair1").Digest}
	f.write(legacy)
	if f.row().Workspace.InitializationRepair == nil {
		t.Fatal("fixture did not restore the old marker")
	}
	if _, err := f.m.Continue(context.Background(), "card", "repair1", strings.Repeat("f", 48)); err == nil || f.row().Workspace.InitializationRepair == nil {
		t.Fatal("a wrong capability settled the repair")
	}
	out, err := f.m.Continue(context.Background(), "card", "repair1", token)
	must(t, err)
	if out == nil || out.Phase != "ready" || out.GrantToken != "" || f.row().Workspace.InitializationRepair != nil || f.row().Lease != nil {
		t.Fatal("continuation did not settle the marked ready record")
	}
}
