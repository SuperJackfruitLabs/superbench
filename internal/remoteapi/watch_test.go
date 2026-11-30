package remoteapi

import (
	"bytes"
	"database/sql"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

func (f *fixture) watch(t *testing.T, uid uint32, key, principal, public string) (int, []byte) {
	t.Helper()
	return f.call(t, uid, "/v2/remote/watch", remoteproto.WatchRequest{Version: remoteproto.Version, Operation: "watcher_certificate", Key: key, Principal: principal, PublicKey: public})
}

func (f *fixture) watched(t *testing.T, uid uint32, public string) remoteproto.WatchCredential {
	t.Helper()
	var c remoteproto.WatchCredential
	status, body := f.watch(t, uid, "card", "alice", public)
	decoded(t, status, body, "watcher_certificate", &c)
	return c
}

func TestWatcherCertificateIssues(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	g := f.added(t, operator, "principal", "alice", "key", "card", "expires_at", "2026-11-24T20:00:00Z")
	status, body := f.watch(t, operator, "card", "alice", ed25519Line(t))
	if status != 200 || bytes.Contains(body, []byte("lease")) || bytes.Contains(body, []byte(f.token)) {
		t.Fatal(status, string(body))
	}
	var c remoteproto.WatchCredential
	decoded(t, status, body, "watcher_certificate", &c)
	b := f.record(t)
	if c.User != "b-"+b.Workspace.ID || c.WorkingDirectory != b.Path || c.Address != address || c.GrantID != g.GrantID || c.Principal != "alice" || c.GrantExpiresAt != "2026-11-24T20:00:00Z" {
		t.Fatalf("credential %+v", c)
	}
	if c.HostKey != f.h.Authority.HostKeyLine() || c.HostKeyFingerprint != f.h.Authority.HostFingerprint() || c.ValidBefore != f.now.Add(remoteca.WatcherValidity).Format(time.RFC3339) {
		t.Fatalf("host key or validity %+v", c)
	}
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(c.Certificate))
	cert, ok := parsed.(*ssh.Certificate)
	if err != nil || !ok || cert.KeyId != g.GrantID || cert.Extensions[remoteca.WatchExtensionName] != "v1 read "+g.GrantID+" alice" || len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != c.User {
		t.Fatal("certificate", err, cert)
	}
	if _, ok := cert.Extensions[remoteca.ExtensionName]; ok {
		t.Fatal("watcher certificate carries the lease extension")
	}
	st, err := f.m.Status("card", 50)
	if err != nil || len(st.Certificates) != 1 || st.Certificates[0].Serial != cert.Serial || st.Certificates[0].LeaseID != "" {
		t.Fatal("watcher certificate not audited", st, err)
	}
	if len(f.extends) != 1 || f.extends[0].claims.Mode != "read" || f.extends[0].claims.GrantID != g.GrantID || f.extends[0].claims.Principal != "alice" || f.extends[0].fingerprint != st.Certificates[0].Fingerprint {
		t.Fatal("extend", f.extends)
	}
	f.added(t, operator, "principal", "alice", "scope", "label:board=a")
	if c := f.watched(t, operator, ed25519Line(t)); c.GrantExpiresAt != "" || c.GrantID == g.GrantID {
		t.Fatalf("the longest-lived grant is not preferred: %+v", c)
	}
}

func TestWatcherCertificateWithoutGrantForbidden(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	status, body := f.watch(t, operator, "card", "alice", ed25519Line(t))
	if status != 403 {
		t.Fatal(status, string(body))
	}
	refusal(t, body, "watcher_certificate", "forbidden")
	f.added(t, operator, "principal", "bob", "key", "card")
	status, body = f.watch(t, operator, "card", "alice", ed25519Line(t))
	if status != 403 {
		t.Fatal("bob's grant let alice watch", status, string(body))
	}
	// A coordinator may not use an operator's grant.
	status, body = f.watch(t, suiteUID, "card", "bob", ed25519Line(t))
	if status != 403 {
		t.Fatal("coordinator used an operator grant", status, string(body))
	}
	if len(f.extends) != 0 {
		t.Fatal("refusal extended", f.extends)
	}
	status, body = f.watch(t, operator, "card", "bob", "ssh-rsa AAAA")
	if status != 400 {
		t.Fatal("bad key", status, string(body))
	}
	refusal(t, body, "watcher_certificate", "invalid_request")
}

func TestWatcherRecordFailureWithholdsCertificate(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	f.added(t, operator, "principal", "alice", "key", "card")
	update := f.m.Prep.Update
	// WatchGrant only reads; the next update is RecordCertificate's.
	f.m.Prep.Update = func(fn func(benchstate.Database, *sql.Tx) error) error {
		return errors.New("disk full")
	}
	status, body := f.watch(t, operator, "card", "alice", ed25519Line(t))
	if status != 503 || bytes.Contains(body, []byte(`"certificate":`)) || bytes.Contains(body, []byte("cert-v01")) || len(f.extends) != 0 {
		t.Fatal("certificate returned without an audit row", status, string(body), f.extends)
	}
	refusal(t, body, "watcher_certificate", "unavailable")
	f.m.Prep.Update = update
	f.watched(t, operator, ed25519Line(t))
}

func TestWatcherRenewalExtends(t *testing.T) {
	f := newFixture(t)
	watching(t, f)
	f.added(t, operator, "principal", "alice", "key", "card")
	public := ed25519Line(t)
	first := f.watched(t, operator, public)
	f.now = f.now.Add(10 * time.Minute)
	second := f.watched(t, operator, public)
	if len(f.extends) != 2 || !f.extends[1].until.After(f.extends[0].until) || f.extends[0].claims != f.extends[1].claims || f.extends[0].fingerprint != f.extends[1].fingerprint {
		t.Fatal("renewal did not extend the same connections", f.extends)
	}
	if first.Certificate == second.Certificate || second.ValidBefore != f.now.Add(remoteca.WatcherValidity).Format(time.RFC3339) {
		t.Fatal("renewal", first, second)
	}
}

// TestGrantRefusalCodes pins the error mapping both routes share.
func TestGrantRefusalCodes(t *testing.T) {
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		bench.ErrNotFound:                    {404, "workspace_not_found"},
		remotegrant.ErrNotFound:              {404, "not_found"},
		remotegrant.ErrGrant:                 {400, "invalid_request"},
		remotestate.ErrForbidden:             {403, "forbidden"},
		remotestate.ErrConflict:              {409, "conflict"},
		remotestate.ErrUnavailable:           {503, "unavailable"},
		errors.Join(remotestate.ErrConflict): {409, "conflict"},
		errors.New("anything else"):          {503, "unavailable"},
	} {
		w := httptest.NewRecorder()
		refuseGrant(w, "grant_add", err)
		if w.Code != want.status {
			t.Error(err, w.Code)
		}
		refusal(t, w.Body.Bytes(), "grant_add", want.code)
	}
}
