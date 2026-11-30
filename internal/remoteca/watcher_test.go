package remoteca

import (
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	testGrant     = "abcdefabcdefabcdefabcdefabcdef01"
	testPrincipal = "agentpod:user_42"
)

func watcherClaims() Claims {
	return Claims{BenchID: testBench, Mode: "read", GrantID: testGrant, Principal: testPrincipal}
}

func watcherAuthority(t *testing.T) *Authority {
	t.Helper()
	a, _ := openTemp(t)
	a.AllowWatchers(true)
	return a
}

func issueWatcher(t *testing.T, a *Authority) *ssh.Certificate {
	t.Helper()
	_, line := clientKey(t)
	issued, err := a.IssueWatcher(line, watcherClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	return parseLine(t, issued.Line)
}

func TestIssueWatcherShape(t *testing.T) {
	a := watcherAuthority(t)
	_, line := clientKey(t)
	issued, err := a.IssueWatcher(line, watcherClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	cert := parseLine(t, issued.Line)
	if cert.CertType != ssh.UserCert || cert.KeyId != testGrant {
		t.Fatalf("type %d key id %q", cert.CertType, cert.KeyId)
	}
	if len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != "b-"+testBench {
		t.Fatalf("principals %v", cert.ValidPrincipals)
	}
	if cert.ValidBefore-cert.ValidAfter != 16*60 || cert.ValidAfter != uint64(testNow.Add(-time.Minute).Unix()) || cert.ValidBefore != uint64(testNow.Add(15*time.Minute).Unix()) {
		t.Fatalf("window %d..%d", cert.ValidAfter, cert.ValidBefore)
	}
	want := map[string]string{"permit-pty": "", WatchExtensionName: "v1 read " + testGrant + " " + testPrincipal}
	if !maps.Equal(cert.Extensions, want) || len(cert.CriticalOptions) != 0 {
		t.Fatalf("extensions %v critical %v", cert.Extensions, cert.CriticalOptions)
	}
	if _, ok := cert.Extensions[ExtensionName]; ok {
		t.Fatal("watcher certificate carries the lease extension")
	}
	if WatcherValidity != 15*time.Minute || WatchExtensionName != "superbench-watch@superbench.dev" {
		t.Fatal(WatcherValidity, WatchExtensionName)
	}
	if !issued.ValidBefore.Equal(testNow.Add(WatcherValidity)) || issued.Serial == 0 || issued.Fingerprint == "" {
		t.Fatalf("issued %+v", issued)
	}
}

func TestIssueWatcherRefusesClaims(t *testing.T) {
	a := watcherAuthority(t)
	_, line := clientKey(t)
	cases := map[string]func(*Claims){
		"mode write":       func(c *Claims) { c.Mode = "write" },
		"mode empty":       func(c *Claims) { c.Mode = "" },
		"lease set":        func(c *Claims) { c.LeaseID = testLease },
		"execution set":    func(c *Claims) { c.ExecutionID = testExec },
		"generation set":   func(c *Claims) { c.Generation = 1 },
		"empty principal":  func(c *Claims) { c.Principal = "" },
		"spaced principal": func(c *Claims) { c.Principal = "agentpod:a b" },
		"long principal":   func(c *Claims) { c.Principal = strings.Repeat("a", 129) },
		"short grant":      func(c *Claims) { c.GrantID = testGrant[:31] },
		"upper grant":      func(c *Claims) { c.GrantID = strings.ToUpper(testGrant) },
		"empty grant":      func(c *Claims) { c.GrantID = "" },
		"bad bench":        func(c *Claims) { c.BenchID = "abc" },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			c := watcherClaims()
			spoil(&c)
			if _, err := a.IssueWatcher(line, c, testNow); !errors.Is(err, ErrCertificate) {
				t.Fatalf("IssueWatcher = %v, want ErrCertificate", err)
			}
		})
	}
	if _, err := a.IssueWatcher(line, watcherClaims(), testNow); err != nil {
		t.Fatalf("valid claims refused: %v", err)
	}
}

func TestVerifyWatcher(t *testing.T) {
	a := watcherAuthority(t)
	cert := issueWatcher(t, a)
	got, gotCert, err := a.Verify("b-"+testBench, cert, testNow)
	if err != nil || gotCert != cert || got != watcherClaims() {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	if _, _, err := a.Verify("b-"+testLease, cert, testNow); !errors.Is(err, ErrCertificate) {
		t.Fatalf("another bench accepted: %v", err)
	}
	a.AllowWatchers(false)
	if _, _, err := a.Verify("b-"+testBench, cert, testNow); !errors.Is(err, ErrCertificate) {
		t.Fatalf("watchers off: Verify = %v, want ErrCertificate", err)
	}
	_, line := clientKey(t)
	if _, err := a.IssueWatcher(line, watcherClaims(), testNow); !errors.Is(err, ErrCertificate) {
		t.Fatalf("watchers off: IssueWatcher = %v, want ErrCertificate", err)
	}
	// Off is the default, and a writer is unaffected by it.
	b, _ := openTemp(t)
	if _, _, err := b.Verify("b-"+testBench, resign(t, cert, b.ca, func(*ssh.Certificate) {}), testNow); !errors.Is(err, ErrCertificate) {
		t.Fatalf("default authority accepted a read certificate: %v", err)
	}
	issued, err := b.IssueWriter(line, testClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if c, _, err := b.Verify("b-"+testBench, parseLine(t, issued.Line), testNow); err != nil || c != testClaims() {
		t.Fatalf("writer with watchers off: %+v %v", c, err)
	}
}

func TestVerifyRefusesMixedOrStretched(t *testing.T) {
	a := watcherAuthority(t)
	base := issueWatcher(t, a)
	_, line := clientKey(t)
	issued, err := a.IssueWriter(line, testClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	writer := parseLine(t, issued.Line)
	user := "b-" + testBench
	watch := func(v string) func(*ssh.Certificate) {
		return func(c *ssh.Certificate) { c.Extensions[WatchExtensionName] = v }
	}
	value := "v1 read " + testGrant + " " + testPrincipal
	cases := map[string]*ssh.Certificate{
		"both extensions on read":  resign(t, base, a.ca, func(c *ssh.Certificate) { c.Extensions[ExtensionName] = writer.Extensions[ExtensionName] }),
		"both extensions on write": resign(t, writer, a.ca, watch("v1 read "+testLease+" "+testPrincipal)),
		"neither extension":        resign(t, base, a.ca, func(c *ssh.Certificate) { delete(c.Extensions, WatchExtensionName) }),
		"read 31-minute window":    resign(t, base, a.ca, func(c *ssh.Certificate) { c.ValidBefore = c.ValidAfter + 31*60 }),
		"read 17-minute window":    resign(t, base, a.ca, func(c *ssh.Certificate) { c.ValidBefore = c.ValidAfter + 17*60 }),
		"key id differs":           resign(t, base, a.ca, func(c *ssh.Certificate) { c.KeyId = testLease }),
		"write under watch name":   resign(t, base, a.ca, watch("v1 write "+testGrant+" "+testPrincipal)),
		"lease value under watch":  resign(t, base, a.ca, watch(writer.Extensions[ExtensionName])),
		"read under lease name": resign(t, base, a.ca, func(c *ssh.Certificate) {
			delete(c.Extensions, WatchExtensionName)
			c.Extensions[ExtensionName] = value
		}),
		"version v2":        resign(t, base, a.ca, watch("v2 read "+testGrant+" "+testPrincipal)),
		"extra field":       resign(t, base, a.ca, watch(value+" x")),
		"missing principal": resign(t, base, a.ca, watch("v1 read "+testGrant)),
		"empty principal":   resign(t, base, a.ca, watch("v1 read "+testGrant+" ")),
		"bad principal":     resign(t, base, a.ca, watch("v1 read "+testGrant+" -x")),
		"upper grant": resign(t, base, a.ca, func(c *ssh.Certificate) {
			c.KeyId = strings.ToUpper(testGrant)
			watch("v1 read " + c.KeyId + " " + testPrincipal)(c)
		}),
		"double space":        resign(t, base, a.ca, watch("v1 read  "+testGrant+" "+testPrincipal)),
		"other CA":            resign(t, base, a.host, func(*ssh.Certificate) {}),
		"port forwarding":     resign(t, base, a.ca, func(c *ssh.Certificate) { c.Extensions["permit-port-forwarding"] = "" }),
		"infinite validity":   resign(t, base, a.ca, func(c *ssh.Certificate) { c.ValidBefore = ssh.CertTimeInfinity }),
		"tampered after sign": func() *ssh.Certificate { c := *base; c.KeyId = testLease; return &c }(),
	}
	for name, cert := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := a.Verify(user, cert, testNow); !errors.Is(err, ErrCertificate) {
				t.Fatalf("Verify = %v, want ErrCertificate", err)
			}
		})
	}
	// A writer window stays 31 minutes; only a read certificate is held to 16.
	if _, _, err := a.Verify(user, resign(t, writer, a.ca, func(c *ssh.Certificate) { c.ValidBefore = c.ValidAfter + 31*60 }), testNow); err != nil {
		t.Fatalf("31-minute writer refused: %v", err)
	}
	if _, _, err := a.Verify(user, resign(t, base, a.ca, func(*ssh.Certificate) {}), testNow); err != nil {
		t.Fatalf("re-signed base refused: %v", err)
	}
}

func TestWriterClaimsCarryMode(t *testing.T) {
	a := watcherAuthority(t)
	_, line := clientKey(t)
	issued, err := a.IssueWriter(line, testClaims(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := a.Verify("b-"+testBench, parseLine(t, issued.Line), testNow)
	if err != nil || c.Mode != "write" || c.GrantID != "" || c.Principal != "" {
		t.Fatalf("writer claims %+v %v", c, err)
	}
	// A read claim never becomes a writer certificate.
	for name, spoil := range map[string]func(*Claims){
		"mode read":     func(c *Claims) { c.Mode = "read" },
		"mode other":    func(c *Claims) { c.Mode = "admin" },
		"grant set":     func(c *Claims) { c.GrantID = testGrant },
		"principal set": func(c *Claims) { c.Principal = testPrincipal },
	} {
		c := testClaims()
		spoil(&c)
		if _, err := a.IssueWriter(line, c, testNow); !errors.Is(err, ErrCertificate) {
			t.Errorf("%s: IssueWriter = %v, want ErrCertificate", name, err)
		}
	}
	legacy := testClaims()
	legacy.Mode = ""
	if _, err := a.IssueWriter(line, legacy, testNow); err != nil {
		t.Fatalf("writer claims without a mode refused: %v", err)
	}
}

func TestVerifyWatcherWindowEdges(t *testing.T) {
	a := watcherAuthority(t)
	cert := issueWatcher(t, a)
	for at, ok := range map[time.Duration]bool{
		-time.Minute:                 true,
		-time.Minute - time.Second:   false,
		15*time.Minute - time.Second: true,
		15 * time.Minute:             false,
	} {
		_, _, err := a.Verify("b-"+testBench, cert, testNow.Add(at))
		if ok && err != nil || !ok && !errors.Is(err, ErrCertificate) {
			t.Errorf("at T%+v: ok %v, err %v", at, ok, err)
		}
	}
}
