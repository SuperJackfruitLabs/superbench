package remotepolicy

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
)

const benchHex = "0123456789abcdef0123456789abcdef"

// Key lines are generated per test run; none is a secret.
func edKey(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return lineOf(t, pub, comment)
}

func lineOf(t *testing.T, key any, comment string) string {
	t.Helper()
	k, err := ssh.NewPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) + comment
}

func withKeys(entries ...string) string {
	return `{"version":"superbench.remote-policy.v1","coordinators":[` + suite + `],"keys":[` + strings.Join(entries, ",") + `]}`
}

func entry(name, principal, public string, grants string) string {
	return fmt.Sprintf(`{"name":%q,"principal":%q,"public_key":%q,"grants":[%s]}`, name, principal, public, grants)
}

const readGrant = `{"mode":"read","scope":"label:board=b1"}`

func TestPolicyKeysParse(t *testing.T) {
	line := edKey(t, " alice@laptop")
	raw := withKeys(entry("alice-laptop", "alice", line, readGrant+`,{"mode":"write","scope":"bench:`+benchHex+`"}`))
	p, err := Parse([]byte(raw))
	if err != nil || len(p.Keys) != 1 || len(p.Coordinators) != 1 {
		t.Fatal(p, err)
	}
	k := p.Keys[0]
	if k.Name != "alice-laptop" || k.Principal != "alice" || strings.Contains(k.PublicKey, "alice@laptop") ||
		!strings.HasPrefix(k.PublicKey, "ssh-ed25519 ") || strings.Count(k.PublicKey, " ") != 1 || !strings.HasPrefix(k.Fingerprint, "SHA256:") {
		t.Fatalf("%+v", k)
	}
	want := []KeyGrant{
		{Mode: "read", Scope: benchlabels.Scope{Label: benchlabels.Selector{Key: "board", Value: "b1"}}},
		{Mode: "write", Scope: benchlabels.Scope{BenchID: benchHex}},
	}
	if len(k.Grants) != 2 || k.Grants[0] != want[0] || k.Grants[1] != want[1] {
		t.Fatalf("%+v", k.Grants)
	}
	if got, ok := p.ByFingerprint(k.Fingerprint); !ok || got.Name != "alice-laptop" {
		t.Fatal("ByFingerprint", got, ok)
	}
	if got, ok := p.ByKeyName("alice-laptop"); !ok || got.Fingerprint != k.Fingerprint {
		t.Fatal("ByKeyName", got, ok)
	}
	if _, ok := p.ByFingerprint("SHA256:nope"); ok {
		t.Fatal("ByFingerprint found a stranger")
	}
	if _, ok := p.ByKeyName("bob"); ok {
		t.Fatal("ByKeyName found a stranger")
	}
	// Identity-only keys, an ECDSA P-256 key and an omitted grants array are fine.
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	two := withKeys(entry("one", "op", edKey(t, ""), ""), `{"name":"two","principal":"op2","public_key":`+fmt.Sprintf("%q", lineOf(t, &ec.PublicKey, ""))+`}`)
	if p, err := Parse([]byte(two)); err != nil || len(p.Keys) != 2 || len(p.Keys[0].Grants) != 0 || len(p.Keys[1].Grants) != 0 {
		t.Fatal(p, err)
	}
}

func TestPolicyKeysOptional(t *testing.T) {
	if p, err := Parse([]byte(doc(suite))); err != nil || p.Keys != nil {
		t.Fatal("an M3 file has no keys", p.Keys, err)
	}
	if p, err := Parse([]byte(fuzzKeys)); err != nil || len(p.Keys) != 1 || len(p.Keys[0].Grants) != 2 {
		t.Fatal("the fuzz seed must be a valid file", p, err)
	}
	if p, err := Parse([]byte(withKeys())); err != nil || p.Keys == nil || len(p.Keys) != 0 {
		t.Fatal(`"keys":[] is an empty list`, p.Keys, err)
	}
}

// smallOrder is libsodium's published order-8 ed25519 point, repeated here from
// internal/remoteca/smallorder_test.go (TestClientKeyOfSmallOrderIsRefused) so
// this package's refusal does not depend on that test's arithmetic.
const smallOrder = "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05"

func TestPolicyKeyRefusals(t *testing.T) {
	good := edKey(t, "")
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaLine := lineOf(t, &rsaKey.PublicKey, " comment")
	small, err := hex.DecodeString(smallOrder)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, MaxKeys+1)
	for i := range many {
		many[i] = entry(fmt.Sprintf("k%d", i), "p", edKey(t, ""), "")
	}
	grants := make([]string, MaxKeyGrants+1)
	for i := range grants {
		grants[i] = fmt.Sprintf(`{"mode":"read","scope":"label:board=b%d"}`, i)
	}
	ca, _ := ssh.NewPublicKey(mustEd(t))
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{Key: ca, CertType: ssh.UserCert, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, signer); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"duplicate name":        withKeys(entry("a", "p", good, ""), entry("a", "p", edKey(t, ""), "")),
		"duplicate fingerprint": withKeys(entry("a", "p", good+" one", ""), entry("b", "p", good+" two", "")),
		"uppercase name":        withKeys(entry("Alice", "p", good, "")),
		"bad principal":         withKeys(entry("a", "a b", good, "")),
		"ssh-rsa":               withKeys(entry("a", "p", rsaLine, "")),
		"certificate":           withKeys(entry("a", "p", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert))), "")),
		"small order":           withKeys(entry("a", "p", lineOf(t, ed25519.PublicKey(small), ""), "")),
		"key with options":      withKeys(entry("a", "p", `command="x" `+good, "")),
		"two keys on one line":  withKeys(entry("a", "p", good+"\n"+edKey(t, ""), "")),
		"129 keys":              withKeys(many...),
		"33 grants":             withKeys(entry("a", "p", good, strings.Join(grants, ","))),
		"duplicate grant":       withKeys(entry("a", "p", good, readGrant+","+readGrant)),
		"mode admin":            withKeys(entry("a", "p", good, `{"mode":"admin","scope":"label:board=b1"}`)),
		"wildcard scope":        withKeys(entry("a", "p", good, `{"mode":"read","scope":"label:card=*"}`)),
		"bad scope":             withKeys(entry("a", "p", good, `{"mode":"read","scope":"bench:XYZ"}`)),
		"write needs holder":    withKeys(entry("a", "alice@example.com", good, `{"mode":"write","scope":"label:board=b1"}`)),
		"grant missing scope":   withKeys(entry("a", "p", good, `{"mode":"read"}`)),
		"grant unknown field":   withKeys(entry("a", "p", good, `{"mode":"read","scope":"label:board=b1","x":1}`)),
		"unknown entry key":     withKeys(`{"name":"a","principal":"p","public_key":"` + good + `","admin":true}`),
		"missing public_key":    withKeys(`{"name":"a","principal":"p"}`),
		"null grants":           withKeys(`{"name":"a","principal":"p","public_key":"` + good + `","grants":null}`),
		"null entry":            withKeys(`null`),
		"keys not an array":     `{"version":"superbench.remote-policy.v1","coordinators":[],"keys":{}}`,
		"duplicate keys key":    `{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[],"keys":[]}`,
		"issuers":               `{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[],"issuers":[]}`,
	}
	for name, raw := range cases {
		if p, err := Parse([]byte(raw)); !errors.Is(err, ErrPolicy) || p.Keys != nil || p.Coordinators != nil {
			t.Errorf("%s: accepted %+v %v", name, p, err)
		}
	}
}

func mustEd(t *testing.T) ed25519.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// TestHolderPatternParity pins this package's copy of the holder syntax, and
// the one in internal/protocol (unexported, read from source), to
// protocolv2.HolderPattern.
func TestHolderPatternParity(t *testing.T) {
	if holderPattern.String() != protocolv2.HolderPattern {
		t.Fatalf("remotepolicy %q != protocolv2 %q", holderPattern, protocolv2.HolderPattern)
	}
	src, err := os.ReadFile("../protocol/request.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("holderPattern\\s*=\\s*regexp\\.MustCompile\\(`([^`]*)`\\)").FindSubmatch(src)
	if m == nil || string(m[1]) != protocolv2.HolderPattern {
		t.Fatalf("internal/protocol's holder pattern %q != protocolv2 %q", m, protocolv2.HolderPattern)
	}
}
