package workspaceapi

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacediscard"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspaceops"
)

func TestDiscardRefusalsAndDoubtKeepTheirOwnAnswers(t *testing.T) {
	for _, c := range []struct {
		err     error
		status  int
		code    string
		message string
	}{
		{errors.Join(workspacediscard.ErrTooLarge, errors.New("private cause")), 409, "conflict", workspacediscard.ErrTooLarge.Message},
		{errors.Join(workspacediscard.ErrNoCheckpoint, errors.New("task branch differs")), 409, "conflict", "workspace has no confirmed checkpoint to return to"},
		{&workspacediscard.InDoubt{ID: strings.Repeat("4", 32), Cause: errors.New("private cause")}, 503, "operation_in_doubt", "discard did not finish; the changes are retained as " + strings.Repeat("4", 32) + "; inspect the workspace"},
	} {
		status, code, message := ErrorStatus(c.err)
		if status != c.status || code != c.code || message != c.message || len(message) > 256 {
			t.Fatalf("%v: %d %s %q", c.err, status, code, message)
		}
	}
}

func discarded(paths []string) (protocolv2.Request, *workspaceops.Result) {
	b := &model.Bench{Key: "card", Path: "/data/benches/card", QuotaBytes: 1 << 30, QuotaInodes: 1000, Lease: &model.Lease{Holder: "worker"},
		Workspace: &model.Workspace{ID: strings.Repeat("1", 32), Phase: "ready", CheckpointRepository: "m00",
			Checkpoint: &model.WorkspaceCheckpoint{GenerationID: strings.Repeat("2", 32), Digest: strings.Repeat("3", 64), Seal: strings.Repeat("a", 40)}}}
	d := &workspacediscard.Result{Bench: b, ID: strings.Repeat("4", 32), Retained: "/state/workspace-discards/card/" + strings.Repeat("4", 32)}
	for n := 0; n < 32; n++ {
		name := fmt.Sprintf("m%02d", n)
		b.Workspace.Members = append(b.Workspace.Members, model.WorkspaceMember{Name: name})
		b.Workspace.Checkpoint.Members = append(b.Workspace.Checkpoint.Members, model.WorkspaceCommit{Name: name, Commit: strings.Repeat("c", 40)})
		d.Members = append(d.Members, workspacediscard.Member{Name: name, Checkpoint: strings.Repeat("c", 40), Head: strings.Repeat("e", 40), Paths: 9, FirstPaths: paths})
	}
	return protocolv2.Request{Version: protocolv2.Version, Operation: "discard", Key: "card", LeaseToken: strings.Repeat("f", 32), RequestID: "discard-1"}, &workspaceops.Result{Workspace: b, Discard: d}
}

// Every member names five paths when they fit the growth response; when
// they would not, fewer are named, and the response still validates.
func TestDiscardResponseFitsTheGrowthLimit(t *testing.T) {
	short := []string{"a", "b", "c", "d", "e"}
	r, out := discarded(short)
	result, proof, err := Operation(r, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Envelope(r, result, proof, nil); err != nil {
		t.Fatal("discard response refused", err)
	}
	if got := result.(*protocolv2.DiscardOutcome).Discard.Members[31].FirstPaths; len(got) != 5 {
		t.Fatalf("short paths trimmed: %q", got)
	}
	wide := strings.Repeat("<&>", 85) // 255 bytes, six on the wire each
	r, out = discarded([]string{wide, wide, wide, wide, wide})
	result, proof, err = Operation(r, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Envelope(r, result, proof, nil); err != nil {
		t.Fatal("wide discard response refused", err)
	}
	named := result.(*protocolv2.DiscardOutcome).Discard.Members[0]
	if len(named.FirstPaths) >= 5 || named.Paths != 9 {
		t.Fatalf("wide paths not trimmed to fit: %d of %d", len(named.FirstPaths), named.Paths)
	}
}
