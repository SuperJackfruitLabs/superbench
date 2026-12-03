package remoteoidc

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strconv"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

const (
	// Skew is the clock difference allowed on exp, nbf and iat, in seconds.
	Skew = 60

	// MinNonce and MaxNonce bound a web nonce in bytes (the treaty contract).
	MinNonce = 16
	MaxNonce = 128

	maxDate = 1 << 40 // NumericDate ceiling; keeps exp+Skew far from overflow
)

// Keys yields the candidate keys of an issuer for a token whose header names
// kid ("" when it names none). An error that is a Refusal refuses the token
// with that class; any other error is ErrUnavailable.
type Keys interface {
	Keys(ctx context.Context, iss remotepolicy.Issuer, kid string) ([]JWK, error)
}

// Identity is a verified token: the issuer's name, the principal
// "<issuer name>:<sub>", the grants of every rule the claims match, and the
// token's exp.
type Identity struct {
	Issuer, Principal string
	Grants            []RuleGrant
	ExpiresAt         time.Time
}

// RuleGrant is one grant of a matching rule. CreatedBy names the issuer and
// rule: "issuer:<name>/<rule id>".
type RuleGrant struct {
	CreatedBy, Mode string
	Scope           benchlabels.Scope
}

// Verifier verifies tokens and remembers each one it accepts until its exp
// plus Skew. It is safe for concurrent use.
type Verifier struct {
	Keys Keys
	Now  func() time.Time

	mu     sync.Mutex
	seen   map[[32]byte]entry
	warned map[string]bool // rules skipped for naming the host scope, logged once
}

func NewVerifier(keys Keys, now func() time.Time) *Verifier {
	if now == nil {
		now = time.Now
	}
	return &Verifier{Keys: keys, Now: now, seen: map[[32]byte]entry{}}
}

// Verify accepts a compact JWS from an issuer in p (Rulings 3 to 5): the
// header, the issuer named by the unverified iss, the key, the signature, then
// audience, subject and lifetime, and last single use, so only a fully valid
// token is remembered. A token matching no rule is accepted with no grants.
// Refusals are Refusal values (errors.Is ErrToken), naming the issuer once iss
// matched one; ErrUnavailable means the token could not be judged now, and
// TooOften (also ErrUnavailable) that its principal holds MaxPerPrincipal live
// tokens.
func (v *Verifier) Verify(ctx context.Context, p remotepolicy.Policy, token []byte) (Identity, error) {
	return v.check(ctx, p, token, expect{})
}

// VerifyWeb is Verify for the web sign-in (Ruling 4): aud must hold any
// listed web client id of the issuer (never its audience), and the token's
// nonce must equal nonce, a value of MinNonce to MaxNonce bytes. Both kinds
// of token share one replay set.
func (v *Verifier) VerifyWeb(ctx context.Context, p remotepolicy.Policy, token []byte, nonce string) (Identity, error) {
	return v.check(ctx, p, token, expect{web: true, nonce: nonce})
}

// expect is what a token must carry beyond a valid signature: for the web, the
// web client id as audience and a nonce.
type expect struct {
	web   bool
	nonce string
}

func (v *Verifier) check(ctx context.Context, p remotepolicy.Policy, token []byte, want expect) (Identity, error) {
	t, err := split(token)
	if err != nil {
		return Identity{}, err
	}
	alg, kid, hasKid, err := checkHeader(t.header)
	if err != nil {
		return Identity{}, err
	}
	iss, _ := t.claims["iss"].(string)
	issuer, ok := p.ByIssuerURL(iss)
	if iss == "" || !ok {
		return Identity{}, refuse(ClassIssuer)
	}
	id, err := v.verify(ctx, issuer, t, alg, kid, hasKid, want)
	var r Refusal
	var often TooOften
	switch {
	case errors.As(err, &r):
		return Identity{}, Refusal{Class: r.Class, Issuer: issuer.Name}
	case errors.As(err, &often):
		return Identity{}, TooOften{Issuer: issuer.Name}
	case err != nil:
		return Identity{}, err // ErrUnavailable or replayFull: verify keeps no source's text
	}
	return id, nil
}

// verify is Verify once the token's iss has chosen issuer.
func (v *Verifier) verify(ctx context.Context, issuer remotepolicy.Issuer, t compact, alg, kid string, hasKid bool, want expect) (Identity, error) {
	if want.web && len(issuer.WebClientIDs) == 0 {
		return Identity{}, refuse(ClassAudience)
	}
	if v.Keys == nil {
		return Identity{}, ErrUnavailable
	}
	keys, err := v.Keys.Keys(ctx, issuer, kid)
	if err != nil {
		var r Refusal
		if errors.As(err, &r) {
			return Identity{}, Refusal{Class: r.Class}
		}
		return Identity{}, ErrUnavailable // never the source's text: it may hold the kid
	}
	pub, ok := selectKey(keys, alg, kid, hasKid)
	if !ok {
		return Identity{}, refuse(ClassUnknownKey)
	}
	if !verifySignature(alg, pub, t.signingInput, t.sig) {
		return Identity{}, refuse(ClassSignature)
	}
	now := v.now().Unix()
	exp, err := checkClaims(t.claims, issuer, now, want)
	if err != nil {
		return Identity{}, err
	}
	id := Identity{
		Issuer:    issuer.Name,
		Principal: issuer.Name + ":" + t.claims["sub"].(string),
		ExpiresAt: time.Unix(exp, 0).UTC(),
	}
	for _, r := range issuer.Rules {
		if v.hostRule(issuer.Name, r) {
			continue
		}
		if matches(r.Match, t.claims) {
			for _, g := range r.Grants {
				id.Grants = append(id.Grants, RuleGrant{issuerCreator(issuer.Name, r.ID), g.Mode, g.Scope})
			}
		}
	}
	if err := v.remember(sha256.Sum256(t.signingInput), id.Principal, exp+Skew, now); err != nil {
		return Identity{}, err
	}
	return id, nil
}

// hostRule reports whether r names the host scope, which only an operator may
// grant: such a rule is skipped, and logged once per rule.
func (v *Verifier) hostRule(issuer string, r remotepolicy.Rule) bool {
	for _, g := range r.Grants {
		if !g.Scope.Host {
			continue
		}
		v.mu.Lock()
		first := !v.warned[r.ID]
		if v.warned == nil {
			v.warned = map[string]bool{}
		}
		v.warned[r.ID] = true
		v.mu.Unlock()
		if first {
			log.Printf("remote oidc: issuer %s rule %s names the host scope, which only an operator may grant; the rule is skipped", issuer, r.ID)
		}
		return true
	}
	return false
}

func (v *Verifier) now() time.Time {
	if v.Now == nil {
		return time.Now()
	}
	return v.Now()
}

// checkClaims checks aud, exp, iat, nbf and sub after the signature, and
// returns exp.
func checkClaims(c map[string]any, issuer remotepolicy.Issuer, now int64, want expect) (int64, error) {
	// A token naming both kinds of audience could stand in for either: refused.
	// The door takes the issuer's audience and no web client id; the web takes
	// any listed web client id and not the audience.
	holds := func(id string) bool { return audienceHolds(c["aud"], id) }
	webHeld := slices.ContainsFunc(issuer.WebClientIDs, holds)
	if want.web && (!webHeld || holds(issuer.Audience)) || !want.web && (!holds(issuer.Audience) || webHeld) {
		return 0, refuse(ClassAudience)
	}
	if want.web && !nonceHolds(c["nonce"], want.nonce) {
		return 0, refuse(ClassNonce)
	}
	exp, okExp := numericDate(c["exp"])
	iat, okIat := numericDate(c["iat"])
	nbf, okNbf := numericDate(c["nbf"])
	if _, has := c["nbf"]; !okExp || !okIat || has && !okNbf || exp <= iat {
		return 0, refuse(ClassLifetime)
	}
	sub, _ := c["sub"].(string)
	if sub == "" || !benchlabels.ValidPrincipal(issuer.Name+":"+sub) {
		return 0, refuse(ClassSubject)
	}
	switch {
	case now >= exp+Skew:
		return 0, refuse(ClassExpired)
	case okNbf && nbf > now+Skew:
		return 0, refuse(ClassNotYetValid)
	case iat > now+Skew:
		return 0, refuse(ClassIssuedInFuture)
	case exp-iat > int64(issuer.MaxTokenSeconds):
		return 0, refuse(ClassLifetime)
	}
	return exp, nil
}

// nonceHolds: the nonce claim is a string equal to want, which is MinNonce to
// MaxNonce bytes. The comparison takes the same time wherever the two differ.
func nonceHolds(got any, want string) bool {
	s, ok := got.(string)
	return ok && len(want) >= MinNonce && len(want) <= MaxNonce &&
		subtle.ConstantTimeCompare([]byte(s), []byte(want)) == 1
}

// audienceHolds: aud is the audience, or an array of strings containing it.
func audienceHolds(aud any, want string) bool {
	switch a := aud.(type) {
	case string:
		return a == want
	case []any:
		found := false
		for _, item := range a {
			s, ok := item.(string)
			if !ok {
				return false
			}
			found = found || s == want
		}
		return found
	}
	return false
}

// numericDate accepts a whole number of seconds in [0, maxDate] written
// without fraction or exponent.
func numericDate(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	return i, err == nil && i >= 0 && i <= maxDate
}

// matches reports whether every match entry holds: the claim is a string equal
// to the value, or an array containing that string. An empty match never holds.
func matches(match map[string]string, claims map[string]any) bool {
	for name, want := range match {
		if !claimHolds(claims[name], want) {
			return false
		}
	}
	return len(match) > 0
}

func claimHolds(v any, want string) bool {
	switch v := v.(type) {
	case string:
		return v == want
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

// issuerCreator is the CreatedBy of a grant made under rule ruleID of issuer
// name (Ruling 7). remotegrant.IssuerCreator is its twin (this package may not
// import remotegrant); the two must stay equal.
func issuerCreator(name, ruleID string) string { return "issuer:" + name + "/" + ruleID }
