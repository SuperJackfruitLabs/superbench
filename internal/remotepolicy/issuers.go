package remotepolicy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// MaxIssuers bounds the issuers list, MaxRules one issuer's rules, MaxRuleMatch
	// one rule's match entries and MaxInlineKeys an inline JWK Set.
	MaxIssuers, MaxRules, MaxRuleMatch, MaxInlineKeys = 8, 64, 8, 16

	// MaxWebClientIDs bounds one issuer's web client ids.
	MaxWebClientIDs = 8

	defaultMaxTokenSeconds = 900
	maxURLBytes            = 512
	maxAudienceBytes       = 256
	maxMatchValue          = 256
)

// claimPattern is a claim name a rule may match; the registered claims the
// verifier itself checks are excluded in claimAllowed.
var claimPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Rule grants its Grants to a verified token whose claims satisfy every Match
// entry. ID names the rule in grants made under it: it changes when the rule or
// its issuer's identity fields change, and not when other rules do.
type Rule struct {
	ID     string
	Match  map[string]string
	Grants []KeyGrant
}

// Issuer is one trusted token issuer. Exactly one of JWKSURI and JWKS is set;
// JWKS is the compacted inline JWK Set, whose keys the verifier parses.
type Issuer struct {
	Name, Issuer, Audience, JWKSURI string
	JWKS                            json.RawMessage
	MaxTokenSeconds                 uint32
	Rules                           []Rule
	// WebClientIDs, AuthorizationEndpoint and TokenEndpoint are the web sign-in
	// fields: all set or all empty. The single web_client_id of older files
	// parses as a one-element WebClientIDs.
	WebClientIDs                         []string
	AuthorizationEndpoint, TokenEndpoint string
}

func (p Policy) ByIssuerName(name string) (Issuer, bool) {
	for _, i := range p.Issuers {
		if i.Name == name {
			return i, true
		}
	}
	return Issuer{}, false
}

func (p Policy) ByIssuerURL(iss string) (Issuer, bool) {
	for _, i := range p.Issuers {
		if i.Issuer == iss {
			return i, true
		}
	}
	return Issuer{}, false
}

func claimAllowed(name string) bool {
	switch name {
	case "iss", "aud", "exp", "nbf", "iat", "jti":
		return false
	}
	return claimPattern.MatchString(name)
}

// httpsURL reports whether s is a plain https URL: printable ASCII, a host, no
// user information and no fragment.
func httpsURL(s string) bool {
	if len(s) == 0 || len(s) > maxURLBytes || !printable(s) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == "" && !strings.Contains(s, "#")
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// inlineJWKS checks an inline JWK Set has the shape {"keys":[{...}, ...]} with
// 1 to MaxInlineKeys objects, and returns it compacted. The walk is the
// policy's own strict one: "keys" is the only member, matched exactly, so no
// case variant or duplicate can hide keys from the count. The keys themselves
// are the verifier's to parse.
func inlineJWKS(raw json.RawMessage) (json.RawMessage, error) {
	bad := refuse(`jwks must be {"keys":[...]} with 1 to 16 key objects and nothing else`)
	d := decoder{json.NewDecoder(bytes.NewReader(raw))}
	n := 0
	seen, err := d.object(func(field string) error {
		if field != "keys" {
			return bad
		}
		return d.array(field, func() error {
			var k json.RawMessage
			if n++; n > MaxInlineKeys || d.Decode(&k) != nil || k[0] != '{' {
				return bad
			}
			return nil
		})
	})
	if err != nil || !seen["keys"] || n < 1 {
		return nil, bad
	}
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return nil, refuse("jwks is not JSON")
	}
	return out.Bytes(), nil
}

func (d decoder) issuer() (Issuer, error) {
	i := Issuer{MaxTokenSeconds: defaultMaxTokenSeconds}
	seen, err := d.object(func(field string) error {
		switch field {
		case "name":
			name, err := d.text(field)
			if err != nil || !namePattern.MatchString(name) {
				return refuse("issuer name must match " + namePattern.String())
			}
			i.Name = name
			return nil
		case "issuer":
			iss, err := d.text(field)
			if err != nil || !httpsURL(iss) {
				return refuse("issuer must be an https URL")
			}
			i.Issuer = iss
			return nil
		case "audience":
			aud, err := d.text(field)
			if err != nil || aud == "" || len(aud) > maxAudienceBytes || !printable(aud) {
				return refuse("audience must be 1 to 256 printable ASCII characters")
			}
			i.Audience = aud
			return nil
		case "jwks_uri":
			uri, err := d.text(field)
			if err != nil || !httpsURL(uri) {
				return refuse("jwks_uri must be an https URL")
			}
			i.JWKSURI = uri
			return nil
		case "jwks":
			var raw json.RawMessage
			if err := d.Decode(&raw); err != nil {
				return refuse("jwks is not JSON")
			}
			var err error
			i.JWKS, err = inlineJWKS(raw)
			return err
		case "web_client_id":
			id, err := d.webClientID(field)
			i.WebClientIDs = []string{id}
			return err
		case "web_client_ids":
			i.WebClientIDs = []string{}
			return d.array(field, func() error {
				if len(i.WebClientIDs) == MaxWebClientIDs {
					return refuse("at most 8 web_client_ids")
				}
				id, err := d.webClientID(field)
				if err != nil {
					return err
				}
				for _, have := range i.WebClientIDs {
					if have == id {
						return refuse("duplicate web client id")
					}
				}
				i.WebClientIDs = append(i.WebClientIDs, id)
				return nil
			})
		case "authorization_endpoint", "token_endpoint":
			uri, err := d.text(field)
			if err != nil || !httpsURL(uri) {
				return refuse(field + " must be an https URL")
			}
			if field == "token_endpoint" {
				i.TokenEndpoint = uri
			} else {
				i.AuthorizationEndpoint = uri
			}
			return nil
		case "max_token_seconds":
			secs, err := d.whole(field, 60, 3600)
			i.MaxTokenSeconds = uint32(secs)
			return err
		case "rules":
			i.Rules = []Rule{}
			return d.array(field, func() error {
				if len(i.Rules) == MaxRules {
					return refuse("at most 64 rules per issuer")
				}
				r, err := d.rule()
				if err != nil {
					return err
				}
				i.Rules = append(i.Rules, r)
				return nil
			})
		}
		return refuse("unknown issuer key " + field)
	})
	if err != nil {
		return Issuer{}, err
	}
	if !seen["name"] || !seen["issuer"] || !seen["audience"] {
		return Issuer{}, refuse("an issuer needs name, issuer and audience")
	}
	if seen["jwks_uri"] == seen["jwks"] {
		return Issuer{}, refuse("an issuer needs exactly one of jwks_uri and jwks")
	}
	if seen["web_client_id"] && seen["web_client_ids"] {
		return Issuer{}, refuse("give web_client_id or web_client_ids, not both")
	}
	if web := len(i.WebClientIDs) > 0; seen["authorization_endpoint"] != web || seen["token_endpoint"] != web {
		return Issuer{}, refuse("web_client_ids, authorization_endpoint and token_endpoint go together: all or none")
	}
	for _, id := range i.WebClientIDs {
		if id == i.Audience {
			return Issuer{}, refuse("web_client_id must differ from audience")
		}
	}
	for n := range i.Rules {
		i.Rules[n].ID = i.ruleID(i.Rules[n])
	}
	return i, nil
}

// webClientID reads one web client id: 1 to 256 printable ASCII characters.
func (d decoder) webClientID(field string) (string, error) {
	id, err := d.text(field)
	if err != nil || id == "" || len(id) > maxAudienceBytes || !printable(id) {
		return "", refuse(field + " must hold 1 to 256 printable ASCII characters")
	}
	return id, nil
}

func (d decoder) rule() (Rule, error) {
	var r Rule
	seen, err := d.object(func(field string) error {
		switch field {
		case "match":
			r.Match = map[string]string{}
			_, err := d.object(func(claim string) error {
				value, err := d.text(claim)
				if err != nil || !claimAllowed(claim) || len(r.Match) == MaxRuleMatch ||
					value == "" || utf8.RuneCountInString(value) > maxMatchValue {
					return refuse("a match entry needs a claim name other than iss aud exp nbf iat jti and a value of 1 to 256 characters; at most 8 entries")
				}
				r.Match[claim] = value
				return nil
			})
			if err == nil && len(r.Match) == 0 {
				return refuse("match needs 1 to 8 entries")
			}
			return err
		case "grants":
			r.Grants = []KeyGrant{}
			err := d.array(field, func() error {
				if len(r.Grants) == MaxKeyGrants {
					return refuse("at most 32 grants per rule")
				}
				g, err := d.grant()
				if err != nil {
					return err
				}
				for _, have := range r.Grants {
					if have == g {
						return refuse("duplicate grant " + g.Mode + " " + g.Scope.String())
					}
				}
				r.Grants = append(r.Grants, g)
				return nil
			})
			if err == nil && len(r.Grants) == 0 {
				return refuse("a rule needs at least one grant")
			}
			return err
		}
		return refuse("unknown rule key " + field)
	})
	if err != nil {
		return Rule{}, err
	}
	if !seen["match"] || !seen["grants"] {
		return Rule{}, refuse("a rule needs match and grants")
	}
	return r, nil
}

// ruleID is the first 16 hex of SHA-256 over the issuer's identity fields and
// the rule's canonical JSON (match keys sorted, grants in file order). It does
// not cover max_token_seconds or any other rule.
func (i Issuer) ruleID(r Rule) string {
	keys := make([]string, 0, len(r.Match))
	for k := range r.Match {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	type pair struct{ K, V string }
	type grant struct{ Mode, Scope string }
	canon := struct {
		Match  []pair
		Grants []grant
	}{}
	for _, k := range keys {
		canon.Match = append(canon.Match, pair{k, r.Match[k]})
	}
	for _, g := range r.Grants {
		canon.Grants = append(canon.Grants, grant{g.Mode, g.Scope.String()})
	}
	body, _ := json.Marshal(canon)
	source := "uri\x00" + i.JWKSURI
	if i.JWKS != nil {
		source = "jwks\x00" + string(i.JWKS)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{"superbench.issuer-rule.v1", i.Name, i.Issuer, i.Audience, source, string(body)}, "\x00")))
	return hex.EncodeToString(sum[:8])
}
