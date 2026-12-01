package remoteoidc

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

func TestParseJWKS(t *testing.T) {
	f := fixtureOnce()
	x25519 := `{"kty":"OKP","crv":"X25519","x":"` + enc(make([]byte, 32)) + `"}`
	set := `{"keys":[` + jwkJSON(f.ed, `"use":"sig"`, `"alg":"EdDSA"`) + `,` + jwkJSON(f.ec) + `,` + jwkJSON(f.rsa) + `,` +
		jwkJSON(f.rsa1024) + `,` + jwkJSON(f.p384) + `,` + jwkJSON(f.ed2, `"use":"enc"`) + `,` + x25519 + `,{"kty":"oct"},{"kty":"EC","crv":"P-521"}],"extra":1}`
	keys, err := ParseJWKS([]byte(set))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 3 || keys[0].Kid != "ed1" || keys[0].Use != "sig" || keys[0].Alg != "EdDSA" || keys[1].Kid != "ec1" || keys[2].Kid != "rsa1" {
		t.Fatalf("%+v", keys)
	}
	if !usable(keys[0], algEdDSA) || !usable(keys[1], algES256) || !usable(keys[2], algRS256) || usable(keys[0], algES256) {
		t.Fatal("usable")
	}
	if pub, ok := keys[0].Public.(ed25519.PublicKey); !ok || !pub.Equal(f.ed.pub) {
		t.Fatal("ed25519 key differs")
	}

	ecBytes := strings.Split(jwkJSON(f.ec), `"y":"`)[0]
	offCurve := ecBytes + `"y":"` + enc(make([]byte, 32)) + `","kid":"bad"}`
	edX := `"x":"` + enc([]byte(f.ed.pub.(ed25519.PublicKey))) + `"`
	refused := map[string]string{
		"empty":                   ``,
		"not an object":           `[]`,
		"no keys":                 `{}`,
		"keys not an array":       `{"keys":{}}`,
		"key not an object":       `{"keys":["x"]}`,
		"duplicate keys member":   `{"keys":[` + jwkJSON(f.ed) + `],"keys":[` + jwkJSON(f.other) + `]}`,
		"key duplicate member":    `{"keys":[{"kty":"OKP","crv":"Ed25519",` + edX + `,` + edX + `}]}`,
		"key duplicate kty":       `{"keys":[{"kty":"oct","kty":"OKP","crv":"Ed25519",` + edX + `}]}`,
		"trailing data":           `{"keys":[` + jwkJSON(f.ed) + `]} {}`,
		"only unusable keys":      `{"keys":[` + jwkJSON(f.rsa1024) + `,` + x25519 + `]}`,
		"no kty":                  `{"keys":[{"crv":"Ed25519",` + edX + `}]}`,
		"kid not a string":        `{"keys":[{"kty":"OKP","crv":"Ed25519",` + edX + `,"kid":1}]}`,
		"ed25519 x short":         `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + enc(make([]byte, 31)) + `"}]}`,
		"ed25519 x padded":        `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + enc(make([]byte, 32)) + `="}]}`,
		"ec off the curve":        `{"keys":[` + offCurve + `]}`,
		"ec y missing":            `{"keys":[` + ecBytes + `"kid":"bad"}]}`,
		"rsa even exponent":       `{"keys":[` + strings.Replace(jwkJSON(f.rsa), `"e":"AQAB"`, `"e":"AQAC"`, 1) + `]}`,
		"rsa exponent one":        `{"keys":[` + strings.Replace(jwkJSON(f.rsa), `"e":"AQAB"`, `"e":"AQ"`, 1) + `]}`,
		"rsa exponent over int32": `{"keys":[` + strings.Replace(jwkJSON(f.rsa), `"e":"AQAB"`, `"e":"`+enc([]byte{0x80, 0, 0, 1})+`"`, 1) + `]}`,
		"rsa leading zero":        `{"keys":[` + strings.Replace(jwkJSON(f.rsa), `"e":"AQAB"`, `"e":"AAEAAQ"`, 1) + `]}`,
		"private ed25519 member":  `{"keys":[` + jwkJSON(f.ed, `"d":"AAAA"`) + `]}`,
		"oversize":                `{"keys":[` + jwkJSON(f.ed) + `],"pad":"` + strings.Repeat("x", MaxJWKS) + `"}`,
	}
	for name, raw := range refused {
		if keys, err := ParseJWKS([]byte(raw)); err == nil || !errors.Is(err, errJWKS) {
			t.Errorf("%s: %+v %v", name, keys, err)
		}
	}
}

func TestCheckPolicy(t *testing.T) {
	f := fixtureOnce()
	if err := CheckPolicy(f.policy); err != nil {
		t.Fatal(err)
	}
	if err := CheckPolicy(remotepolicy.Policy{}); err != nil {
		t.Fatal(err)
	}
	doc := func(jwks string) remotepolicy.Policy {
		p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` +
			`{"name":"a","issuer":"https://a.example","audience":"x",` + jwks + `}]}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := CheckPolicy(doc(`"jwks_uri":"https://a.example/jwks"`)); err != nil {
		t.Fatal(err)
	}
	edX := `"x":"` + enc([]byte(f.ed.pub.(ed25519.PublicKey))) + `"`
	for name, jwks := range map[string]string{
		"rsa 1024 only":         `"jwks":{"keys":[` + jwkJSON(f.rsa1024) + `]}`,
		"bad x":                 `"jwks":{"keys":[{"kty":"OKP","crv":"Ed25519","x":"AAAA"}]}`,
		"duplicate keys member": `"jwks":{"keys":[` + jwkJSON(f.ed) + `],"keys":[` + jwkJSON(f.other) + `]}`,
		"key duplicate member":  `"jwks":{"keys":[{"kty":"OKP","crv":"Ed25519",` + edX + `,"kid":"a","kid":"b"}]}`,
	} {
		p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` +
			`{"name":"a","issuer":"https://a.example","audience":"x",` + jwks + `}]}`))
		if err == nil {
			err = CheckPolicy(p)
		}
		if !errors.Is(err, remotepolicy.ErrPolicy) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
