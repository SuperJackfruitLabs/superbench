package remoteapi

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// doorFixture lists three keys: "wk" for the lease's holder, "worker", and
// "bob", both with read on board=a and write on the card's bench, and "eve"
// with no grant. It returns each name's public key line.
func doorFixture(t *testing.T) (*fixture, map[string]string) {
	t.Helper()
	f := newFixture(t)
	id, lines, keys := f.record(t).Workspace.ID, map[string]string{}, []string{}
	for _, k := range [][3]string{{"wk", "worker", "y"}, {"bob", "bob", "y"}, {"eve", "eve", ""}} {
		lines[k[0]] = ed25519Line(t)
		grants := `[]`
		if k[2] != "" {
			grants = `[{"mode":"read","scope":"label:board=a"},{"mode":"write","scope":"bench:` + id + `"}]`
		}
		keys = append(keys, `{"name":"`+k[0]+`","principal":"`+k[1]+`","public_key":"`+lines[k[0]]+`","grants":`+grants+`}`)
	}
	p, err := remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[` + strings.Join(keys, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	keyed(t, f, p)
	return f, lines
}

// ask answers command as the key named by public's fingerprint.
func (f *fixture) ask(t *testing.T, public, command string) ([]byte, uint32) {
	fp, _ := remoteca.Fingerprint(public)
	c, _ := f.m.Lookup(fp)
	return f.h.Answer(context.Background(), c, public, command)
}

func (f *fixture) door(t *testing.T, public, command string) (remoteproto.KeyCredential, *ssh.Certificate) {
	t.Helper()
	body, exit := f.ask(t, public, command)
	var c remoteproto.KeyCredential
	decoded(t, int(200+exit), body, "key_credential", &c) // exit 1 fails it
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(c.Certificate))
	cert, ok := parsed.(*ssh.Certificate)
	if err != nil || !ok {
		t.Fatal("certificate", err)
	}
	return c, cert
}

func (f *fixture) doorRefused(t *testing.T, public, command, code string) {
	t.Helper()
	body, exit := f.ask(t, public, command)
	if exit != 1 || bytes.Contains(body, []byte(`"certificate"`)) {
		t.Fatal("refusal", exit, string(body))
	}
	refusal(t, body, "key_credential", code)
}

func (f *fixture) certificates() int {
	st, _ := f.m.Status("card", 50)
	return len(st.Certificates)
}

func TestDoorReadIssuesWatcher(t *testing.T) {
	f, keys := doorFixture(t)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	c, cert := f.door(t, keys["wk"], "read card")
	b := f.record(t)
	if cert.KeyId != c.GrantID || cert.Extensions[remoteca.WatchExtensionName] != "v1 read "+c.GrantID+" worker" || c.User != "b-"+b.Workspace.ID || len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != c.User {
		t.Fatalf("certificate %+v %v", c, cert.Extensions)
	}
	if c.Mode != "read" || c.Principal != "worker" || c.GrantExpiresAt != "" || c.WorkingDirectory != b.Path || c.Address != address || c.HostKey != f.h.Authority.HostKeyLine() ||
		c.ValidBefore != f.now.Add(remoteca.WatcherValidity).Format(time.RFC3339) {
		t.Fatalf("credential %+v", c)
	}
	st, _ := f.m.Status("card", 50)
	fp, _ := remoteca.Fingerprint(keys["wk"])
	if r := st.Certificates[0]; len(st.Certificates) != 1 || r.Mode != "read" || r.Principal != "worker" || r.GrantID != c.GrantID || r.Fingerprint != fp || r.Serial != cert.Serial {
		t.Fatalf("record %+v", st.Certificates)
	}
	if line := logged.String(); strings.Count(line, "\n") != 1 || !strings.Contains(line, "read card") || !strings.Contains(line, "worker") || !strings.Contains(line, fp) || strings.Contains(line, "cert-v01") {
		t.Fatalf("log %q", line)
	}
}

func TestDoorReadWatchersOff(t *testing.T) {
	f, keys := doorFixture(t)
	f.h.Watchers = false
	f.doorRefused(t, keys["wk"], "read card", "watchers_off")
	if f.certificates() != 0 || len(f.extends) != 0 {
		t.Fatal("issued with watchers off")
	}
}

func TestDoorWriteIssuesKeyWriter(t *testing.T) {
	f, keys := doorFixture(t)
	c, cert := f.door(t, keys["wk"], "write card")
	b := f.record(t)
	l := b.Lease
	want := strings.Join([]string{"v1 write", l.ID, strconv.FormatUint(l.Generation, 10), l.Execution.ID, c.GrantID, "worker"}, " ")
	if cert.Extensions[remoteca.ExtensionName] != want || c.Mode != "write" || c.Principal != "worker" || c.GrantExpiresAt != "" || c.ValidBefore != f.now.Add(remoteca.WriterValidity).Format(time.RFC3339) {
		t.Fatalf("writer %+v %q", c, cert.Extensions)
	}
	st, _ := f.m.Status("card", 50)
	if r := st.Certificates[0]; len(st.Certificates) != 1 || r.Holder != "worker" || r.GrantID != c.GrantID || r.Principal != "worker" || r.LeaseID != l.ID || r.ExecutionID != l.Execution.ID || r.Mode != "write" {
		t.Fatalf("record %+v", st.Certificates)
	}
}

func TestDoorWriteNotHolder(t *testing.T) {
	f, keys := doorFixture(t)
	f.doorRefused(t, keys["bob"], "write card", "not_holder")
}

func TestDoorUnknownWorkspace(t *testing.T) {
	f, keys := doorFixture(t)
	f.doorRefused(t, keys["wk"], "read nosuch", "workspace_not_found")
	f.doorRefused(t, keys["wk"], "write nosuch", "workspace_not_found")
	f.doorRefused(t, keys["eve"], "read card", "forbidden")
	f.doorRefused(t, keys["wk"], "read card extra", "invalid_request")
}

func TestDoorFingerprintMismatch(t *testing.T) {
	f, keys := doorFixture(t)
	fp, _ := remoteca.Fingerprint(keys["wk"])
	wk, _ := f.m.Lookup(fp)
	for _, public := range []string{keys["bob"], ed25519Line(t), "ssh-rsa AAAA"} {
		body, exit := f.h.Answer(context.Background(), wk, public, "read card")
		if exit != 1 {
			t.Fatal(string(body))
		}
		refusal(t, body, "key_credential", "forbidden")
	}
	if body, _ := f.h.Answer(context.Background(), remotestate.Caller{UID: operator}, keys["wk"], "read card"); !bytes.Contains(body, []byte("forbidden")) {
		t.Fatal("a socket caller used the door", string(body))
	}
	if f.certificates() != 0 || len(f.extends) != 0 {
		t.Fatal("issued on a mismatch")
	}
}

func TestDoorRecordFailureWithholds(t *testing.T) {
	f, keys := doorFixture(t)
	// WatchGrant only reads; the first update is RecordCertificate's.
	f.m.Prep.Update = func(func(benchstate.Database, *sql.Tx) error) error { return errors.New("disk full") }
	f.doorRefused(t, keys["wk"], "read card", "unavailable")
	if len(f.extends) != 0 {
		t.Fatal("extended without a record")
	}
}

func TestDoorRenewalExtends(t *testing.T) {
	f, keys := doorFixture(t)
	first, _ := f.door(t, keys["wk"], "write card")
	f.now = f.now.Add(10 * time.Minute)
	second, _ := f.door(t, keys["wk"], "write card")
	if len(f.extends) != 2 || !f.extends[1].until.After(f.extends[0].until) || f.extends[0].claims != f.extends[1].claims || first.Certificate == second.Certificate {
		t.Fatal("renewal did not extend the same connections", f.extends)
	}
}

func TestDoorReplyHasNoToken(t *testing.T) {
	f, keys := doorFixture(t)
	for _, k := range []string{"wk", "bob"} {
		if body, _ := f.ask(t, keys[k], "write card"); bytes.Contains(body, []byte(f.token)) || bytes.Contains(body, []byte("lease_token")) {
			t.Fatal("reply names the lease token", string(body))
		}
	}
}

// TestSocketRoutesUnchangedAfterFactor pins the M1 credential and M3 watch
// replies, strictly decoded with the certificate masked, and their audit rows,
// across the issue steps they now share with the door.
func TestSocketRoutesUnchangedAfterFactor(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	g := f.added(t, operator, "principal", "alice", "key", "card")
	var w remoteproto.Credential
	var r remoteproto.WatchCredential
	status, body := f.credential(t, operator, ed25519Line(t))
	decoded(t, status, body, "writer_certificate", &w)
	status, body = f.watch(t, operator, "card", "alice", ed25519Line(t))
	decoded(t, status, body, "watcher_certificate", &r)
	b, a := f.record(t), f.h.Authority
	w.Certificate, r.Certificate = w.Certificate[:33], r.Certificate[:33]
	if w != (remoteproto.Credential{Certificate: "ssh-ed25519-cert-v01@openssh.com ", User: "b-" + b.Workspace.ID, Address: address, HostKey: a.HostKeyLine(), HostKeyFingerprint: a.HostFingerprint(),
		LeaseID: b.Lease.ID, Generation: b.Lease.Generation, ValidBefore: "2026-11-24T12:30:00Z", WorkingDirectory: b.Path}) {
		t.Fatalf("writer reply %+v", w)
	}
	if r != (remoteproto.WatchCredential{Certificate: "ssh-ed25519-cert-v01@openssh.com ", User: "b-" + b.Workspace.ID, Address: address, HostKey: a.HostKeyLine(), HostKeyFingerprint: a.HostFingerprint(),
		GrantID: g.GrantID, Principal: "alice", ValidBefore: "2026-11-24T12:15:00Z", WorkingDirectory: b.Path}) {
		t.Fatalf("watcher reply %+v", r)
	}
	st, _ := f.m.Status("card", 50)
	if c := st.Certificates; len(c) != 2 || c[1].Mode != "write" || c[1].Holder != "worker" || c[1].GrantID != "" || c[0].Mode != "read" || c[0].Holder != "" || c[0].GrantID != g.GrantID {
		t.Fatalf("records %+v", c)
	}
}
