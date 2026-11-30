//go:build linux

package remoteaccess

import (
	"database/sql"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// N2: a watcher's session row a previous process left open (an unclean stop
// never recorded its end) is ended "closed" when Serve starts, as a clean
// stop would have ended it; a writer's open row is left to its lease's fence.
func TestServeEndsLeftoverWatcherSessionRows(t *testing.T) {
	f := newWatchFixture(t, "card")
	m, err := remotestate.ForStore(f.ops.Store, f.scopes)
	if err != nil {
		t.Fatal(err)
	}
	var writer, watcher int64
	err = m.Prep.Update(func(rows benchstate.Database, tx *sql.Tx) error {
		r := remoteschema.SessionRecord{Serial: 1, Key: "card", BenchID: rows["card"].Workspace.ID, Fingerprint: "SHA256:x", Source: "100.64.0.9:5", Kind: "exec", CommandName: "git", StartedAt: m.Now()}
		if writer, err = remoteschema.StartSession(tx, r); err != nil {
			return err
		}
		r.Access, r.GrantID, r.Principal = "read", "0123456789abcdef0123456789abcdef", principal
		watcher, err = remoteschema.StartSession(tx, r)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.serve(t)
	s, _ := f.status(t, "card")
	ended := map[int64]string{}
	for _, x := range s.Sessions {
		ended[x.ID] = x.Access + ":" + x.EndReason
	}
	if ended[writer] != "write:" || ended[watcher] != "read:closed" {
		t.Fatalf("after Serve: %v", ended)
	}
}
