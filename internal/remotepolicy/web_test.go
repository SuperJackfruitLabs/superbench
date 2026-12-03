package remotepolicy

import (
	"reflect"
	"strings"
	"testing"
)

func withWeb(web string) []byte {
	return []byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"web":` + web + `}`)
}

func TestIssuerWebFieldsAllOrNone(t *testing.T) {
	all := []string{`"web_client_id":"web-1"`, `"authorization_endpoint":"https://id.example/authorize"`, `"token_endpoint":"https://id.example/token"`}
	p, err := Parse(withIssuers(issuerJSON(all...)))
	if err != nil {
		t.Fatal(err)
	}
	i, _ := p.ByIssuerName("accounts")
	if i.WebClientID != "web-1" || i.AuthorizationEndpoint != "https://id.example/authorize" || i.TokenEndpoint != "https://id.example/token" {
		t.Fatalf("%+v", i)
	}
	if _, err := Parse(withIssuers(issuerJSON())); err != nil {
		t.Fatal("none", err)
	}
	for n := range all {
		some := append(append([]string{}, all[:n]...), all[n+1:]...)
		if _, err := Parse(withIssuers(issuerJSON(some...))); err == nil {
			t.Errorf("two of three accepted without %s", all[n])
		}
		if _, err := Parse(withIssuers(issuerJSON(all[n]))); err == nil {
			t.Errorf("only %s accepted", all[n])
		}
	}
	for _, bad := range []string{`"web_client_id":""`, `"web_client_id":7`, `"authorization_endpoint":"http://id.example/a"`, `"token_endpoint":"https://u@id.example/t"`} {
		set := append([]string{}, all...)
		set = append(set, bad)
		if _, err := Parse(withIssuers(issuerJSON(set...))); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := Parse(withIssuers(issuerJSON(append(all, all[0])...))); err == nil {
		t.Error("duplicate web_client_id accepted")
	}
	a, _ := Parse(withIssuers(issuerJSON(`"rules":[` + ruleOne + `]`)))
	b, _ := Parse(withIssuers(issuerJSON(append(all, `"rules":[`+ruleOne+`]`)...)))
	if a.Issuers[0].Rules[0].ID != b.Issuers[0].Rules[0].ID {
		t.Error("web fields change rule IDs")
	}
}

func TestSecretPatternsDefaultAndBounds(t *testing.T) {
	p, err := Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[]}`))
	if err != nil || p.Web.SecretPatterns != nil || !reflect.DeepEqual(p.Web.Patterns(), DefaultSecretPatterns) {
		t.Fatal(p.Web, err)
	}
	if !reflect.DeepEqual(DefaultSecretPatterns, []string{".env", ".env.*", "*.pem", "*.key", "id_*"}) {
		t.Fatal(DefaultSecretPatterns)
	}
	p, err = Parse(withWeb(`{"secret_patterns":["*.tok","[a-c]x"]}`))
	if err != nil || !reflect.DeepEqual(p.Web.Patterns(), []string{"*.tok", "[a-c]x"}) {
		t.Fatal(p.Web, err)
	}
	if p, err = Parse(withWeb(`{"secret_patterns":[]}`)); err != nil || p.Web.SecretPatterns == nil || len(p.Web.Patterns()) != 0 {
		t.Fatal("explicit empty list", p.Web, err)
	}
	if _, err := Parse(withWeb(`{}`)); err != nil {
		t.Fatal(err)
	}
	many := func(n int) string {
		return `{"secret_patterns":[` + strings.TrimSuffix(strings.Repeat(`"a",`, n), ",") + `]}`
	}
	if _, err := Parse(withWeb(many(64))); err != nil {
		t.Fatal("64 patterns", err)
	}
	if _, err := Parse(withWeb(many(65))); err == nil {
		t.Error("65 patterns accepted")
	}
	if _, err := Parse(withWeb(`{"secret_patterns":["` + strings.Repeat("a", 128) + `"]}`)); err != nil {
		t.Fatal("128 bytes", err)
	}
	for _, bad := range []string{
		`{"secret_patterns":["` + strings.Repeat("a", 129) + `"]}`, `{"secret_patterns":["[a"]}`, `{"secret_patterns":["a\\"]}`, `{"secret_patterns":[""]}`,
		`{"secret_patterns":[1]}`, `{"secret_patterns":null}`, `{"secret_patterns":"*.pem"}`, `{"secret_patterns":[],"secret_patterns":[]}`,
		`{"patterns":[]}`, `null`, `[]`, `{"secret_patterns":["café"]}`,
	} {
		if _, err := Parse(withWeb(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"web":{},"web":{}}`)); err == nil {
		t.Error("duplicate web accepted")
	}
}

func TestKeyListRefusesHostScope(t *testing.T) {
	raw := withKeys(entry("k", "op", edKey(t, ""), `{"mode":"read","scope":"host"}`))
	if _, err := Parse([]byte(raw)); err == nil || !strings.Contains(err.Error(), "host scope") {
		t.Fatal("key list host grant accepted", err)
	}
	// An issuer rule may name it in the file; the verifier skips the rule.
	if _, err := Parse(withIssuers(issuerJSON(`"rules":[{"match":{"sub":"a"},"grants":[{"mode":"read","scope":"host"}]}]`))); err != nil {
		t.Fatal(err)
	}
}

func TestWebClientIDDiffersFromAudience(t *testing.T) {
	aud := `"web_client_id":"https://h-0f3a9c.hosts.example"`
	_, err := Parse(withIssuers(issuerJSON(aud, `"authorization_endpoint":"https://id.example/authorize"`, `"token_endpoint":"https://id.example/token"`)))
	if err == nil || !strings.Contains(err.Error(), "web_client_id must differ from audience") {
		t.Fatalf("%v", err)
	}
}
