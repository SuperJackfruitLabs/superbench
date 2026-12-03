package remoteoidc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

func acceptAlice(t *testing.T, k testKey, keys Keys, hdr string) {
	t.Helper()
	f := fixtureOnce()
	v, _ := newVerifier(keys)
	id, err := v.Verify(context.Background(), f.policy, mint(k, hdr, claims(nil)))
	if err != nil {
		t.Fatal(err)
	}
	if id.Issuer != "acme" || id.Principal != "acme:alice" || !id.ExpiresAt.Equal(time.Unix(testNow+290, 0)) {
		t.Fatalf("%+v", id)
	}
	if want := wantGrants(f.policy, 0, 1); !reflect.DeepEqual(id.Grants, want) {
		t.Fatalf("grants %+v, want %+v (rules alice and ops, never bob)", id.Grants, want)
	}
}

func TestVerifyEdDSA(t *testing.T) {
	f := fixtureOnce()
	acceptAlice(t, f.ed, inlineKeys{}, header("EdDSA", "ed1"))
	// No kid: the set has exactly one key usable for EdDSA.
	acceptAlice(t, f.ed, inlineKeys{}, header("EdDSA", ""))
	acceptAlice(t, f.ed, fixedKeys{{Kid: "ed1", Alg: "EdDSA", Use: "sig", Public: f.ed.pub}}, header("EdDSA", "ed1"))
}

func TestVerifyES256(t *testing.T) {
	f := fixtureOnce()
	acceptAlice(t, f.ec, inlineKeys{}, header("ES256", "ec1"))
}

func TestVerifyRS256(t *testing.T) {
	f := fixtureOnce()
	acceptAlice(t, f.rsa, inlineKeys{}, header("RS256", "rsa1"))
}

func TestVerifyAudienceArrayAndNoRule(t *testing.T) {
	f := fixtureOnce()
	v, _ := newVerifier(inlineKeys{})
	id, err := v.Verify(context.Background(), f.policy, mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) {
		c["aud"] = []string{"https://h-2.hosts.example", acmeAud}
	})))
	if err != nil || len(id.Grants) != 3 {
		t.Fatalf("%+v %v", id, err)
	}
	carol, err := v.Verify(context.Background(), f.policy, mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) {
		c["sub"], c["groups"] = "carol", "dev"
	})))
	if err != nil || carol.Principal != "acme:carol" || carol.Grants != nil {
		t.Fatalf("an identity matching no rule is accepted with no grants: %+v %v", carol, err)
	}
}

type refusalCase struct {
	name, class string
	keys        Keys
	token       []byte
}

func refusalCases() []refusalCase {
	f := fixtureOnce()
	ok := claims(nil)
	edHdr := header("EdDSA", "ed1")
	good := mint(f.ed, edHdr, ok)
	parts := strings.Split(string(good), ".")
	raw := func(hdr, cl, sig string) []byte {
		return []byte(enc([]byte(hdr)) + "." + enc([]byte(cl)) + "." + sig)
	}
	edit := func(e func(map[string]any)) []byte { return mint(f.ed, edHdr, claims(e)) }
	hs := func() []byte {
		in := enc([]byte(header("HS256", "ed1"))) + "." + enc([]byte(ok))
		mac := hmac.New(sha256.New, []byte(f.ed.pub.(ed25519.PublicKey)))
		mac.Write([]byte(in))
		return []byte(in + "." + enc(mac.Sum(nil)))
	}
	der := func() []byte {
		in := enc([]byte(header("ES256", "ec1"))) + "." + enc([]byte(ok))
		d := sha256.Sum256([]byte(in))
		sig, _ := ecdsa.SignASN1(rand.Reader, f.ecPriv, d[:])
		return []byte(in + "." + enc(sig))
	}
	bob := enc([]byte(claims(func(c map[string]any) { c["sub"] = "bob" })))
	sigBytes, _ := segment([]byte(parts[2]))
	return []refusalCase{
		{"empty", ClassMalformed, nil, nil},
		{"two parts", ClassMalformed, nil, []byte(parts[0] + "." + parts[1])},
		{"four parts", ClassMalformed, nil, append(append([]byte{}, good...), '.', 'A')},
		{"jwe five parts", ClassMalformed, nil, []byte(strings.Join([]string{parts[0], "", parts[1], "", parts[2]}, "."))},
		{"empty signature", ClassMalformed, nil, []byte(parts[0] + "." + parts[1] + ".")},
		{"padding", ClassMalformed, nil, []byte(string(good) + "=")},
		{"newline in signature", ClassMalformed, nil, []byte(parts[0] + "." + parts[1] + "." + parts[2][:10] + "\n" + parts[2][10:])},
		{"non-canonical final character", ClassMalformed, nil, []byte(parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-1] + nonCanonical(parts[2]))},
		{"kid with a space", ClassMalformed, nil, mint(f.ed, header("EdDSA", "ed 1"), ok)},
		{"kid with a control character", ClassMalformed, nil, mint(f.ed, `{"alg":"EdDSA","kid":"ed1\n"}`, ok)},
		{"kid not ASCII", ClassMalformed, nil, mint(f.ed, header("EdDSA", "ed\u00e91"), ok)},
		{"bad character", ClassMalformed, nil, []byte(parts[0] + "." + parts[1] + "!." + parts[2])},
		{"oversize", ClassMalformed, nil, raw(edHdr, ok[:len(ok)-1]+`,"pad":"`+strings.Repeat("x", MaxToken)+`"}`, parts[2])},
		{"header not JSON", ClassMalformed, nil, raw(`{"alg":`, ok, parts[2])},
		{"header duplicate alg", ClassMalformed, nil, raw(`{"alg":"EdDSA","kid":"ed1","alg":"none"}`, ok, parts[2])},
		{"header kid not a string", ClassMalformed, nil, raw(`{"alg":"EdDSA","kid":1}`, ok, parts[2])},
		{"header kid empty", ClassMalformed, nil, mint(f.ed, `{"alg":"EdDSA","kid":""}`, ok)},
		{"claims array", ClassMalformed, nil, mint(f.ed, edHdr, `[]`)},
		{"claims trailing data", ClassMalformed, nil, mint(f.ed, edHdr, ok+` {}`)},
		{"claims invalid utf-8", ClassMalformed, nil, mint(f.ed, edHdr, strings.Replace(ok, "alice", "ali\xffce", 1))},
		{"claims duplicate sub", ClassMalformed, nil, mint(f.ed, edHdr, strings.Replace(ok, `"sub":"alice"`, `"sub":"alice","sub":"admin"`, 1))},
		{"claims nested duplicate", ClassMalformed, nil, mint(f.ed, edHdr, strings.Replace(ok, `"team":"a"`, `"team":{"x":1,"x":2}`, 1))},
		{"claims too deep", ClassMalformed, nil, mint(f.ed, edHdr, strings.Replace(ok, `"team":"a"`, `"team":`+strings.Repeat("[", 40)+strings.Repeat("]", 40), 1))},
		{"header crit", ClassHeader, nil, mint(f.ed, `{"alg":"EdDSA","kid":"ed1","crit":["exp"]}`, ok)},
		{"header jku", ClassHeader, nil, mint(f.ed, `{"alg":"EdDSA","jku":"https://evil.example/jwks"}`, ok)},
		{"header x5u", ClassHeader, nil, mint(f.ed, `{"alg":"EdDSA","x5u":"https://evil.example/c"}`, ok)},
		{"header jwk", ClassHeader, nil, mint(f.ed, `{"alg":"EdDSA","jwk":`+jwkJSON(f.ed)+`}`, ok)},
		{"header x5c", ClassHeader, nil, mint(f.ed, `{"alg":"EdDSA","x5c":["AAAA"]}`, ok)},
		{"header unknown member", ClassHeader, nil, mint(f.ed, `{"alg":"EdDSA","b64":false}`, ok)},
		{"alg none", ClassAlgorithm, nil, raw(`{"alg":"none"}`, ok, "AAAA")},
		{"alg missing", ClassAlgorithm, nil, mint(f.ed, `{"kid":"ed1"}`, ok)},
		{"alg HS256 keyed with the public key", ClassAlgorithm, nil, hs()},
		{"alg PS256", ClassAlgorithm, nil, mint(f.rsa, header("PS256", "rsa1"), ok)},
		{"alg ES384", ClassAlgorithm, nil, mint(f.p384, header("ES384", "p384"), ok)},
		{"alg lower case", ClassAlgorithm, nil, mint(f.ed, header("eddsa", "ed1"), ok)},
		{"iss unknown", ClassIssuer, nil, edit(func(c map[string]any) { c["iss"] = "https://evil.example" })},
		{"iss trailing slash", ClassIssuer, nil, edit(func(c map[string]any) { c["iss"] = acmeURL + "/" })},
		{"iss missing", ClassIssuer, nil, edit(func(c map[string]any) { delete(c, "iss") })},
		{"iss not a string", ClassIssuer, nil, edit(func(c map[string]any) { c["iss"] = []string{acmeURL} })},
		{"keys unavailable as refusal", ClassUnknownKey, errKeys{Refusal{Class: ClassUnknownKey}}, good},
		{"kid miss", ClassUnknownKey, nil, mint(f.ed, header("EdDSA", "nope"), ok)},
		{"other issuer's key claiming acme", ClassUnknownKey, nil, mint(f.other, header("EdDSA", "other1"), ok)},
		{"Ed25519 key under ES256", ClassUnknownKey, nil, mint(f.ed, header("ES256", "ed1"), ok)},
		{"RSA key under EdDSA", ClassUnknownKey, nil, mint(f.rsa, header("EdDSA", "rsa1"), ok)},
		{"JWK alg differs", ClassUnknownKey, fixedKeys{{Kid: "ed1", Alg: "RS256", Public: f.ed.pub}}, good},
		{"JWK use enc", ClassUnknownKey, fixedKeys{{Kid: "ed1", Use: "enc", Public: f.ed.pub}}, good},
		{"P-384 key under ES256", ClassUnknownKey, fixedKeys{{Kid: "p384", Public: f.p384.pub}}, mint(f.p384, header("ES256", "p384"), ok)},
		{"RSA 1024", ClassUnknownKey, fixedKeys{{Kid: "rsa1024", Public: f.rsa1024.pub}}, mint(f.rsa1024, header("RS256", "rsa1024"), ok)},
		{"no kid with two keys", ClassUnknownKey, fixedKeys{{Kid: "ed1", Public: f.ed.pub}, {Kid: "ed2", Public: f.ed2.pub}}, mint(f.ed, header("EdDSA", ""), ok)},
		{"two keys share the kid", ClassUnknownKey, fixedKeys{{Kid: "ed1", Public: f.ed.pub}, {Kid: "ed1", Public: f.ed2.pub}}, good},
		{"other issuer's key under acme's kid", ClassSignature, nil, mint(f.other, edHdr, ok)},
		{"payload swapped", ClassSignature, nil, []byte(parts[0] + "." + bob + "." + parts[2])},
		{"signature truncated", ClassSignature, nil, []byte(parts[0] + "." + parts[1] + "." + enc(sigBytes[:63]))},
		{"ES256 DER signature", ClassSignature, nil, der()},
		{"RS256 signature short", ClassSignature, nil, []byte(strings.Join(strings.Split(string(mint(f.rsa, header("RS256", "rsa1"), ok)), ".")[:2], ".") + "." + enc(make([]byte, 255)))},
		{"aud another host", ClassAudience, nil, edit(func(c map[string]any) { c["aud"] = "https://h-2.hosts.example" })},
		{"aud array without ours", ClassAudience, nil, edit(func(c map[string]any) { c["aud"] = []string{"https://h-2.hosts.example"} })},
		{"aud array with a number", ClassAudience, nil, edit(func(c map[string]any) { c["aud"] = []any{acmeAud, 1} })},
		{"aud missing", ClassAudience, nil, edit(func(c map[string]any) { delete(c, "aud") })},
		{"aud a prefix", ClassAudience, nil, edit(func(c map[string]any) { c["aud"] = acmeAud + "x" })},
	}
}

func TestVerifyRefusals(t *testing.T) {
	f := fixtureOnce()
	for _, c := range refusalCases() {
		keys := c.keys
		if keys == nil {
			keys = inlineKeys{}
		}
		v, _ := newVerifier(keys)
		_, err := v.Verify(context.Background(), f.policy, c.token)
		if got := classOf(t, err); got != c.class {
			t.Errorf("%s: class %q, want %q", c.name, got, c.class)
		}
		if !errors.Is(err, ErrToken) || errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v is not only ErrToken", c.name, err)
		}
		named := ""
		switch c.class {
		case ClassMalformed, ClassHeader, ClassAlgorithm, ClassIssuer:
		default:
			named = "acme"
		}
		if r, _ := err.(Refusal); r.Issuer != named {
			t.Errorf("%s: refusal names issuer %q, want %q", c.name, r.Issuer, named)
		}
		if len(v.seen) != 0 {
			t.Errorf("%s: a refused token was remembered", c.name)
		}
	}
}

func TestVerifyKeysUnavailable(t *testing.T) {
	f := fixtureOnce()
	v, _ := newVerifier(errKeys{errors.New("fetch failed for kid ed1")})
	_, err := v.Verify(context.Background(), f.policy, mint(f.ed, header("EdDSA", "ed1"), claims(nil)))
	if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrToken) || strings.Contains(err.Error(), "ed1") {
		t.Fatal(err)
	}
	if _, err := NewVerifier(nil, nil).Verify(context.Background(), f.policy, mint(f.ed, header("EdDSA", "ed1"), claims(nil))); !errors.Is(err, ErrUnavailable) {
		t.Fatal("no Keys:", err)
	}
}

func TestLifetimeRefusals(t *testing.T) {
	f := fixtureOnce()
	cases := []struct {
		name, class string
		edit        func(map[string]any)
	}{
		{"expired", ClassExpired, func(c map[string]any) { c["iat"], c["exp"] = testNow-400, testNow-60 }},
		{"nbf future", ClassNotYetValid, func(c map[string]any) { c["nbf"] = testNow + 61 }},
		{"iat future", ClassIssuedInFuture, func(c map[string]any) { c["iat"], c["exp"] = testNow+61, testNow+300 }},
		{"exp-iat over max", ClassLifetime, func(c map[string]any) { c["iat"], c["exp"] = testNow-10, testNow+591 }},
		{"exp before iat", ClassLifetime, func(c map[string]any) { c["iat"], c["exp"] = testNow+20, testNow+10 }},
		{"no exp", ClassLifetime, func(c map[string]any) { delete(c, "exp") }},
		{"no iat", ClassLifetime, func(c map[string]any) { delete(c, "iat") }},
		{"exp a string", ClassLifetime, func(c map[string]any) { c["exp"] = "1800000290" }},
		{"exp fractional", ClassLifetime, func(c map[string]any) { c["exp"] = json.Number("1800000290.5") }},
		{"exp exponent", ClassLifetime, func(c map[string]any) { c["exp"] = json.Number("1.80000029e9") }},
		{"exp huge", ClassLifetime, func(c map[string]any) { c["exp"] = json.Number("9223372036854775807") }},
		{"iat negative", ClassLifetime, func(c map[string]any) { c["iat"] = -1 }},
		{"nbf null", ClassLifetime, func(c map[string]any) { c["nbf"] = nil }},
		{"no sub", ClassSubject, func(c map[string]any) { delete(c, "sub") }},
		{"sub empty", ClassSubject, func(c map[string]any) { c["sub"] = "" }},
		{"sub a number", ClassSubject, func(c map[string]any) { c["sub"] = 7 }},
		{"sub with a space", ClassSubject, func(c map[string]any) { c["sub"] = "a b" }},
		{"sub too long for a principal", ClassSubject, func(c map[string]any) { c["sub"] = strings.Repeat("a", 124) }},
	}
	for _, c := range cases {
		v, _ := newVerifier(inlineKeys{})
		_, err := v.Verify(context.Background(), f.policy, mint(f.ed, header("EdDSA", "ed1"), claims(c.edit)))
		if got := classOf(t, err); got != c.class {
			t.Errorf("%s: class %q, want %q", c.name, got, c.class)
		}
	}
	// The edges are accepted.
	for name, edit := range map[string]func(map[string]any){
		"exp 59s ago":      func(c map[string]any) { c["iat"], c["exp"] = testNow-400, testNow-59 },
		"nbf in 60s":       func(c map[string]any) { c["nbf"] = testNow + 60 },
		"iat in 60s":       func(c map[string]any) { c["iat"], c["exp"] = testNow+60, testNow+300 },
		"exp-iat at max":   func(c map[string]any) { c["iat"], c["exp"] = testNow-10, testNow+590 },
		"longest sub":      func(c map[string]any) { c["sub"] = strings.Repeat("a", 123) },
		"sub with symbols": func(c map[string]any) { c["sub"] = "prn_abc@x.y:z+1" },
	} {
		v, _ := newVerifier(inlineKeys{})
		if _, err := v.Verify(context.Background(), f.policy, mint(f.ed, header("EdDSA", "ed1"), claims(edit))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRuleMatch(t *testing.T) {
	parse := func(s string) map[string]any {
		m, err := strictObject([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	cases := []struct {
		match  map[string]string
		claims string
		want   bool
	}{
		{map[string]string{"sub": "a"}, `{"sub":"a"}`, true},
		{map[string]string{"sub": "a"}, `{"sub":"A"}`, false},
		{map[string]string{"g": "ops"}, `{"g":["dev","ops"]}`, true},
		{map[string]string{"g": "ops"}, `{"g":["dev"]}`, false},
		{map[string]string{"g": "ops"}, `{"g":[["ops"]]}`, false},
		{map[string]string{"n": "1"}, `{"n":1}`, false},
		{map[string]string{"n": "1"}, `{"n":[1]}`, false},
		{map[string]string{"b": "true"}, `{"b":true}`, false},
		{map[string]string{"o": "x"}, `{"o":{"x":"x"}}`, false},
		{map[string]string{"z": "null"}, `{"z":null}`, false},
		{map[string]string{"m": "x"}, `{}`, false},
		{map[string]string{"sub": "a", "team": "t"}, `{"sub":"a","team":"t"}`, true},
		{map[string]string{"sub": "a", "team": "t"}, `{"sub":"a","team":"u"}`, false},
		{map[string]string{"sub": "a", "team": "t"}, `{"sub":"a"}`, false},
		{map[string]string{}, `{"sub":"a"}`, false},
		{nil, `{}`, false},
	}
	for _, c := range cases {
		if got := matches(c.match, parse(c.claims)); got != c.want {
			t.Errorf("match %v on %s = %v, want %v", c.match, c.claims, got, c.want)
		}
	}
}

func TestRefusalNeverContainsToken(t *testing.T) {
	f := fixtureOnce()
	check := func(name string, token []byte, err error) {
		if err == nil {
			return
		}
		msg := err.Error()
		for i := 0; i+8 <= len(token); i++ {
			if strings.Contains(msg, string(token[i:i+8])) {
				t.Errorf("%s: error %q carries token bytes %q", name, msg, token[i:i+8])
			}
		}
		for _, value := range []string{"alice", acmeAud, "evil"} {
			if strings.Contains(msg, value) {
				t.Errorf("%s: error %q carries a claim value", name, msg)
			}
		}
	}
	for _, c := range refusalCases() {
		keys := c.keys
		if keys == nil {
			keys = inlineKeys{}
		}
		v, _ := newVerifier(keys)
		_, err := v.Verify(context.Background(), f.policy, c.token)
		check(c.name, c.token, err)
	}
	tok := mint(f.ed, header("EdDSA", "ed1"), claims(nil))
	v, _ := newVerifier(inlineKeys{})
	_, _ = v.Verify(context.Background(), f.policy, tok)
	_, err := v.Verify(context.Background(), f.policy, tok)
	check("replayed", tok, err)
}

// nonCanonical returns seg's final character with its unused low bits set: the
// same bytes under a lenient decoder, refused by a strict one.
func nonCanonical(seg string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	unused := uint(len(seg)*6) % 8 // 4 for a 64-byte signature (86 characters)
	last := strings.IndexByte(alphabet, seg[len(seg)-1])
	return string(alphabet[last|(1<<unused-1)])
}

func TestIssuerRuleHostSkipped(t *testing.T) {
	f := fixtureOnce()
	hostRule := `{"match":{"sub":"alice"},"grants":[{"mode":"read","scope":"label:board=brd_9"},{"mode":"read","scope":"host"}]}`
	text := strings.Replace(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[{"name":"acme","issuer":"`+acmeURL+`","audience":"`+acmeAud+`","jwks":{"keys":[`+jwkJSON(f.ed)+`]},"rules":[`+ruleAlice+`,`+hostRule+`]}]}`, "\n", "", -1)
	p, err := remotepolicy.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	v, _ := newVerifier(inlineKeys{})
	for n := 0; n < 2; n++ {
		id, err := v.Verify(context.Background(), p, mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) { c["jti"] = n })))
		if err != nil {
			t.Fatal(err)
		}
		acme, _ := p.ByIssuerName("acme")
		if len(id.Grants) != 1 || id.Grants[0].CreatedBy != "issuer:acme/"+acme.Rules[0].ID || id.Grants[0].Scope.Host {
			t.Fatalf("grants %+v, want only the first rule's", id.Grants)
		}
	}
	if n := strings.Count(logs.String(), "names the host scope"); n != 1 {
		t.Fatalf("logged %d times: %q", n, logs.String())
	}
}
