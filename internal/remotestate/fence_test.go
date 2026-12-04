package remotestate

import (
	"context"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
)

func session(t *testing.T, f *fixture, g Grant) int64 {
	t.Helper()
	a, err := f.m.Admit(g.Claims)
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.m.SessionStarted(a, remoteschema.SessionRecord{Serial: 9, Fingerprint: "SHA256:client", Source: "100.64.0.9:50000", Kind: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A writer's fence (release, stop, stop_admin) ends only the writer's
// sessions. A watcher on the same bench keeps running, so its audit row stays
// open until the watcher itself ends, with its own reason.
func TestFenceEndsOnlyTheWritersSessions(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	writer := session(t, f, g)
	watching(t, f)
	f.add(t, operator, "alice", "", "card", time.Time{})
	watcher, err := f.m.SessionStarted(f.opened(t, "alice", 7), remoteschema.SessionRecord{Serial: 7, Fingerprint: "SHA256:watcher", Source: "100.64.0.9:50001", Kind: "exec", CommandName: "git"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.Fence(context.Background(), "card", f.token, false); err != nil {
		t.Fatal(err)
	}
	ended := func() map[int64]string {
		s, err := f.m.Status("card", 10)
		if err != nil || len(s.Sessions) != 2 {
			t.Fatal(s, err)
		}
		out := map[int64]string{}
		for _, x := range s.Sessions {
			out[x.ID] = x.Access + ":" + x.EndReason
		}
		return out
	}
	if got := ended(); got[writer] != "write:fenced" || got[watcher] != "read:" {
		t.Fatal("after the writer's fence", got)
	}
	if err := f.m.SessionEnded(watcher, 3, 4, "revoked"); err != nil {
		t.Fatal(err)
	}
	if got := ended(); got[writer] != "write:fenced" || got[watcher] != "read:revoked" {
		t.Fatal("after the watcher ended", got)
	}
}
