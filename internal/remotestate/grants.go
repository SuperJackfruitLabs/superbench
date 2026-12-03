package remotestate

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
)

// ErrForbidden refuses a grant or watch operation the caller's role does not
// permit: a coordinator outside its ceiling or lifetime, or touching a grant
// it did not make.
var ErrForbidden = errors.New("remote grant forbidden")

// ErrHostScope refuses a non-operator's grant of the host scope. It wraps
// ErrForbidden, so errors.Is(err, ErrForbidden) holds too.
var ErrHostScope = fmt.Errorf("%w: the host scope is an operator's alone", ErrForbidden)

// grantWrites orders each grant write with its cache update. Without it an
// idempotent add returning a row could reach the cache after a concurrent
// removal of that row had dropped it, and admit a removed grant.
var grantWrites sync.Mutex

// Caller is who asks for a grant or watch operation. Coordinator is the
// remote policy name the uid acts as; "" with no Key or Issuer is an operator.
// A key caller (Key is its key-list entry name, Principal that entry's
// principal) and an issuer caller (Issuer is the policy's issuer name,
// Principal the token's) have no uid and may only use grants.
type Caller struct {
	UID                                 uint32
	Coordinator, Key, Issuer, Principal string
}

// CallerFor names uid's role for grant and watch operations. A uid the policy
// lists acts as that coordinator even when it is also an operator; otherwise
// an operator uid is an operator, and any other uid may not ask.
func (m Manager) CallerFor(uid uint32, operators map[uint32]bool) (Caller, bool) {
	if c, ok := m.policy().ByUID(uid); ok {
		return Caller{UID: uid, Coordinator: c.Name}, true
	}
	if operators[uid] {
		return Caller{UID: uid}, true
	}
	return Caller{}, false
}

// creator is the CreatedBy of a grant c adds: "" for an issuer caller, which
// adds none, so no insert can take it for the operator.
func (c Caller) creator() string {
	if c.Issuer != "" {
		return ""
	}
	if c.Key != "" {
		return remotegrant.KeyListCreator(c.Key)
	}
	if c.Coordinator != "" {
		return remotegrant.CoordinatorCreator(c.Coordinator)
	}
	return remotegrant.OperatorCreator(c.UID)
}

// owns reports whether c may see and use g: an operator any grant but the
// key list's and issuers' (P28), a coordinator only its own, a key its own
// entry's grants and an issuer caller its own issuer's grants for its
// principal, each also the operator's socket grants for its principal.
func (c Caller) owns(g remotegrant.Grant) bool {
	if c.Issuer != "" {
		name, ok := g.IssuerName()
		return c.Principal != "" && g.Principal == c.Principal && (ok && name == c.Issuer || remotegrant.ByOperator(g))
	}
	if c.Key != "" {
		return g.CreatedBy == c.creator() || remotegrant.ByOperator(g) && g.Principal == c.Principal
	}
	return c.Coordinator == "" && !g.FromKeyList() && !g.FromIssuer() || c.creator() != "" && g.CreatedBy == c.creator()
}

// ReadGrants is the active read grants c may use, as the SSH door's watcher
// certificates choose among them: for a listed key, its own entry's and the
// operator's socket grants for its principal. The web sign-in link of a key
// carries these, so a key signs in to the web with the grants it watches
// with.
func (m Manager) ReadGrants(c Caller) ([]remotegrant.Grant, error) {
	if err := m.grants(); err != nil {
		return nil, err
	}
	now := m.now()
	var out []remotegrant.Grant
	for _, g := range m.Grants.All() {
		if c.owns(g) && g.Mode == remotegrant.ModeRead && g.Active(now) {
			out = append(out, g)
		}
	}
	return out, nil
}

func (m Manager) grants() error {
	if err := m.valid(); err != nil {
		return err
	}
	if m.Grants == nil {
		return ErrUnavailable
	}
	return nil
}

// ActiveGrants reads the grants neither removed nor expired, from the store
// (remotegrant.LoadActive): what benchd's grant cache starts with.
func (m Manager) ActiveGrants() ([]remotegrant.Grant, error) {
	if err := m.valid(); err != nil {
		return nil, err
	}
	var out []remotegrant.Grant
	err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		var err error
		out, err = remotegrant.LoadActive(tx, m.now())
		return err
	})
	return out, err
}

// grantBench is what the one grant check knows of a record.
func grantBench(b *model.Bench) remotegrant.Bench {
	return remotegrant.Bench{ID: b.Workspace.ID, Labels: b.Workspace.Labels, LabelsBy: b.Workspace.LabelsBy}
}

// AddGrant adds a read grant for principal on scope, or on key's current
// bench ID. A coordinator's must expire within its max_grant_hours and stay
// inside its ceiling. The database is written first, then the cache.
func (m Manager) AddGrant(c Caller, principal, scope, key string, expires time.Time) (remotegrant.Grant, error) {
	if err := m.grants(); err != nil {
		return remotegrant.Grant{}, err
	}
	if c.Key != "" || c.Issuer != "" || c.creator() == "" {
		return remotegrant.Grant{}, ErrForbidden
	}
	if (scope == "") == (key == "") {
		return remotegrant.Grant{}, remotegrant.ErrGrant
	}
	grantWrites.Lock()
	defer grantWrites.Unlock()
	var g remotegrant.Grant
	err := m.Prep.Update(func(rows benchstate.Database, tx *sql.Tx) error {
		if key != "" {
			b := rows[key]
			if b == nil || b.Workspace == nil {
				return bench.ErrNotFound
			}
			scope = "bench:" + b.Workspace.ID
		}
		parsed, err := remotegrant.ParseScope(scope)
		if err != nil {
			return err
		}
		if parsed.Host && c.Coordinator != "" {
			return ErrHostScope
		}
		if c.Coordinator != "" {
			if err := m.coordinatorMay(c, rows, parsed, expires); err != nil {
				return err
			}
		}
		g, err = remotegrant.Insert(tx, remotegrant.Grant{Principal: principal, Scope: scope, Mode: remotegrant.ModeRead, CreatedBy: c.creator(), ExpiresAt: expires}, m.now())
		return err
	})
	if err != nil {
		return remotegrant.Grant{}, err
	}
	m.Grants.Put(g)
	return g, nil
}

// coordinatorMay checks a coordinator's grant at add time: an expiry in
// (now, now+max_grant_hours], and a scope inside its ceiling through the one
// ceiling check, InCeiling. A bench scope names an existing bench whose
// labels it set; a label scope must match a ceiling selector itself.
func (m Manager) coordinatorMay(c Caller, rows benchstate.Database, scope remotegrant.Scope, expires time.Time) error {
	p, ok := m.policy().ByName(c.Coordinator)
	if !ok || p.UID != c.UID {
		return ErrForbidden
	}
	now, at := m.now(), expires.UTC().Truncate(time.Second)
	if expires.IsZero() || !at.After(now) || at.After(now.Add(time.Duration(p.MaxGrantHours)*time.Hour)) {
		return ErrForbidden
	}
	if scope.BenchID == "" {
		if !p.InCeiling(map[string]string{scope.Label.Key: scope.Label.Value}, p.UID) {
			return ErrForbidden
		}
		return nil
	}
	b, err := one(rows, scope.BenchID)
	if err != nil || !p.InCeiling(b.Workspace.Labels, b.Workspace.LabelsBy) {
		return ErrForbidden
	}
	return nil
}

// RemoveGrant removes grant id: an operator any, a coordinator only its own, a
// key or issuer caller none. A key-list or issuer grant is never removed here;
// the policy file owns it.
// The database is written first, then the cache. Once the body has removed
// the row the cache drops it whatever the write then reports, because a
// commit whose close failed looks like a failed write; an id the store no
// longer holds active (not_found, as on a retry) is dropped too. A missing
// cache entry only refuses.
func (m Manager) RemoveGrant(c Caller, id string) (remotegrant.Grant, error) {
	if err := m.grants(); err != nil {
		return remotegrant.Grant{}, err
	}
	if c.Key != "" || c.Issuer != "" {
		return remotegrant.Grant{}, ErrForbidden
	}
	// Under the lock: a reload or PutIssuer may cache id between check and drop.
	grantWrites.Lock()
	defer grantWrites.Unlock()
	if cached, ok := m.Grants.Get(id); ok && (cached.FromKeyList() || cached.FromIssuer()) {
		return remotegrant.Grant{}, ErrForbidden
	}
	var g remotegrant.Grant
	removed := false
	err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		var err error
		if g, err = remotegrant.Remove(tx, id, m.now()); err == nil && !c.owns(g) {
			err = ErrForbidden // rolls the removal back
		}
		removed = err == nil
		return err
	})
	if removed || errors.Is(err, remotegrant.ErrNotFound) {
		m.Grants.Drop(id)
	}
	if err != nil {
		return remotegrant.Grant{}, err
	}
	return g, nil
}

// ListGrants lists the active grants c may see, oldest first, never those of
// the key list: for principal
// when set, and when key is set only those covering that key's bench.
func (m Manager) ListGrants(c Caller, principal, key string) ([]remotegrant.Grant, error) {
	if err := m.grants(); err != nil {
		return nil, err
	}
	var b *remotegrant.Bench
	if key != "" {
		err := m.Prep.Read(func(rows benchstate.Database) error {
			r := rows[key]
			if r == nil || r.Workspace == nil {
				return bench.ErrNotFound
			}
			v := grantBench(r)
			b = &v
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	now := m.now()
	out := []remotegrant.Grant{}
	for _, g := range m.Grants.All() {
		if g.Active(now) && !g.FromKeyList() && c.owns(g) && (principal == "" || g.Principal == principal) &&
			(b == nil || g.Covers(*b, g.Principal, g.Mode, now, m.policy())) {
			out = append(out, g)
		}
	}
	return out, nil
}
