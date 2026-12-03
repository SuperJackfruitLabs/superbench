package remotepolicy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func relayEntry(name, public string, extra ...string) string {
	parts := append([]string{`"kind":"relay"`, fmt.Sprintf(`"name":%q`, name), fmt.Sprintf(`"public_key":%q`, public)}, extra...)
	return "{" + strings.Join(parts, ",") + "}"
}

func TestRelayEntryParses(t *testing.T) {
	line := edKey(t, " ws@front")
	other := edKey(t, "")
	p, err := Parse([]byte(withKeys(relayEntry("front-1", line), entry("alice", "alice", other, readGrant))))
	if err != nil || len(p.Relays) != 1 || len(p.Keys) != 1 {
		t.Fatal(p, err)
	}
	k, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(line))
	r := p.Relays[0]
	if r.Name != "front-1" || r.Fingerprint != ssh.FingerprintSHA256(k) || strings.Contains(r.PublicKey, "ws@front") || !strings.HasPrefix(r.PublicKey, "ssh-ed25519 ") {
		t.Fatalf("%+v", r)
	}
	if got, ok := p.RelayByFingerprint(r.Fingerprint); !ok || got != r {
		t.Fatal(got, ok)
	}
	if _, ok := p.RelayByFingerprint("SHA256:nope"); ok {
		t.Fatal("unknown fingerprint found")
	}
	// A relay is not an operator key.
	if _, ok := p.ByFingerprint(r.Fingerprint); ok || len(p.Keys) != 1 || p.Keys[0].Name != "alice" {
		t.Fatal("relay leaked into Keys")
	}
	// Field order does not matter; relays alone are fine.
	if p, err := Parse([]byte(withKeys(`{"public_key":` + fmt.Sprintf("%q", line) + `,"name":"a","kind":"relay"}`))); err != nil || len(p.Relays) != 1 || len(p.Keys) != 0 {
		t.Fatal(p, err)
	}
}

func TestRelayEntryRefusesPrincipalOrGrants(t *testing.T) {
	line := edKey(t, "")
	for name, extra := range map[string]string{
		"principal":   `"principal":"alice"`,
		"grants":      `"grants":[` + readGrant + `]`,
		"empty grant": `"grants":[]`,
		"unknown":     `"extra":1`,
		"duplicate":   `"kind":"relay"`,
	} {
		if _, err := Parse([]byte(withKeys(relayEntry("front", line, extra)))); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for name, raw := range map[string]string{
		"no name":     `{"kind":"relay","public_key":"` + line + `"}`,
		"no key":      `{"kind":"relay","name":"front"}`,
		"bad kind":    `{"kind":"admin","name":"front","public_key":"` + line + `"}`,
		"kind number": `{"kind":7,"name":"front","public_key":"` + line + `"}`,
		"bad name":    relayEntry("Front", line),
	} {
		if _, err := Parse([]byte(withKeys(raw))); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestRelayNameUnique(t *testing.T) {
	a, b := edKey(t, ""), edKey(t, "")
	if _, err := Parse([]byte(withKeys(relayEntry("front", a), relayEntry("front", b)))); err == nil || !strings.Contains(err.Error(), "duplicate relay name") {
		t.Fatal("duplicate name", err)
	}
	if _, err := Parse([]byte(withKeys(relayEntry("one", a), relayEntry("two", a)))); err == nil || !strings.Contains(err.Error(), "duplicate key fingerprint") {
		t.Fatal("same key twice", err)
	}
	// One key cannot be both a relay and an operator key, in either order.
	if _, err := Parse([]byte(withKeys(relayEntry("one", a), entry("alice", "alice", a, readGrant)))); err == nil {
		t.Fatal("relay then operator key accepted")
	}
	if _, err := Parse([]byte(withKeys(entry("alice", "alice", a, readGrant), relayEntry("one", a)))); err == nil {
		t.Fatal("operator key then relay accepted")
	}
	// A relay and an operator key may share a name: the namespaces differ.
	if _, err := Parse([]byte(withKeys(relayEntry("front", a), entry("front", "alice", b, readGrant)))); err != nil {
		t.Fatal(err)
	}
}

func TestRelayKeyEd25519Only(t *testing.T) {
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecLine := lineOf(t, &ec.PublicKey, "")
	// The same line is a fine operator key, so the refusal is the relay's own.
	if _, err := Parse([]byte(withKeys(entry("op", "op", ecLine, readGrant)))); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(withKeys(relayEntry("front", ecLine)))); err == nil || !strings.Contains(err.Error(), "ssh-ed25519") {
		t.Fatal("ecdsa relay accepted", err)
	}
	if _, err := Parse([]byte(withKeys(relayEntry("front", "ssh-ed25519 AAAA")))); err == nil {
		t.Fatal("garbage relay key accepted")
	}
}
