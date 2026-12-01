package remotegrant

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// IssuerCreator names a grant made under rule ruleID of issuer name, as
// remoteoidc's rule grants do. Such grants live in memory only.
func IssuerCreator(issuerName, ruleID string) string {
	return issuerPrefix + issuerName + "/" + ruleID
}

// IssuerName is the issuer that made g; ok is false unless g's creator is a
// well-formed IssuerCreator.
func (g Grant) IssuerName() (name string, ok bool) {
	rest, ok := strings.CutPrefix(g.CreatedBy, issuerPrefix)
	if !ok {
		return "", false
	}
	name, rule, ok := strings.Cut(rest, "/")
	if !ok || name == "" || rule == "" || strings.Contains(rule, "/") {
		return "", false
	}
	return name, true
}

// FromIssuer reports whether g was made under a token issuer's rule.
func (g Grant) FromIssuer() bool {
	_, ok := g.IssuerName()
	return ok
}

// IssuerGrant is what a verified token earns under one grant of a matching
// rule, expiring with its certificate. The ID hashes creator, principal, mode
// and scope: the same claims earn it again, any change another.
func IssuerGrant(createdBy, principal, mode string, scope Scope, expires time.Time) Grant {
	s := scope.String()
	sum := sha256.Sum256([]byte(strings.Join([]string{"superbench.issuer-grant.v1", createdBy, principal, mode, s}, "\x00")))
	return Grant{ID: hex.EncodeToString(sum[:16]), Principal: principal, Scope: s, Mode: mode, CreatedBy: createdBy,
		ExpiresAt: expires.UTC().Truncate(time.Second)}
}

// PutIssuer caches issuer grant g or extends the cached one to a later expiry,
// after dropping the issuer grants expired at now. A grant not from an issuer,
// or with no expiry, is ignored.
func (c *Cache) PutIssuer(g Grant, now time.Time) {
	if !g.FromIssuer() || g.ExpiresAt.IsZero() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, cached := range c.grants {
		if cached.FromIssuer() && !cached.Active(now) {
			delete(c.grants, id)
		}
	}
	if cached, ok := c.grants[g.ID]; ok && cached.FromIssuer() && cached.ExpiresAt.After(g.ExpiresAt) {
		g.ExpiresAt = cached.ExpiresAt
	}
	if g.Active(now) {
		c.grants[g.ID] = g
	}
}

// PruneIssuers drops every cached issuer grant whose creator keep refuses.
func (c *Cache) PruneIssuers(keep func(createdBy string) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, g := range c.grants {
		if g.FromIssuer() && !keep(g.CreatedBy) {
			delete(c.grants, id)
		}
	}
}
