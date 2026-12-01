package remotestate

import (
	"context"
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// ErrNotHolder refuses a key-list write: the bench's lease is not held for
// the key's principal.
var ErrNotHolder = errors.New("the workspace's lease is not held for this principal")

// policy is the remote policy as of now: a reload shows at the next call.
func (m Manager) policy() remotepolicy.Policy { return m.Policy.Load() }

// Lookup names the key caller whose listed public key has this fingerprint.
// With the remote_keys switch off nobody is listed.
func (m Manager) Lookup(fingerprint string) (Caller, bool) {
	if !m.Keys {
		return Caller{}, false
	}
	k, ok := m.policy().ByFingerprint(fingerprint)
	if !ok {
		return Caller{}, false
	}
	return Caller{Key: k.Name, Principal: k.Principal}, true
}

// ReloadPolicy serves p from now on, coordinators included, swaps the cached
// key-list grants for p's (none with remote_keys off) and drops every issuer
// grant made under a rule p no longer has (all with remote_oidc off), under the
// grant write lock. On an error nothing changes. What p no longer covers is
// cut by the sweep.
func (m Manager) ReloadPolicy(p remotepolicy.Policy) error {
	if m.Policy == nil || m.Grants == nil {
		return ErrUnavailable
	}
	var gs []remotegrant.Grant
	if m.Keys {
		gs = remotegrant.KeyListGrants(p, m.now())
	}
	grantWrites.Lock()
	defer grantWrites.Unlock()
	m.Policy.Store(p)
	m.Grants.ReplaceKeyList(gs)
	rules := m.issuerRules(p)
	m.Grants.PruneIssuers(func(createdBy string) bool { return rules[createdBy] })
	return nil
}

// issuerRules is the creator of every issuer rule of p: what an issuer grant
// may name to stay cached. None with remote_oidc off.
func (m Manager) issuerRules(p remotepolicy.Policy) map[string]bool {
	out := map[string]bool{}
	for _, i := range p.Issuers {
		for _, r := range i.Rules {
			out[remotegrant.IssuerCreator(i.Name, r.ID)] = m.OIDC
		}
	}
	return out
}

// keyWrite is the write grant that lets principal write b: lowest ID first
// among those usable. ok is false when there is none.
func (m Manager) keyWrite(usable func(remotegrant.Grant) bool, b *model.Bench, principal string) (remotegrant.Grant, bool) {
	now, p := m.now(), m.policy()
	var best remotegrant.Grant
	ok := false
	for _, g := range m.Grants.All() {
		if usable(g) && g.Covers(grantBench(b), principal, remotegrant.ModeWrite, now, p) && (!ok || g.ID < best.ID) {
			best, ok = g, true
		}
	}
	return best, ok
}

// KeyWriterGrant is Grant for a listed key: the lease's holder, compared in
// place of its token, must be the key's principal, and one of the key's write
// grants must cover the bench. It records or reuses the lease's remote
// execution as Grant does, and its claims also name that grant and principal.
func (m Manager) KeyWriterGrant(ctx context.Context, c Caller, key string) (Grant, error) {
	if c.Key == "" || !m.Keys {
		return Grant{}, ErrForbidden
	}
	if err := m.grants(); err != nil {
		return Grant{}, err
	}
	holder := func(l *model.Lease) error {
		if l == nil || c.Principal == "" || l.Holder != c.Principal {
			return ErrNotHolder
		}
		return nil
	}
	return m.grant(ctx, key, holder, func(b *model.Bench) (remoteca.Claims, error) {
		g, ok := m.keyWrite(c.owns, b, c.Principal)
		if !ok {
			return remoteca.Claims{}, ErrForbidden
		}
		return remoteca.Claims{GrantID: g.ID, Principal: c.Principal}, nil
	})
}
