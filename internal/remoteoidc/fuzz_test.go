package remoteoidc

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// FuzzVerify verifies the raw input as a token, and the header and claims as
// signed by acme's Ed25519 key. Verify never panics; a refusal carries only its
// class; an accepted token has a valid principal and only grants of rules of
// its issuer.
func FuzzVerify(f *testing.F) {
	fx := fixtureOnce()
	good := claims(nil)
	f.Add([]byte(header("EdDSA", "ed1")), []byte(good), mint(fx.ec, header("ES256", "ec1"), good))
	f.Add([]byte(header("EdDSA", "")), []byte(claims(func(c map[string]any) { c["sub"], c["aud"] = "bob", []string{acmeAud} })), []byte("a.b.c"))
	f.Add([]byte(`{"alg":"EdDSA","kid":"ed1","kid":"x"}`), []byte(`{"iss":"https://id.example","nbf":1800000000}`), []byte(nil))
	f.Fuzz(func(t *testing.T, hdr, cl, raw []byte) {
		v, _ := newVerifier(inlineKeys{})
		in := enc(hdr) + "." + enc(cl)
		signed := []byte(in + "." + enc(fx.ed.sign([]byte(in))))
		for _, token := range [][]byte{raw, signed} {
			id, err := v.Verify(context.Background(), fx.policy, token)
			if err != nil {
				var r Refusal
				if errors.As(err, &r) && err.Error() != r.Class || !errors.Is(err, ErrToken) && !errors.Is(err, ErrUnavailable) {
					t.Fatalf("error %q", err)
				}
				continue
			}
			checkAccepted(t, fx.policy, id)
			if _, err := v.Verify(context.Background(), fx.policy, token); classOf(t, err) != ClassReplayed {
				t.Fatalf("an accepted token was not refused as replayed: %v", err)
			}
		}
	})
}

func checkAccepted(t *testing.T, p remotepolicy.Policy, id Identity) {
	issuer, ok := p.ByIssuerName(id.Issuer)
	if !ok || !benchlabels.ValidPrincipal(id.Principal) || !strings.HasPrefix(id.Principal, id.Issuer+":") {
		t.Fatalf("accepted %+v", id)
	}
	for _, g := range id.Grants {
		if !slices.ContainsFunc(issuer.Rules, func(r remotepolicy.Rule) bool {
			return g.CreatedBy == "issuer:"+issuer.Name+"/"+r.ID && slices.Contains(r.Grants, remotepolicy.KeyGrant{Mode: g.Mode, Scope: g.Scope})
		}) {
			t.Fatalf("grant %+v is not in the policy", g)
		}
	}
}
