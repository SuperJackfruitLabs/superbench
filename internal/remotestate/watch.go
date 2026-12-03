package remotestate

import (
	"database/sql"
	"errors"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
)

// KindWatch is one watcher connection's scope. It is recorded in
// remote_watch_scopes, never on the lease.
const KindWatch = "watch"

// WatchGrant is what a watcher certificate is issued for: the bench, the
// grant that covers the principal, and when that grant ends (zero: never).
type WatchGrant struct {
	Key              string
	Claims           remoteca.Claims
	WorkingDirectory string
	GrantExpiresAt   time.Time
}

// watchable is a bench a watcher may see. The lease does not matter. Phase
// ready also means any incoming transfer is complete: a ready target has no
// source dependency left.
func watchable(b *model.Bench) bool {
	w := b.Workspace
	return w != nil && w.Phase == "ready" && w.Archive == nil && w.Transfer == nil && w.InitializationRepair == nil
}

// watched admits watcher claims: the switch is on, the one bench they name is
// watchable, and their grant is cached and still covers that bench and
// principal. It never consults the lease.
func (m Manager) watched(rows benchstate.Database, c remoteca.Claims) (*model.Bench, error) {
	if !m.Watchers || m.Grants == nil || c.Mode != remotegrant.ModeRead {
		return nil, ErrRevoked
	}
	b, err := one(rows, c.BenchID)
	if err != nil || !watchable(b) {
		return nil, ErrRevoked
	}
	g, ok := m.Grants.Get(c.GrantID)
	if !ok || g.FromIssuer() && !m.OIDC || !g.Covers(grantBench(b), c.Principal, remotegrant.ModeRead, m.now(), m.policy()) {
		return nil, ErrRevoked
	}
	return b, nil
}

// outlasts reports whether a ends after b; zero is never.
func outlasts(a, b remotegrant.Grant) bool {
	return !b.ExpiresAt.IsZero() && (a.ExpiresAt.IsZero() || a.ExpiresAt.After(b.ExpiresAt))
}

// WatchGrant finds the grant that lets principal watch key's bench, among
// those c may use, preferring the longest lived, and names it in read claims.
func (m Manager) WatchGrant(c Caller, key, principal string) (WatchGrant, error) {
	return m.watchGrant(c.owns, key, principal)
}

// watchGrant is WatchGrant choosing among the grants usable.
func (m Manager) watchGrant(usable func(remotegrant.Grant) bool, key, principal string) (WatchGrant, error) {
	if err := m.grants(); err != nil {
		return WatchGrant{}, err
	}
	if !m.Watchers {
		return WatchGrant{}, ErrUnavailable
	}
	var w WatchGrant
	err := m.Prep.Read(func(rows benchstate.Database) error {
		b := rows[key]
		if b == nil || b.Workspace == nil {
			return bench.ErrNotFound
		}
		if !watchable(b) {
			return ErrConflict
		}
		if !payloadpolicy.Directory(b.Path) {
			return ErrUnavailable
		}
		now := m.now()
		var best *remotegrant.Grant
		for _, g := range m.Grants.All() {
			if usable(g) && g.Covers(grantBench(b), principal, remotegrant.ModeRead, now, m.policy()) && (best == nil || outlasts(g, *best)) {
				best = &g
			}
		}
		if best == nil {
			return ErrForbidden
		}
		w = WatchGrant{Key: key, WorkingDirectory: b.Path, GrantExpiresAt: best.ExpiresAt,
			Claims: remoteca.Claims{BenchID: b.Workspace.ID, Mode: remotegrant.ModeRead, GrantID: best.ID, Principal: principal}}
		return nil
	})
	if err != nil {
		return WatchGrant{}, err
	}
	return w, nil
}

func watchExecution(s remoteschema.WatchScope) execution.Execution {
	return execution.Execution{ID: s.ID, Root: s.Root, BootID: s.BootID, HostID: s.HostID, Phase: "running", Kind: KindWatch}
}

// OpenWatch creates a watcher connection's own scope and records it, after
// re-admitting the claims in the same transaction, so no scope is recorded
// after a fence has listed the others. A refusal fences the new scope.
func (m Manager) OpenWatch(a Admission, serial uint64) (Admission, error) {
	return m.openWatch(a, serial, "")
}

// OpenWebWatch is OpenWatch for a web session's content reads: serial 0 and
// the row naming webSession, so ending the session fences it
// (FenceWebSession), as do FenceWatchers (start, archive, reclaim) and
// CloseWatch. Removing a grant fences nothing here: the web reader closes a
// scope whose grant no longer covers before its next read.
func (m Manager) OpenWebWatch(a Admission, webSession string) (Admission, error) {
	if webSession == "" {
		return Admission{}, ErrConflict
	}
	return m.openWatch(a, 0, webSession)
}

func (m Manager) openWatch(a Admission, serial uint64, webSession string) (Admission, error) {
	if err := m.valid(); err != nil {
		return Admission{}, err
	}
	if a.Access != remotegrant.ModeRead || a.Claims.Mode != remotegrant.ModeRead {
		return Admission{}, ErrConflict
	}
	id, err := model.Nonce()
	if err != nil {
		return Admission{}, errors.Join(ErrUnavailable, err)
	}
	identity, err := m.Scopes.Create(m.root(), id)
	if err != nil {
		return Admission{}, errors.Join(ErrUnavailable, err)
	}
	s := remoteschema.WatchScope{ID: id, GrantID: a.Claims.GrantID, Principal: a.Claims.Principal, Serial: serial, Root: m.root(), BootID: identity.BootID, HostID: identity.HostID, CreatedAt: m.now(), WebSession: webSession}
	e := watchExecution(s)
	err = m.Prep.Update(func(rows benchstate.Database, tx *sql.Tx) error {
		b, err := m.watched(rows, a.Claims)
		if err != nil {
			return err
		}
		s.Key, s.BenchID = b.Key, b.Workspace.ID
		return remoteschema.InsertWatchScope(tx, s)
	})
	if err != nil {
		if !errors.Is(err, ErrRevoked) {
			err = errors.Join(ErrUnavailable, err)
		}
		return Admission{}, errors.Join(err, m.Scopes.Fence(&e))
	}
	a.Execution = e
	return a, nil
}

// watchScopes lists the recorded watch scopes of benchID, or all when it is "".
func (m Manager) watchScopes(benchID string) ([]remoteschema.WatchScope, error) {
	var out []remoteschema.WatchScope
	err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		var err error
		out, err = remoteschema.WatchScopes(tx, benchID)
		return err
	})
	return out, err
}

// fenceScopes kills each scope and then deletes the rows of those it killed. A
// scope whose kill failed keeps its row, so a later fence finds it again.
func (m Manager) fenceScopes(scopes []remoteschema.WatchScope) error {
	var failed error
	var killed []string
	for _, s := range scopes {
		e := watchExecution(s)
		if err := m.Scopes.Fence(&e); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		killed = append(killed, s.ID)
	}
	if len(killed) > 0 {
		err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
			for _, id := range killed {
				if err := remoteschema.DeleteWatchScope(tx, id); err != nil {
					return err
				}
			}
			return nil
		})
		failed = errors.Join(failed, err)
	}
	if failed != nil {
		return errors.Join(ErrUnavailable, failed)
	}
	return nil
}

// CloseWatch fences one connection's scope and deletes its row. An unknown
// scope is already closed.
func (m Manager) CloseWatch(scopeID string) error {
	if err := m.valid(); err != nil {
		return err
	}
	all, err := m.watchScopes("")
	if err != nil {
		return errors.Join(ErrUnavailable, err)
	}
	for _, s := range all {
		if s.ID == scopeID {
			return m.fenceScopes([]remoteschema.WatchScope{s})
		}
	}
	return nil
}

// EndLeftoverWatchSessions ends, as "closed" (what a clean stop records),
// every watcher session row still open. Serve calls it after
// FenceWatchers(""), when no watcher of an earlier process can be live.
func (m Manager) EndLeftoverWatchSessions() error {
	if err := m.valid(); err != nil {
		return err
	}
	return m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		return remoteschema.EndOpenReadSessions(tx, m.now(), "closed")
	})
}

// FenceWebSession fences every watch scope opened for webSession's content
// reads, on any bench. An unknown session has none.
func (m Manager) FenceWebSession(webSession string) error {
	if err := m.valid(); err != nil {
		return err
	}
	if webSession == "" {
		return ErrConflict
	}
	all, err := m.watchScopes("")
	if err != nil {
		return errors.Join(ErrUnavailable, err)
	}
	var mine []remoteschema.WatchScope
	for _, s := range all {
		if s.WebSession == webSession {
			mine = append(mine, s)
		}
	}
	return m.fenceScopes(mine)
}

// FenceWatchers fences every recorded watch scope of benchID, or every one
// when benchID is "". It does not consult the switch: a scope left from
// before watchers were turned off is still fenced.
func (m Manager) FenceWatchers(benchID string) error {
	if err := m.valid(); err != nil {
		return err
	}
	scopes, err := m.watchScopes(benchID)
	if err != nil {
		return errors.Join(ErrUnavailable, err)
	}
	return m.fenceScopes(scopes)
}
