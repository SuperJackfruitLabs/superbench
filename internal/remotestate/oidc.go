package remotestate

import (
	"context"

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

// issuerCaller caches id's grants under the grant write lock, so a reload
// either precedes it (a gone rule's grant is not cached) or prunes after it.
// Each must be the issuer's own for the principal, active, with its own ID.
func (m Manager) issuerCaller(id OIDCIdentity) (Caller, error) {
	if !m.OIDC || id.Issuer == "" || id.Principal == "" {
		return Caller{}, ErrForbidden
	}
	if err := m.grants(); err != nil {
		return Caller{}, err
	}
	c := Caller{Issuer: id.Issuer, Principal: id.Principal}
	now := m.now()
	gs := make([]remotegrant.Grant, 0, len(id.Grants))
	for _, g := range id.Grants {
		scope, err := remotegrant.ParseScope(g.Scope)
		if err != nil || !g.FromIssuer() || !c.owns(g) || !g.Active(now) || g.ExpiresAt.IsZero() {
			return Caller{}, ErrForbidden
		}
		want := remotegrant.IssuerGrant(g.CreatedBy, g.Principal, g.Mode, scope, g.ExpiresAt)
		if g.ID != want.ID || g.Scope != want.Scope || !g.ExpiresAt.Equal(want.ExpiresAt) {
			return Caller{}, ErrForbidden
		}
		gs = append(gs, want)
	}
	grantWrites.Lock()
	defer grantWrites.Unlock()
	rules := m.issuerRules(m.policy())
	for _, g := range gs {
		if rules[g.CreatedBy] {
			m.Grants.PutIssuer(g, now)
		}
	}
	return c, nil
}

// OIDCWatchGrant caches a verified token's grants, then is WatchGrant for its
// principal with its issuer's grants and the operator's for that principal.
func (m Manager) OIDCWatchGrant(id OIDCIdentity, key string) (WatchGrant, error) {
	if m.OIDC && !m.Watchers {
		return WatchGrant{}, ErrUnavailable
	}
	c, err := m.issuerCaller(id)
	if err != nil {
		return WatchGrant{}, err
	}
	return m.WatchGrant(c, key, c.Principal)
}

// OIDCWriterGrant is KeyWriterGrant for a verified token whose principal is a
// valid lease holder: the lease's holder, and an issuer write grant covering.
func (m Manager) OIDCWriterGrant(ctx context.Context, id OIDCIdentity, key string) (Grant, error) {
	if !remotepolicy.ValidHolder(id.Principal) {
		return Grant{}, ErrForbidden
	}
	c, err := m.issuerCaller(id)
	if err != nil {
		return Grant{}, err
	}
	holder := func(l *model.Lease) error {
		if l == nil || l.Holder != c.Principal {
			return ErrNotHolder
		}
		return nil
	}
	return m.grant(ctx, key, holder, func(b *model.Bench) (remoteca.Claims, error) {
		g, ok := m.keyWrite(c, b, c.Principal)
		if !ok {
			return remoteca.Claims{}, ErrForbidden
		}
		return remoteca.Claims{GrantID: g.ID, Principal: c.Principal}, nil
	})
}
