package remoteoidc

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

const (
	webAud   = "web-client-1"
	webNonce = "0123456789abcdefghij"
)

// webPolicy is acme with a web client; its rules are the fixture's.
func webPolicy(t *testing.T) (remotepolicy.Policy, *fixture) {
	t.Helper()
	f := fixtureOnce()
	acme := `{"name":"acme","issuer":"` + acmeURL + `","audience":"` + acmeAud + `","max_token_seconds":600,` +
		`"web_client_id":"` + webAud + `","authorization_endpoint":"https://id.example/authorize","token_endpoint":"https://id.example/token",` +
		`"jwks":{"keys":[` + jwkJSON(f.ed) + `]},"rules":[` + ruleAlice + `,` + ruleOps + `,` + ruleBob + `]}`
	p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` + acme + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p, f
}

func webToken(f *fixture, edit func(map[string]any)) []byte {
	return mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) {
		c["aud"], c["nonce"] = webAud, webNonce
		if edit != nil {
			edit(c)
		}
	}))
}

func TestWebAudienceAndNonce(t *testing.T) {
	p, f := webPolicy(t)
	ctx := context.Background()
	v, _ := newVerifier(inlineKeys{})

	id, err := v.VerifyWeb(ctx, p, webToken(f, nil), webNonce)
	if err != nil || id.Principal != "acme:alice" {
		t.Fatalf("%+v %v", id, err)
	}
	// The same grants Verify gives for the same claims.
	cli, err := v.Verify(ctx, p, mint(f.ed, header("EdDSA", "ed1"), claims(nil)))
	if err != nil || !reflect.DeepEqual(id.Grants, cli.Grants) || len(id.Grants) == 0 {
		t.Fatalf("web %+v, cli %+v, %v", id.Grants, cli.Grants, err)
	}
	if !reflect.DeepEqual(id.Grants, wantGrants(p, 0, 1)) {
		t.Fatalf("%+v", id.Grants)
	}

	v, _ = newVerifier(inlineKeys{})
	long := strings.Repeat("n", 129)
	short := strings.Repeat("n", 15)
	for name, c := range map[string]struct {
		token []byte
		nonce string
		class string
	}{
		"cli audience":    {mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) { c["nonce"] = webNonce })), webNonce, ClassAudience},
		"missing nonce":   {webToken(f, func(c map[string]any) { delete(c, "nonce") }), webNonce, ClassNonce},
		"different nonce": {webToken(f, func(c map[string]any) { c["nonce"] = webNonce[:19] + "x" }), webNonce, ClassNonce},
		"nonce too long":  {webToken(f, func(c map[string]any) { c["nonce"] = long }), long, ClassNonce},
		"nonce too short": {webToken(f, func(c map[string]any) { c["nonce"] = short }), short, ClassNonce},
		"nonce not text":  {webToken(f, func(c map[string]any) { c["nonce"] = 7 }), webNonce, ClassNonce},
		"no expected":     {webToken(f, nil), "", ClassNonce},
		"both audiences":  {webToken(f, func(c map[string]any) { c["aud"] = []string{webAud, acmeAud} }), webNonce, ClassAudience},
	} {
		if _, err := v.VerifyWeb(ctx, p, c.token, c.nonce); classOf(t, err) != c.class {
			t.Errorf("%s: %v, want %s", name, err, c.class)
		}
	}
	// 128 bytes is allowed.
	max := strings.Repeat("n", 128)
	if _, err := v.VerifyWeb(ctx, p, webToken(f, func(c map[string]any) { c["nonce"] = max }), max); err != nil {
		t.Errorf("128-byte nonce: %v", err)
	}

	// A web token at the door.
	if _, err := v.Verify(ctx, p, webToken(f, func(c map[string]any) { c["jti"] = "j9" })); classOf(t, err) != ClassAudience {
		t.Errorf("web token at the door: %v", err)
	}
	// An issuer without a web client id has no web sign-in.
	plain := fixtureOnce().policy
	if _, err := v.VerifyWeb(ctx, plain, webToken(f, nil), webNonce); classOf(t, err) != ClassAudience {
		t.Errorf("no web_client_id: %v", err)
	}

	// A replayed web token.
	v, _ = newVerifier(inlineKeys{})
	tok := webToken(f, nil)
	if _, err := v.VerifyWeb(ctx, p, tok, webNonce); err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyWeb(ctx, p, tok, webNonce); classOf(t, err) != ClassReplayed {
		t.Errorf("replay: %v", err)
	}
}

// twoClientPolicy is webPolicy with two web client ids.
func twoClientPolicy(t *testing.T) (remotepolicy.Policy, *fixture) {
	t.Helper()
	f := fixtureOnce()
	acme := `{"name":"acme","issuer":"` + acmeURL + `","audience":"` + acmeAud + `","max_token_seconds":600,` +
		`"web_client_ids":["` + webAud + `","web-client-2"],"authorization_endpoint":"https://id.example/authorize","token_endpoint":"https://id.example/token",` +
		`"jwks":{"keys":[` + jwkJSON(f.ed) + `]},"rules":[` + ruleAlice + `,` + ruleOps + `,` + ruleBob + `]}`
	p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` + acme + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p, f
}

func TestVerifyWebAnyListedClient(t *testing.T) {
	p, f := twoClientPolicy(t)
	ctx := context.Background()
	for _, aud := range []any{webAud, "web-client-2", []string{"other", "web-client-2"}} {
		v, _ := newVerifier(inlineKeys{})
		tok := webToken(f, func(c map[string]any) { c["aud"] = aud })
		if id, err := v.VerifyWeb(ctx, p, tok, webNonce); err != nil || id.Principal != "acme:alice" {
			t.Errorf("aud %v: %+v %v", aud, id, err)
		}
	}
	for name, aud := range map[string]any{
		"unlisted client":        "web-client-3",
		"the door audience":      acmeAud,
		"both clients and door":  []string{webAud, "web-client-2", acmeAud},
		"first client and door":  []string{webAud, acmeAud},
		"second client and door": []string{"web-client-2", acmeAud},
		"door and second client": []string{acmeAud, "web-client-2"},
	} {
		v, _ := newVerifier(inlineKeys{})
		tok := webToken(f, func(c map[string]any) { c["aud"] = aud })
		if _, err := v.VerifyWeb(ctx, p, tok, webNonce); classOf(t, err) != ClassAudience {
			t.Errorf("%s: %v, want %s", name, err, ClassAudience)
		}
	}
	// The door refuses a token naming any listed web client, too.
	for _, web := range []string{webAud, "web-client-2"} {
		v, _ := newVerifier(inlineKeys{})
		tok := mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) { c["aud"] = []string{acmeAud, web} }))
		if _, err := v.Verify(ctx, p, tok); classOf(t, err) != ClassAudience {
			t.Errorf("door with %s: %v", web, err)
		}
	}
	v, _ := newVerifier(inlineKeys{})
	if _, err := v.Verify(ctx, p, mint(f.ed, header("EdDSA", "ed1"), claims(nil))); err != nil {
		t.Errorf("door token: %v", err)
	}
}
