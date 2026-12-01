package remoteoidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"errors"
	"fmt"
	"math/big"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// MaxJWKS bounds a JWK Set document in bytes.
const MaxJWKS = 64 << 10

var errJWKS = errors.New("invalid JWK set")

// JWK is one usable public signing key. Alg and Use are as published, empty
// when absent; a key is never used for an algorithm other than its Alg, nor
// with a Use other than "sig".
type JWK struct {
	Kid, Alg, Use string
	Public        crypto.PublicKey
}

// ParseJWKS reads a JWK Set: a strict JSON object (no duplicate members at
// any depth) with a "keys" array of objects. It keeps OKP/Ed25519, EC/P-256
// and RSA keys of 2048 to 8192 bits; it skips keys of another type or curve,
// smaller or larger RSA keys and keys whose use is not "sig". A key with
// malformed parameters or private members refuses the whole set, as does a set
// with no usable key.
func ParseJWKS(raw []byte) ([]JWK, error) {
	if len(raw) > MaxJWKS {
		return nil, fmt.Errorf("%w: larger than %d bytes", errJWKS, MaxJWKS)
	}
	set, err := strictObject(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: not a strict JSON object", errJWKS)
	}
	list, ok := set["keys"].([]any)
	if !ok {
		return nil, fmt.Errorf("%w: keys must be an array", errJWKS)
	}
	var out []JWK
	for n, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: key %d is not an object", errJWKS, n)
		}
		key, usable, why := parseJWK(m)
		if why != "" {
			return nil, fmt.Errorf("%w: key %d: %s", errJWKS, n, why)
		}
		if usable {
			out = append(out, key)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: no usable signing key", errJWKS)
	}
	return out, nil
}

// parseJWK returns the key, whether it is usable, and why it is malformed.
func parseJWK(m map[string]any) (JWK, bool, string) {
	for _, private := range []string{"d", "p", "q", "dp", "dq", "qi", "oth", "k"} {
		if _, ok := m[private]; ok {
			return JWK{}, false, "private key material"
		}
	}
	text := map[string]string{}
	for _, name := range []string{"kty", "kid", "alg", "use", "crv", "x", "y", "n", "e"} {
		if v, ok := m[name]; ok {
			s, ok := v.(string)
			if !ok {
				return JWK{}, false, name + " must be a string"
			}
			text[name] = s
		}
	}
	key := JWK{Kid: text["kid"], Alg: text["alg"], Use: text["use"]}
	if key.Use != "" && key.Use != "sig" {
		return JWK{}, false, ""
	}
	field := func(name string, size int) ([]byte, bool) {
		b, ok := segment([]byte(text[name]))
		return b, ok && (size == 0 || len(b) == size)
	}
	switch text["kty"] {
	case "":
		return JWK{}, false, "kty is required"
	case "OKP":
		if text["crv"] != "Ed25519" {
			return JWK{}, false, ""
		}
		x, ok := field("x", ed25519.PublicKeySize)
		if !ok {
			return JWK{}, false, "x must be 32 bytes of base64url"
		}
		key.Public = ed25519.PublicKey(x)
	case "EC":
		if text["crv"] != "P-256" {
			return JWK{}, false, ""
		}
		x, okX := field("x", 32)
		y, okY := field("y", 32)
		if !okX || !okY {
			return JWK{}, false, "x and y must be 32 bytes of base64url"
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			return JWK{}, false, "point is not on P-256"
		}
		key.Public = pub
	case "RSA":
		n, okN := field("n", 0)
		e, okE := field("e", 0)
		if !okN || !okE || len(e) == 0 || len(e) > 4 || n[0] == 0 || e[0] == 0 {
			return JWK{}, false, "n and e must be base64url without leading zeros, e at most 4 bytes"
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if pub.E < 3 || pub.E%2 == 0 || pub.N.Bit(0) == 0 {
			return JWK{}, false, "modulus and exponent must be odd, exponent at least 3"
		}
		if !rsaSane(pub) {
			return JWK{}, false, ""
		}
		key.Public = pub
	default:
		return JWK{}, false, ""
	}
	return key, true, ""
}

// usable reports whether k may verify a token signed with alg.
func usable(k JWK, alg string) bool {
	return (k.Use == "" || k.Use == "sig") && (k.Alg == "" || k.Alg == alg) && keyFits(alg, k.Public)
}

// selectKey picks the one key for alg: with a kid, the one usable key carrying
// it; without, the set's only usable key. Any other count finds none.
func selectKey(keys []JWK, alg, kid string, hasKid bool) (crypto.PublicKey, bool) {
	var found []crypto.PublicKey
	for _, k := range keys {
		if usable(k, alg) && (!hasKid || k.Kid == kid) {
			found = append(found, k.Public)
		}
	}
	if len(found) != 1 {
		return nil, false
	}
	return found[0], true
}

// CheckPolicy refuses a policy whose inline JWK Set does not parse with at
// least one usable key, so a bad key refuses the file at load.
func CheckPolicy(p remotepolicy.Policy) error {
	for _, i := range p.Issuers {
		if i.JWKS == nil {
			continue
		}
		if _, err := ParseJWKS(i.JWKS); err != nil {
			return fmt.Errorf("%w: issuer %s: %v", remotepolicy.ErrPolicy, i.Name, err)
		}
	}
	return nil
}
