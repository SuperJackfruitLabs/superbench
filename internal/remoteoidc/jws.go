// Package remoteoidc verifies the short-lived tokens (compact JWS) that trusted
// OIDC issuers in the remote policy sign, on the standard library only. A
// verified token yields an Identity: the principal "<issuer name>:<sub>" and
// the grants of every rule its claims match. Each token is accepted once.
//
// A token is a bearer secret: no error, refusal or log line built from this
// package carries token bytes or claim values. Refusals name only their class.
package remoteoidc

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strings"
	"unicode/utf8"
)

const (
	// MaxToken bounds a compact token in bytes.
	MaxToken = 8 << 10

	algEdDSA, algES256, algRS256 = "EdDSA", "ES256", "RS256"

	maxDepth  = 16
	maxKidLen = 256
)

var (
	// ErrToken is matched by every Refusal: the token is not accepted.
	ErrToken = errors.New("token not accepted")
	// ErrUnavailable means the token could not be judged now: the issuer's keys
	// cannot be had, the replay set is full, or the caller is asking too often
	// (TooOften).
	ErrUnavailable = errors.New("issuer keys unavailable")

	errJSON = errors.New("not strict JSON")
	b64     = base64.RawURLEncoding.Strict()
)

// Refusal classes. They are the only detail a refusal carries.
const (
	ClassMalformed      = "malformed"
	ClassHeader         = "header"
	ClassAlgorithm      = "algorithm"
	ClassIssuer         = "issuer"
	ClassUnknownKey     = "unknown_key"
	ClassSignature      = "signature"
	ClassAudience       = "audience"
	ClassLifetime       = "lifetime"
	ClassExpired        = "expired"
	ClassNotYetValid    = "not_yet_valid"
	ClassIssuedInFuture = "issued_in_future"
	ClassSubject        = "subject"
	ClassReplayed       = "replayed"
	ClassNonce          = "nonce"
)

// Refusal is a token refused for Class. Issuer is the policy's name for the
// issuer the token's iss matched, "" when it matched none; it is policy data,
// never a claim. Error returns the class alone, and errors.Is(r, ErrToken)
// holds.
type Refusal struct{ Class, Issuer string }

func (r Refusal) Error() string        { return r.Class }
func (r Refusal) Is(target error) bool { return target == ErrToken }

func refuse(class string) error { return Refusal{Class: class} }

// compact is a split token. signingInput aliases the caller's bytes.
type compact struct {
	signingInput   []byte
	header, claims map[string]any
	sig            []byte
}

// split decodes a compact JWS: exactly three non-empty unpadded base64url
// segments, the first two strict JSON objects.
func split(token []byte) (compact, error) {
	if len(token) == 0 || len(token) > MaxToken {
		return compact{}, refuse(ClassMalformed)
	}
	parts := bytes.SplitN(token, []byte("."), 4)
	if len(parts) != 3 {
		return compact{}, refuse(ClassMalformed)
	}
	hdr, ok1 := segment(parts[0])
	payload, ok2 := segment(parts[1])
	sig, ok3 := segment(parts[2])
	if !ok1 || !ok2 || !ok3 {
		return compact{}, refuse(ClassMalformed)
	}
	header, err := strictObject(hdr)
	if err != nil {
		return compact{}, refuse(ClassMalformed)
	}
	claims, err := strictObject(payload)
	if err != nil {
		return compact{}, refuse(ClassMalformed)
	}
	return compact{token[:len(parts[0])+1+len(parts[1])], header, claims, sig}, nil
}

// segment decodes non-empty unpadded base64url. It checks the alphabet itself
// because the decoder skips CR and LF.
func segment(s []byte) ([]byte, bool) {
	if len(s) == 0 {
		return nil, false
	}
	for _, c := range s {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return nil, false
		}
	}
	out := make([]byte, b64.DecodedLen(len(s)))
	n, err := b64.Decode(out, s)
	return out[:n], err == nil
}

// checkHeader accepts exactly the members alg, kid and typ, each a string,
// with alg one of EdDSA, ES256 and RS256, and kid 1 to 256 printable ASCII
// characters without spaces. crit, jku, x5u, jwk, x5c and every
// other member refuse.
func checkHeader(h map[string]any) (alg, kid string, hasKid bool, err error) {
	for name := range h {
		if name != "alg" && name != "kid" && name != "typ" {
			return "", "", false, refuse(ClassHeader)
		}
	}
	for _, v := range h {
		if _, ok := v.(string); !ok {
			return "", "", false, refuse(ClassMalformed)
		}
	}
	alg, _ = h["alg"].(string)
	if alg != algEdDSA && alg != algES256 && alg != algRS256 {
		return "", "", false, refuse(ClassAlgorithm)
	}
	kid, hasKid = h["kid"].(string)
	if hasKid && (kid == "" || len(kid) > maxKidLen || strings.ContainsFunc(kid, func(r rune) bool { return r < 0x21 || r > 0x7e })) {
		return "", "", false, refuse(ClassMalformed)
	}
	return alg, kid, hasKid, nil
}

// verifySignature checks sig over input under alg. ES256 takes only the
// 64-byte r||s form, never DER; RS256 is PKCS #1 v1.5 with SHA-256.
func verifySignature(alg string, pub crypto.PublicKey, input, sig []byte) bool {
	if !keyFits(alg, pub) {
		return false
	}
	switch alg {
	case algEdDSA:
		return ed25519.Verify(pub.(ed25519.PublicKey), input, sig)
	case algES256:
		if len(sig) != 64 {
			return false
		}
		digest := sha256.Sum256(input)
		r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
		return ecdsa.Verify(pub.(*ecdsa.PublicKey), digest[:], r, s)
	case algRS256:
		digest := sha256.Sum256(input)
		return rsa.VerifyPKCS1v15(pub.(*rsa.PublicKey), crypto.SHA256, digest[:], sig) == nil
	}
	return false
}

// keyFits reports whether pub is a key alg may use: a 32-byte Ed25519 key for
// EdDSA, a P-256 key for ES256, an RSA key of 2048 to 8192 bits with an odd
// modulus and an odd exponent of at least 3 for RS256.
func keyFits(alg string, pub crypto.PublicKey) bool {
	switch k := pub.(type) {
	case ed25519.PublicKey:
		return alg == algEdDSA && len(k) == ed25519.PublicKeySize
	case *ecdsa.PublicKey:
		return alg == algES256 && k != nil && k.Curve == elliptic.P256() && k.X != nil && k.Y != nil
	case *rsa.PublicKey:
		return alg == algRS256 && k != nil && rsaSane(k)
	}
	return false
}

func rsaSane(k *rsa.PublicKey) bool {
	return k.N != nil && k.N.BitLen() >= 2048 && k.N.BitLen() <= 8192 && k.N.Bit(0) == 1 && k.E >= 3 && k.E <= 1<<31-1 && k.E%2 == 1
}

// strictObject parses one JSON object: valid UTF-8, no duplicate keys at any
// depth, nesting at most maxDepth, nothing after it. Numbers stay json.Number.
func strictObject(raw []byte) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errJSON
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := walk(d, 0)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errJSON
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errJSON
	}
	return m, nil
}

func walk(d *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errJSON
	}
	token, err := d.Token()
	if err != nil {
		return nil, errJSON
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	var v any
	switch delim {
	case '{':
		m := map[string]any{}
		for d.More() {
			token, err := d.Token()
			key, ok := token.(string)
			if err != nil || !ok {
				return nil, errJSON
			}
			if _, dup := m[key]; dup {
				return nil, errJSON
			}
			if m[key], err = walk(d, depth+1); err != nil {
				return nil, err
			}
		}
		v, delim = m, '}'
	case '[':
		a := []any{}
		for d.More() {
			item, err := walk(d, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, item)
		}
		v, delim = a, ']'
	default:
		return nil, errJSON
	}
	if token, err := d.Token(); err != nil || token != delim {
		return nil, errJSON
	}
	return v, nil
}
