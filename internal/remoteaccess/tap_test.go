package remoteaccess

import (
	"io"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/termmirror"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspaceprep"
)

// tapAccess is an Access serving one bench "ws-1" whose lease, held by
// "alice", runs the supervised execution "r1".
func tapAccess() *Access {
	rows := benchstate.Database{
		"k":    {Key: "k", Workspace: &model.Workspace{ID: "ws-1"}, Lease: &model.Lease{Holder: "alice", Execution: &model.Execution{ID: "r1"}}},
		"idle": {Key: "idle", Workspace: &model.Workspace{ID: "ws-2"}, Lease: &model.Lease{Holder: "bob"}},
	}
	read := func(fn func(benchstate.Database) error) error { return fn(rows) }
	return &Access{mirror: termmirror.New(time.Now), state: remotestate.Manager{Prep: workspaceprep.Manager{Read: read}}}
}

func TestUnknownRunNoTap(t *testing.T) {
	a := tapAccess()
	for _, p := range []string{"/state/run-r2.log", "/state/run-.log", "/state/run-r1.txt", "/state/r1.log", ""} {
		if w := a.tap(p); w != nil {
			t.Fatalf("%q got a tap", p)
		}
	}
	// Not serving: no state to resolve through, so no tap.
	idle := &Access{mirror: termmirror.New(time.Now)}
	if w := idle.tap("/state/run-r1.log"); w != nil {
		t.Fatal("a tap before Serve")
	}
	if a.mirror.Live("ws-1") || a.mirror.Live("ws-2") {
		t.Fatal("an unknown run marked a bench live")
	}
}

func TestRunMarksLive(t *testing.T) {
	a := tapAccess()
	sub, err := a.mirror.Subscribe("ws-1", "carol")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	w := a.tap("/state/run-r1.log")
	if w == nil || !a.mirror.Live("ws-1") {
		t.Fatal("a leased run is not live", w)
	}
	if n, err := w.Write([]byte("hello\r\n")); n != 7 || err != nil {
		t.Fatal(n, err)
	}
	var got strings.Builder
	for deadline := time.After(5 * time.Second); !strings.Contains(got.String(), "hello"); {
		select {
		case p := <-sub.C:
			got.Write(p)
		case <-deadline:
			t.Fatalf("watcher got %q", got.String())
		}
	}
	if !strings.Contains(got.String(), "── lease: alice ──\r\n") {
		t.Fatalf("no lease mark before the run's output: %q", got.String())
	}
	w.(io.Closer).Close()
	if a.mirror.Live("ws-1") {
		t.Fatal("a finished run is still live")
	}
}

// What a run prints before its tap resolves is kept up to one ring's worth.
func TestPendingMatchesTheRing(t *testing.T) {
	if output.PendingBytes != termmirror.RingBytes {
		t.Fatal(output.PendingBytes, termmirror.RingBytes)
	}
}

func TestTapRunsSetsOutputTap(t *testing.T) {
	t.Cleanup(func() { output.Tap = nil })
	a := tapAccess()
	a.TapRuns()
	if output.Tap == nil || output.Tap("/state/run-r1.log") == nil {
		t.Fatal("output.Tap does not reach the access's mirror")
	}
}
