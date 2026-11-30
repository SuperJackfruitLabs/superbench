package remoteca

import (
	"errors"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// keyWriterClaims are a key-list writer's: the lease fields plus the write
// grant and the key's principal.
func keyWriterClaims() Claims {
	c := testClaims()
	c.GrantID, c.Principal = testGrant, "alice"
	return c
}

func TestIssueKeyWriterShape(t *testing.T) {
	a, _ := openTemp(t)
	_, line := clientKey(t)
	issued, err := a.IssueWriter(line, keyWriterClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	cert := parseLine(t, issued.Line)
	if want := "v1 write " + testLease + " 7 " + testExec + " " + testGrant + " alice"; cert.Extensions[ExtensionName] != want || len(cert.Extensions) != 2 {
		t.Fatalf("lease extension %q", cert.Extensions)
	}
	if cert.KeyId != testLease || cert.ValidBefore-cert.ValidAfter != uint64((WriterValidity+ClockSkew)/time.Second) {
		t.Fatal("key id or window", cert.KeyId, cert.ValidBefore-cert.ValidAfter)
	}
	got, _, err := a.Verify("b-"+testBench, cert, testNow)
	if err != nil || got != keyWriterClaims() {
		t.Fatal("verify", got, err)
	}
}

func TestIssueWriterRefusesHalfGrant(t *testing.T) {
	a, _ := openTemp(t)
	_, line := clientKey(t)
	for name, spoil := range map[string]func(*Claims){
		"grant without principal": func(c *Claims) { c.Principal = "" },
		"principal without grant": func(c *Claims) { c.GrantID = "" },
		"bad principal":           func(c *Claims) { c.Principal = "-alice" },
		"spaced principal":        func(c *Claims) { c.Principal = "alice bob" },
		"short grant":             func(c *Claims) { c.GrantID = testGrant[:31] },
		"read mode":               func(c *Claims) { c.Mode = "read" },
	} {
		c := keyWriterClaims()
		spoil(&c)
		if _, err := a.IssueWriter(line, c, testNow); !errors.Is(err, ErrCertificate) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerifyRefusesSixOrEightFields(t *testing.T) {
	a, _ := openTemp(t)
	_, line := clientKey(t)
	issued, err := a.IssueWriter(line, keyWriterClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	base := parseLine(t, issued.Line)
	seven := base.Extensions[ExtensionName]
	for name, value := range map[string]string{
		"six":           "v1 write " + testLease + " 7 " + testExec + " " + testGrant,
		"eight":         seven + " extra",
		"trailing":      seven + " ",
		"bad principal": "v1 write " + testLease + " 7 " + testExec + " " + testGrant + " -alice",
		"bad grant":     "v1 write " + testLease + " 7 " + testExec + " " + testGrant[:31] + "g alice",
		"empty grant":   "v1 write " + testLease + " 7 " + testExec + "  alice",
	} {
		cert := resign(t, base, a.ca, func(c *ssh.Certificate) { c.Extensions[ExtensionName] = value })
		if c, got, err := a.Verify("b-"+testBench, cert, testNow); !errors.Is(err, ErrCertificate) || got != nil || c != (Claims{}) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	// The same CA re-signing the 7-field value is accepted: only the shape refused.
	if _, _, err := a.Verify("b-"+testBench, resign(t, base, a.ca, func(*ssh.Certificate) {}), testNow); err != nil {
		t.Fatal("control", err)
	}
}

func TestSocketWriterUnchanged(t *testing.T) {
	if got := formatExtension(testClaims()); got != "v1 write fedcba9876543210fedcba9876543210 7 00112233445566778899aabbccddeeff" {
		t.Fatalf("socket writer extension %q", got)
	}
	a, _ := openTemp(t)
	_, line := clientKey(t)
	issued, err := a.IssueWriter(line, testClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	cert := parseLine(t, issued.Line)
	got, _, err := a.Verify("b-"+testBench, cert, testNow)
	if err != nil || got != testClaims() || got.GrantID != "" || got.Principal != "" {
		t.Fatal("socket writer claims", got, err)
	}
}
