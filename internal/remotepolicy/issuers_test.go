package remotepolicy

import (
	"fmt"
	"strings"
	"testing"
)

const (
	ruleOne  = `{"match":{"sub":"prn_abc"},"grants":[{"mode":"read","scope":"label:board=brd_1"}]}`
	ruleTwo  = `{"match":{"role":"ops","team":"a"},"grants":[{"mode":"read","scope":"label:board=brd_2"},{"mode":"write","scope":"bench:` + benchHex + `"}]}`
	jwkOne   = `{"kty":"OKP","crv":"Ed25519","x":"AAAA"}`
	inlineJS = `"jwks":{ "keys": [ ` + jwkOne + ` ] }`
)

func issuerJSON(extra ...string) string {
	base := []string{`"name":"accounts"`, `"issuer":"https://id.example"`, `"audience":"https://h-0f3a9c.hosts.example"`, `"jwks_uri":"https://id.example/api/auth/jwks"`}
	return "{" + strings.Join(append(base, extra...), ",") + "}"
}

func withIssuers(issuers ...string) []byte {
	return []byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` + strings.Join(issuers, ",") + `]}`)
}

func TestPolicyIssuers(t *testing.T) {
	p, err := Parse(withIssuers(issuerJSON(`"max_token_seconds":900`, `"rules":[`+ruleOne+`]`)))
	if err != nil {
		t.Fatal(err)
	}
	i, ok := p.ByIssuerName("accounts")
	if !ok || i.Issuer != "https://id.example" || i.Audience != "https://h-0f3a9c.hosts.example" || i.JWKSURI == "" || i.JWKS != nil ||
		i.MaxTokenSeconds != 900 || len(i.Rules) != 1 || i.Rules[0].Match["sub"] != "prn_abc" || len(i.Rules[0].Grants) != 1 {
		t.Fatalf("%+v", i)
	}
	if byURL, ok := p.ByIssuerURL("https://id.example"); !ok || byURL.Name != "accounts" {
		t.Fatal("ByIssuerURL", byURL, ok)
	}
	if _, ok := p.ByIssuerURL("https://id.example/"); ok {
		t.Fatal("issuer URL compared loosely")
	}
	if _, ok := p.ByIssuerName("other"); ok {
		t.Fatal("ByIssuerName found an unlisted name")
	}
	again, err := Parse(withIssuers(issuerJSON(`"rules":[` + ruleOne + `]`)))
	if err != nil || again.Issuers[0].MaxTokenSeconds != 900 || len(again.Issuers[0].Rules[0].ID) != 16 || again.Issuers[0].Rules[0].ID != i.Rules[0].ID {
		t.Fatalf("default or id unstable: %+v %v", again, err)
	}
	inline, err := Parse(withIssuers(strings.Replace(issuerJSON(), `"jwks_uri":"https://id.example/api/auth/jwks"`, inlineJS, 1)))
	if err != nil || inline.Issuers[0].JWKSURI != "" || string(inline.Issuers[0].JWKS) != `{"keys":[`+jwkOne+`]}` || len(inline.Issuers[0].Rules) != 0 {
		t.Fatalf("%+v %v", inline, err)
	}
	if none, err := Parse([]byte(doc(""))); err != nil || none.Issuers != nil {
		t.Fatalf("no issuers array must leave Issuers nil: %+v %v", none, err)
	}
	if empty, err := Parse(withIssuers()); err != nil || len(empty.Issuers) != 0 {
		t.Fatal(empty, err)
	}
}

func TestPolicyIssuerRefusals(t *testing.T) {
	swap := func(from, to string) string { return strings.Replace(issuerJSON(), from, to, 1) }
	uri := `"jwks_uri":"https://id.example/api/auth/jwks"`
	many := make([]string, 9)
	for n := range many {
		many[n] = fmt.Sprintf(`{"name":"i%d","issuer":"https://id%d.example","audience":"a","jwks_uri":"https://id.example/k"}`, n, n)
	}
	rules := make([]string, 65)
	for n := range rules {
		rules[n] = fmt.Sprintf(`{"match":{"sub":"s%d"},"grants":[{"mode":"read","scope":"label:board=b"}]}`, n)
	}
	match9 := make([]string, 9)
	for n := range match9 {
		match9[n] = fmt.Sprintf(`"c%d":"v"`, n)
	}
	keys17 := strings.TrimSuffix(strings.Repeat(jwkOne+",", 17), ",")
	rule := func(match, grants string) string {
		return issuerJSON(`"rules":[{"match":` + match + `,"grants":` + grants + `}]`)
	}
	read := `[{"mode":"read","scope":"label:board=b"}]`
	cases := map[string][]string{
		"http issuer":          {swap(`https://id.example"`, `http://id.example"`)},
		"issuer with fragment": {swap(`https://id.example"`, `https://id.example#x"`)},
		"issuer no host":       {swap(`https://id.example"`, `https://"`)},
		"both jwks":            {issuerJSON(inlineJS)},
		"neither jwks":         {strings.Replace(issuerJSON(), `,`+uri, ``, 1)},
		"http jwks_uri":        {swap(`https://id.example/api`, `http://id.example/api`)},
		"dup name":             {issuerJSON(), strings.Replace(issuerJSON(), `https://id.example`, `https://other.example`, 1)},
		"dup issuer":           {issuerJSON(), strings.Replace(issuerJSON(), `"accounts"`, `"second"`, 1)},
		"nine issuers":         many,
		"65 rules":             {issuerJSON(`"rules":[` + strings.Join(rules, ",") + `]`)},
		"empty match":          {rule(`{}`, read)},
		"nine match entries":   {rule(`{`+strings.Join(match9, ",")+`}`, read)},
		"match aud":            {rule(`{"aud":"x"}`, read)},
		"match exp":            {rule(`{"exp":"x"}`, read)},
		"bad claim name":       {rule(`{"1x":"x"}`, read)},
		"empty value":          {rule(`{"sub":""}`, read)},
		"long value":           {rule(`{"sub":"`+strings.Repeat("v", 257)+`"}`, read)},
		"non-string value":     {rule(`{"sub":1}`, read)},
		"zero grants":          {rule(`{"sub":"x"}`, `[]`)},
		"dup grant":            {rule(`{"sub":"x"}`, `[`+read[1:len(read)-1]+`,`+read[1:len(read)-1]+`]`)},
		"bad grant":            {rule(`{"sub":"x"}`, `[{"mode":"admin","scope":"label:board=b"}]`)},
		"rule unknown field":   {issuerJSON(`"rules":[{"match":{"sub":"x"},"grants":` + read + `,"x":1}]`)},
		"rule no grants":       {issuerJSON(`"rules":[{"match":{"sub":"x"}}]`)},
		"rule no match":        {issuerJSON(`"rules":[{"grants":` + read + `}]`)},
		"max seconds 59":       {issuerJSON(`"max_token_seconds":59`)},
		"max seconds 3601":     {issuerJSON(`"max_token_seconds":3601`)},
		"max seconds string":   {issuerJSON(`"max_token_seconds":"900"`)},
		"unknown field":        {issuerJSON(`"x":1`)},
		"duplicate field":      {issuerJSON(`"name":"b"`)},
		"missing audience":     {strings.Replace(issuerJSON(), `"audience":"https://h-0f3a9c.hosts.example",`, ``, 1)},
		"empty audience":       {swap(`"https://h-0f3a9c.hosts.example"`, `""`)},
		"non-ascii audience":   {swap(`https://h-0f3a9c.hosts.example`, "hé")},
		"bad name":             {swap(`"accounts"`, `"Accounts"`)},
		"17 inline keys":       {swap(uri, `"jwks":{"keys":[`+keys17+`]}`)},
		"jwks without keys":    {swap(uri, `"jwks":{}`)},
		"17 keys behind KEYS":  {swap(uri, `"jwks":{"keys":[`+keys17+`],"KEYS":[{}]}`)},
		"jwks KEYS only":       {swap(uri, `"jwks":{"KEYS":[`+jwkOne+`]}`)},
		"jwks Keys after keys": {swap(uri, `"jwks":{"keys":[`+jwkOne+`],"Keys":[`+jwkOne+`]}`)},
		"jwks dup keys":        {swap(uri, `"jwks":{"keys":[`+jwkOne+`],"keys":[`+jwkOne+`]}`)},
		"jwks extra member":    {swap(uri, `"jwks":{"keys":[`+jwkOne+`],"x":1}`)},
		"jwks empty keys":      {swap(uri, `"jwks":{"keys":[]}`)},
		"jwks keys not object": {swap(uri, `"jwks":{"keys":[1]}`)},
		"jwks not object":      {swap(uri, `"jwks":[]`)},
		"jwks null":            {swap(uri, `"jwks":null`)},
		"issuer null":          {`null`},
	}
	for name, issuers := range cases {
		if _, err := Parse(withIssuers(issuers...)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestRuleIDChangesWithIssuerFields(t *testing.T) {
	id := func(issuer string) string {
		t.Helper()
		p, err := Parse(withIssuers(issuer))
		if err != nil {
			t.Fatal(err)
		}
		return p.Issuers[0].Rules[0].ID
	}
	build := func(old, repl, rules string) string {
		return strings.Replace(issuerJSON(`"rules":[`+rules+`]`), old, repl, 1)
	}
	base := id(build("", "", ruleOne+","+ruleTwo))
	if base != id(build("", "", ruleOne)) {
		t.Fatal("adding another rule changed an ID")
	}
	reordered, err := Parse(withIssuers(issuerJSON(`"rules":[` + ruleTwo + `,` + ruleOne + `]`)))
	if err != nil || reordered.Issuers[0].Rules[1].ID != base {
		t.Fatalf("reordering rules changed an ID: %+v %v", reordered, err)
	}
	if reordered.Issuers[0].Rules[0].ID == base {
		t.Fatal("two rules share an ID")
	}
	if got := id(strings.Replace(build("", "", ruleOne), `"jwks_uri"`, `"max_token_seconds":300,"jwks_uri"`, 1)); got != base {
		t.Fatal("max_token_seconds is not an identity field but changed the ID")
	}
	changes := map[string]string{
		"audience": build("h-0f3a9c", "h-0f3a9d", ruleOne),
		"issuer":   build(`https://id.example"`, `https://id2.example"`, ruleOne),
		"name":     build(`"accounts"`, `"accountz"`, ruleOne),
		"jwks_uri": build(`/api/auth/jwks`, `/api/auth/jwk`, ruleOne),
		"jwks":     strings.Replace(build("", "", ruleOne), `"jwks_uri":"https://id.example/api/auth/jwks"`, inlineJS, 1),
		"match":    build(`prn_abc`, `prn_abd`, ruleOne),
		"mode":     build(`"mode":"read"`, `"mode":"write"`, ruleOne),
		"scope":    build(`brd_1`, `brd_3`, ruleOne),
		"claim":    build(`"sub"`, `"sux"`, ruleOne),
	}
	for name, doc := range changes {
		if id(doc) == base {
			t.Errorf("changing %s kept the rule ID", name)
		}
	}
	other, err := Parse(withIssuers(issuerJSON(`"rules":[`+ruleOne+`]`), `{"name":"second","issuer":"https://b.example","audience":"a","jwks_uri":"https://b.example/k"}`))
	if err != nil || other.Issuers[0].Rules[0].ID != base {
		t.Fatalf("another issuer changed an ID: %v", err)
	}
	a, _ := Parse(withIssuers(issuerJSON(`"rules":[` + ruleOne + `]`)))
	b, _ := Parse(withIssuers(strings.Replace(issuerJSON(`"rules":[`+ruleOne+`]`), `"jwks_uri":"https://id.example/api/auth/jwks"`, `"jwks":{"keys":[`+jwkOne+`]}`, 1)))
	c, _ := Parse(withIssuers(strings.Replace(issuerJSON(`"rules":[`+ruleOne+`]`), `"jwks_uri":"https://id.example/api/auth/jwks"`, inlineJS, 1)))
	if a.Issuers[0].Rules[0].ID == b.Issuers[0].Rules[0].ID || b.Issuers[0].Rules[0].ID != c.Issuers[0].Rules[0].ID {
		t.Fatal("inline jwks id must depend on the keys, not their whitespace")
	}
}
