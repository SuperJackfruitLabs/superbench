package remotestate

import (
	"context"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// OIDCIdentity is a verified token as this package sees it: the policy's
// issuer name, the principal "<issuer name>:<sub>", and the grants its
// matching rules earn (remotegrant.IssuerGrant, expiring with the certificate).
type OIDCIdentity struct {
	Issuer, Principal string
	Grants            []remotegrant.Grant
}

// certificateEnd is the latest expiry a grant of mode may carry: the end of a
// certificate issued now for that mode. ok is false for any other mode.
func certificateEnd(mode string, now time.Time) (time.Time, bool) {
	switch mode {
	case remotegrant.ModeRead:
		return now.Add(remoteca.WatcherValidity), true
	case remotegrant.ModeWrite:
		return now.Add(remoteca.WriterValidity), true
	}
	return time.Time{}, false
}

// issuerCaller caches id's grants under the grant write lock, so a reload
// either precedes it (a gone rule's grant is not cached) or prunes after it.
// Each must be the issuer's own for the principal, active, ending no later
// than its mode's certificate, with its own ID. An identity holding no grant
// of mode, its own or an operator's socket grant for its principal, is
// forbidden here, before any workspace is looked up, so a token matching no
// rule learns nothing of workspaces or leases. usable is what issuance may
// choose: the grants of this identity (never one cached from an earlier
// token) and the operator's socket grants for the principal.
func (m Manager) issuerCaller(id OIDCIdentity, mode string) (c Caller, usable func(remotegrant.Grant) bool, err error) {
	if !m.OIDC || id.Issuer == "" || !strings.HasPrefix(id.Principal, id.Issuer+":") || len(id.Principal) == len(id.Issuer)+1 {
		return Caller{}, nil, ErrForbidden
	}
	if err := m.grants(); err != nil {
		return Caller{}, nil, err
	}
	c = Caller{Issuer: id.Issuer, Principal: id.Principal}
	now := m.now()
	gs := make([]remotegrant.Grant, 0, len(id.Grants))
	ids := map[string]bool{}
	for _, g := range id.Grants {
		scope, err := remotegrant.ParseScope(g.Scope)
		end, mode := certificateEnd(g.Mode, now)
		if err != nil || !mode || !g.FromIssuer() || !c.owns(g) || !g.Active(now) || g.ExpiresAt.IsZero() || g.ExpiresAt.After(end) {
			return Caller{}, nil, ErrForbidden
		}
		want := remotegrant.IssuerGrant(g.CreatedBy, g.Principal, g.Mode, scope, g.ExpiresAt)
		if g.ID != want.ID || g.Scope != want.Scope || !g.ExpiresAt.Equal(want.ExpiresAt) {
			return Caller{}, nil, ErrForbidden
		}
		gs = append(gs, want)
		ids[want.ID] = true
	}
	grantWrites.Lock()
	defer grantWrites.Unlock()
	rules := m.issuerRules(m.policy())
	held := false
	for _, g := range gs {
		if rules[g.CreatedBy] {
			m.Grants.PutIssuer(g, now)
			held = held || g.Mode == mode
		}
	}
	for _, g := range m.Grants.All() {
		held = held || remotegrant.ByOperator(g) && g.Principal == c.Principal && g.Mode == mode && g.Active(now)
	}
	if !held {
		return Caller{}, nil, ErrForbidden
	}
	return c, func(g remotegrant.Grant) bool { return c.owns(g) && (ids[g.ID] || remotegrant.ByOperator(g)) }, nil
}

// CacheWebGrants caches the issuer grants of a verified web sign-in under the
// grant write lock, only those whose rule the policy has now (none with
// remote_oidc off), so a reload either precedes it or prunes after it, never
// undone by it. It returns the grants cached.
func (m Manager) CacheWebGrants(gs []remotegrant.Grant) ([]remotegrant.Grant, error) {
	if err := m.grants(); err != nil {
		return nil, err
	}
	grantWrites.Lock()
	defer grantWrites.Unlock()
	rules, now := m.issuerRules(m.policy()), m.now()
	var out []remotegrant.Grant
	for _, g := range gs {
		if g.FromIssuer() && rules[g.CreatedBy] {
			m.Grants.PutIssuer(g, now)
			out = append(out, g)
		}
	}
	return out, nil
}

// OIDCWatchGrant caches a verified token's grants, then is WatchGrant for its
// principal with those grants and the operator's for that principal.
func (m Manager) OIDCWatchGrant(id OIDCIdentity, key string) (WatchGrant, error) {
	if m.OIDC && !m.Watchers {
		return WatchGrant{}, ErrUnavailable
	}
	_, usable, err := m.issuerCaller(id, remotegrant.ModeRead)
	if err != nil {
		return WatchGrant{}, err
	}
	return m.watchGrant(usable, key, id.Principal)
}

// OIDCWriterGrant is KeyWriterGrant for a verified token whose principal is a
// valid lease holder: the lease's holder, and one of its write grants covering.
func (m Manager) OIDCWriterGrant(ctx context.Context, id OIDCIdentity, key string) (Grant, error) {
	if !remotepolicy.ValidHolder(id.Principal) {
		return Grant{}, ErrForbidden
	}
	c, usable, err := m.issuerCaller(id, remotegrant.ModeWrite)
	if err != nil {
		return Grant{}, err
	}
	holder := func(l *model.Lease) error {
		if l == nil || l.Holder != c.Principal {
			return ErrNotHolder
		}
		return nil
	}
	var expires time.Time
	out, err := m.grant(ctx, key, holder, func(b *model.Bench) (remoteca.Claims, error) {
		g, ok := m.keyWrite(usable, b, c.Principal)
		if !ok {
			return remoteca.Claims{}, ErrForbidden
		}
		expires = g.ExpiresAt
		return remoteca.Claims{GrantID: g.ID, Principal: c.Principal}, nil
	})
	if err == nil {
		out.GrantExpiresAt = expires
	}
	return out, err
}
