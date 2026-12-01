package remoteoidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

const (
	testNow   = 1_800_000_000
	acmeURL   = "https://id.example"
	acmeAud   = "https://h-1.hosts.example"
	benchHex  = "0123456789abcdef0123456789abcdef"
	ruleAlice = `{"match":{"sub":"alice"},"grants":[{"mode":"read","scope":"label:board=brd_1"}]}`
	ruleOps   = `{"match":{"groups":"ops","team":"a"},"grants":[{"mode":"write","scope":"bench:` + benchHex + `"},{"mode":"read","scope":"label:board=brd_3"}]}`
	ruleBob   = `{"match":{"sub":"bob"},"grants":[{"mode":"read","scope":"label:board=brd_2"}]}`
)

// testKey signs with a private key and publishes its public half under kid.
type testKey struct {
	kid  string
	pub  crypto.PublicKey
	sign func([]byte) []byte
}

func edKey(kid string, seed byte) testKey {
	priv := ed25519.NewKeyFromSeed(bytes32(seed))
	return testKey{kid, priv.Public(), func(in []byte) []byte { return ed25519.Sign(priv, in) }}
}

func bytes32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

func ecKey(kid string, curve elliptic.Curve) (testKey, *ecdsa.PrivateKey) {
	priv, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		panic(err)
	}
	return testKey{kid, &priv.PublicKey, func(in []byte) []byte {
		d := sha256.Sum256(in)
		r, s, err := ecdsa.Sign(rand.Reader, priv, d[:])
		if err != nil {
			panic(err)
		}
		size := (curve.Params().BitSize + 7) / 8
		out := make([]byte, 2*size)
		r.FillBytes(out[:size])
		s.FillBytes(out[size:])
		return out
	}}, priv
}

func rsaKey(kid string, bits int) testKey {
	priv, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		panic(err)
	}
	return testKey{kid, &priv.PublicKey, func(in []byte) []byte {
		d := sha256.Sum256(in)
		sig, err := rsa.SignPKCS1v15(nil, priv, crypto.SHA256, d[:])
		if err != nil {
			panic(err)
		}
		return sig
	}}
}

type fixture struct {
	ed, ed2, other, ec, rsa, rsa1024, p384 testKey
	ecPriv                                 *ecdsa.PrivateKey
	policy                                 remotepolicy.Policy
}

var fixtureOnce = sync.OnceValue(func() *fixture {
	f := &fixture{ed: edKey("ed1", 1), ed2: edKey("ed2", 2), other: edKey("other1", 3),
		rsa: rsaKey("rsa1", 2048), rsa1024: rsaKey("rsa1024", 1024)}
	f.ec, f.ecPriv = ecKey("ec1", elliptic.P256())
	f.p384, _ = ecKey("p384", elliptic.P384())
	acme := `{"name":"acme","issuer":"` + acmeURL + `","audience":"` + acmeAud + `","max_token_seconds":600,` +
		`"jwks":{"keys":[` + jwkJSON(f.ed) + `,` + jwkJSON(f.ec) + `,` + jwkJSON(f.rsa) + `]},` +
		`"rules":[` + ruleAlice + `,` + ruleOps + `,` + ruleBob + `]}`
	other := `{"name":"other","issuer":"https://other.example","audience":"` + acmeAud + `","jwks":{"keys":[` + jwkJSON(f.other) + `]}}`
	p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` + acme + `,` + other + `]}`))
	if err != nil {
		panic(err)
	}
	f.policy = p
	return f
})

func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// jwkJSON is k's public JWK. extra members are appended verbatim.
func jwkJSON(k testKey, extra ...string) string {
	var fields []string
	switch pub := k.pub.(type) {
	case ed25519.PublicKey:
		fields = []string{`"kty":"OKP"`, `"crv":"Ed25519"`, `"x":"` + enc(pub) + `"`}
	case *ecdsa.PublicKey:
		b, err := pub.Bytes()
		if err != nil {
			panic(err)
		}
		half := (len(b) - 1) / 2
		fields = []string{`"kty":"EC"`, `"crv":"` + pub.Curve.Params().Name + `"`, `"x":"` + enc(b[1:1+half]) + `"`, `"y":"` + enc(b[1+half:]) + `"`}
	case *rsa.PublicKey:
		fields = []string{`"kty":"RSA"`, `"n":"` + enc(pub.N.Bytes()) + `"`, `"e":"` + enc(big.NewInt(int64(pub.E)).Bytes()) + `"`}
	}
	if k.kid != "" {
		fields = append(fields, `"kid":"`+k.kid+`"`)
	}
	return "{" + strings.Join(append(fields, extra...), ",") + "}"
}

func header(alg, kid string) string {
	if kid == "" {
		return `{"alg":"` + alg + `"}`
	}
	return `{"alg":"` + alg + `","kid":"` + kid + `","typ":"JWT"}`
}

// claims is a valid claim set for acme's alice; edit changes it first.
func claims(edit func(map[string]any)) string {
	c := map[string]any{"iss": acmeURL, "aud": acmeAud, "sub": "alice", "iat": testNow - 10, "exp": testNow + 290,
		"groups": []string{"ops", "dev"}, "team": "a", "jti": "j1"}
	if edit != nil {
		edit(c)
	}
	b, err := json.Marshal(c)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func mint(k testKey, hdr, cl string) []byte {
	in := enc([]byte(hdr)) + "." + enc([]byte(cl))
	return []byte(in + "." + enc(k.sign([]byte(in))))
}

// inlineKeys serves an issuer's inline JWKS, as Task 3's source will.
type inlineKeys struct{}

func (inlineKeys) Keys(_ context.Context, iss remotepolicy.Issuer, _ string) ([]JWK, error) {
	return ParseJWKS(iss.JWKS)
}

// fixedKeys hands out the same keys for every issuer.
type fixedKeys []JWK

func (f fixedKeys) Keys(context.Context, remotepolicy.Issuer, string) ([]JWK, error) { return f, nil }

type errKeys struct{ err error }

func (e errKeys) Keys(context.Context, remotepolicy.Issuer, string) ([]JWK, error) { return nil, e.err }

// clock is a settable test clock.
type clock struct{ unix int64 }

func (c *clock) now() time.Time { return time.Unix(c.unix, 0) }

func newVerifier(keys Keys) (*Verifier, *clock) {
	c := &clock{testNow}
	return NewVerifier(keys, c.now), c
}

// wantGrants lists the grants of acme's rules at the given indexes.
func wantGrants(p remotepolicy.Policy, rules ...int) []RuleGrant {
	acme, _ := p.ByIssuerName("acme")
	var out []RuleGrant
	for _, n := range rules {
		for _, g := range acme.Rules[n].Grants {
			out = append(out, RuleGrant{"issuer:acme/" + acme.Rules[n].ID, g.Mode, g.Scope})
		}
	}
	return out
}

func classOf(t testing.TB, err error) string {
	t.Helper()
	r, ok := err.(Refusal)
	if !ok {
		return "not a refusal: " + func() string {
			if err == nil {
				return "accepted"
			}
			return err.Error()
		}()
	}
	return r.Class
}
