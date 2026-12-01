package remoteapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

type oidcFixture struct {
	*fixture
	p    remotepolicy.Policy
	priv ed25519.PrivateKey
	n    int
	log  bytes.Buffer
}

var b64 = base64.RawURLEncoding.EncodeToString

// oidcDoor is newFixture with watchers and remote_oidc on and two issuers:
// "acme", whose inline key signs jwt's tokens and whose rules give alice read
// on board=a and write on card's bench and bob read on board=z, and "beta",
// fetched from a jwks_uri no test reaches. It captures the log.
func oidcDoor(t *testing.T) *oidcFixture {
	f := newFixture(t)
	watching(t, f)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	o := &oidcFixture{fixture: f, priv: priv}
	acme := `{"name":"acme","issuer":"https://id.example","audience":"https://h.example","jwks":{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + b64(pub) + `","kid":"k1"}]},"rules":[` +
		`{"match":{"sub":"alice"},"grants":[{"mode":"read","scope":"label:board=a"},{"mode":"write","scope":"bench:` + f.record(t).Workspace.ID + `"}]},` +
		`{"match":{"sub":"bob"},"grants":[{"mode":"read","scope":"label:board=z"}]}]}`
	beta := `{"name":"beta","issuer":"https://beta.example","audience":"https://h.example","jwks_uri":"https://beta.example/jwks?v=1","max_token_seconds":300}`
	var err error
	if o.p, err = remotepolicy.Parse([]byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` + acme + `,` + beta + `]}`)); err != nil {
		t.Fatal(err)
	}
	f.m.Policy.Store(o.p)
	src := &remoteoidc.Source{}
	f.m.OIDC, f.h.OIDCOn, f.h.JWKS, f.h.OIDC = true, true, src, remoteoidc.NewVerifier(src, func() time.Time { return f.now })
	log.SetOutput(&o.log)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return o
}

// jwt is a fresh acme token for sub, valid five minutes.
func (o *oidcFixture) jwt(sub string) []byte {
	o.n++
	claims, _ := json.Marshal(map[string]any{"iss": "https://id.example", "aud": "https://h.example", "sub": sub, "iat": o.now.Unix(), "exp": o.now.Unix() + 300, "jti": strconv.Itoa(o.n)})
	input := b64([]byte(`{"alg":"EdDSA","kid":"k1"}`)) + "." + b64(claims)
	return []byte(input + "." + b64(ed25519.Sign(o.priv, []byte(input))))
}

// answer asks the door and fails if the reply or the log holds any part of
// the token longer than 15 bytes.
func (o *oidcFixture) answer(t *testing.T, public, command string, token []byte) ([]byte, uint32) {
	t.Helper()
	cmd, _ := remoteproto.ParseDoorCommand(command)
	body, exit := o.h.AnswerOIDC(context.Background(), public, cmd, token)
	for _, part := range bytes.Split(token, []byte(".")) {
		if len(part) > 15 && (bytes.Contains(body, part) || bytes.Contains(o.log.Bytes(), part)) {
			t.Fatalf("token part %q in %s %s", part, body, o.log.Bytes())
		}
	}
	return body, exit
}

func (o *oidcFixture) issued(t *testing.T, public, command string, token []byte) (remoteproto.KeyCredential, *ssh.Certificate) {
	t.Helper()
	body, exit := o.answer(t, public, command, token)
	var c remoteproto.KeyCredential
	decoded(t, int(200+exit), body, "oidc_credential", &c)
	parsed, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(c.Certificate))
	cert, ok := parsed.(*ssh.Certificate)
	if !ok {
		t.Fatal("certificate", c.Certificate)
	}
	return c, cert
}

// grantID is the ID of alice's rule grant n.
func (o *oidcFixture) grantID(n int) string {
	r := o.p.Issuers[0].Rules[0]
	return remotegrant.IssuerGrant(remotegrant.IssuerCreator("acme", r.ID), "acme:alice", r.Grants[n].Mode, r.Grants[n].Scope, time.Time{}).ID
}

func TestOIDCDoorRead(t *testing.T) {
	o, public := oidcDoor(t), ed25519Line(t)
	c, cert := o.issued(t, public, "oidc read card", append(o.jwt("alice"), "\n"...))
	b, id := o.record(t), o.grantID(0)
	if c.User != "b-"+b.Workspace.ID || c.Principal != "acme:alice" || c.GrantID != id || c.Mode != "read" || cert.KeyId != id ||
		cert.Extensions[remoteca.WatchExtensionName] != "v1 read "+id+" acme:alice" || c.WorkingDirectory != b.Path ||
		c.ValidBefore != o.now.Add(remoteca.WatcherValidity).Format(time.RFC3339) || c.GrantExpiresAt != c.ValidBefore {
		t.Fatalf("credential %+v %v", c, cert.Extensions)
	}
	st, _ := o.m.Status("card", 50)
	fp, _ := remoteca.Fingerprint(public)
	if r := st.Certificates; len(r) != 1 || r[0].Principal != "acme:alice" || r[0].GrantID != id || r[0].Fingerprint != fp || r[0].Mode != "read" || len(o.extends) != 1 {
		t.Fatalf("record %+v", r)
	}
	if line := o.log.String(); !strings.HasSuffix(line, " remote oidc credential: read card for acme:alice ("+fp+")\n") || strings.Count(line, "\n") != 1 {
		t.Fatalf("log %q", line)
	}
}

func TestOIDCDoorWrite(t *testing.T) {
	o := oidcDoor(t)
	store, ctx := bench.Store{State: o.state, Data: filepath.Join(filepath.Dir(o.state), "data")}, context.Background()
	if _, err := store.ReleaseWorkspaceContext(ctx, "card", o.token); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcquireWorkspaceContext(ctx, "card", "acme:alice"); err != nil {
		t.Fatal(err)
	}
	c, cert := o.issued(t, ed25519Line(t), "oidc write card", o.jwt("alice"))
	l := o.record(t).Lease
	want := strings.Join([]string{"v1 write", l.ID, strconv.FormatUint(l.Generation, 10), l.Execution.ID, o.grantID(1), "acme:alice"}, " ")
	if ext := cert.Extensions[remoteca.ExtensionName]; ext != want || len(strings.Fields(ext)) != 7 || c.Mode != "write" || c.Principal != "acme:alice" ||
		c.GrantID != o.grantID(1) || c.ValidBefore != o.now.Add(remoteca.WriterValidity).Format(time.RFC3339) || c.GrantExpiresAt != c.ValidBefore {
		t.Fatalf("writer %+v %q", c, cert.Extensions)
	}
	st, _ := o.m.Status("card", 50)
	if r := st.Certificates; len(r) != 1 || r[0].Holder != "acme:alice" || r[0].Principal != "acme:alice" || r[0].Mode != "write" || r[0].LeaseID != l.ID {
		t.Fatalf("record %+v", r)
	}
}

func TestOIDCDoorCodes(t *testing.T) {
	o, public, replayed, spared := oidcDoor(t), ed25519Line(t), []byte(nil), []byte(nil)
	verifier := o.h.OIDC
	for _, c := range []struct {
		command, sub, code, logged string
		set                        func()
	}{
		{"oidc read card", "alice", "oidc_off", "- oidc_off", func() { o.h.OIDCOn = false }},
		{"oidc read card", "alice", "oidc_off", "- oidc_off", func() { o.h.OIDCOn = true; o.m.Policy.Store(remotepolicy.Policy{}) }},
		{"read card", "alice", "invalid_request", "- invalid_request", func() { o.m.Policy.Store(o.p) }},
		{"oidc read card", "", "invalid_request", "- invalid_request", func() { replayed = bytes.Repeat([]byte("a"), remoteproto.MaxDoorToken+1) }},
		{"oidc read card", "", "invalid_token", "- malformed", func() { replayed = []byte("not.a.token") }},
		{"oidc read nosuch", "", "workspace_not_found", "acme workspace_not_found", func() { replayed = o.jwt("alice") }},
		{"oidc read card", "", "invalid_token", "acme replayed", nil},
		{"oidc read card", "bob", "forbidden", "acme forbidden", nil},
		{"oidc read card", "carol", "forbidden", "acme forbidden", nil},
		{"oidc write card", "alice", "not_holder", "acme not_holder", nil},
		{"oidc read nosuch", "carol", "forbidden", "acme forbidden", nil},
		{"oidc write nosuch", "carol", "forbidden", "acme forbidden", nil},
		{"oidc write card", "bob", "forbidden", "acme forbidden", nil},
		{"oidc read card", "", "watchers_off", "- watchers_off", func() {
			o.h.Watchers, spared = false, o.jwt("alice")
			replayed = spared
		}},
		{"oidc read card", "alice", "unavailable", "- unavailable", func() {
			o.h.Watchers, o.h.OIDC = true, remoteoidc.NewVerifier(nil, func() time.Time { return o.now })
		}},
	} {
		if c.set != nil {
			c.set()
		}
		token := replayed
		if c.sub != "" {
			token = o.jwt(c.sub)
		}
		o.log.Reset()
		body, exit := o.answer(t, public, c.command, token)
		if refusal(t, body, "oidc_credential", c.code); exit != 1 || !strings.HasSuffix(o.log.String(), " remote oidc refused: "+c.logged+"\n") {
			t.Fatalf("%+v: %d %q", c, exit, o.log.String())
		}
	}
	if o.certificates() != 0 || len(o.extends) != 0 {
		t.Fatal("issued on a refusal")
	}
	o.h.OIDC = verifier // watchers_off did not spend its token
	o.issued(t, public, "oidc read card", spared)
}

// TestOIDCDoorNeverLeaksToken: answer checks every reply and log line; here
// a success, its replay and a forged signature.
func TestOIDCDoorNeverLeaksToken(t *testing.T) {
	o, public := oidcDoor(t), ed25519Line(t)
	token := o.jwt("alice")
	forged := append(bytes.Clone(token[:len(token)-4]), "AAAA"...)
	for _, x := range [][]byte{token, token, forged} {
		o.answer(t, public, "oidc read card", x)
	}
	if !strings.Contains(o.log.String(), "acme replayed\n") || !strings.HasSuffix(o.log.String(), "acme signature\n") {
		t.Fatal(o.log.String())
	}
}

func TestPolicyShowIssuers(t *testing.T) {
	o := oidcDoor(t)
	o.h.Watchers = false                                           // OIDC alone opens the policy route
	o.answer(t, ed25519Line(t), "oidc write card", o.jwt("alice")) // not_holder, after acme's keys were read
	status, body := o.policy(t, operator, "policy_show")
	if bytes.Contains(body, []byte(`"x"`)) || bytes.Contains(body, []byte(`OKP`)) {
		t.Fatal("key material shown", string(body))
	}
	var s remoteproto.PolicySummary
	decoded(t, status, body, "policy_show", &s)
	r := o.p.Issuers[0].Rules
	want := `[{"name":"acme","issuer":"https://id.example","audience":"https://h.example","jwks":"inline (1 keys)","max_token_seconds":900,"rules":[` +
		`{"id":"` + r[0].ID + `","match":{"sub":"alice"},"grants":[{"mode":"read","scope":"label:board=a"},{"mode":"write","scope":"bench:` + o.record(t).Workspace.ID + `"}]},` +
		`{"id":"` + r[1].ID + `","match":{"sub":"bob"},"grants":[{"mode":"read","scope":"label:board=z"}]}],"status":{"last_fetched":"","keys":1,"last_error":""}},` +
		`{"name":"beta","issuer":"https://beta.example","audience":"https://h.example","jwks":"https://beta.example/jwks?v=1","max_token_seconds":300,"rules":[],"status":{"last_fetched":"","keys":0,"last_error":""}}]`
	if got, _ := json.Marshal(s.Issuers); string(got) != want || !s.OIDCEnabled || s.WatchersEnabled {
		t.Fatalf("issuers %s\nwant %s", got, want)
	}
}

// One principal past its live-token cap is refused unavailable, logged as
// rate, and the others are still served. A token matching no rule is told
// only forbidden, for this principal.
func TestOIDCDoorRate(t *testing.T) {
	o, public := oidcDoor(t), ed25519Line(t)
	for n := range remoteoidc.MaxPerPrincipal {
		body, _ := o.answer(t, public, "oidc read nosuch", o.jwt("carol"))
		refusal(t, body, "oidc_credential", "forbidden")
		if n == 0 && !bytes.Contains(body, []byte("no grant covers this workspace for this principal")) {
			t.Fatalf("forbidden message %s", body)
		}
	}
	o.log.Reset()
	body, exit := o.answer(t, public, "oidc read nosuch", o.jwt("carol"))
	refusal(t, body, "oidc_credential", "unavailable")
	if exit != 1 || !bytes.Contains(body, []byte("too often")) || !strings.HasSuffix(o.log.String(), " remote oidc refused: acme rate\n") {
		t.Fatalf("%s %q", body, o.log.String())
	}
	o.issued(t, public, "oidc read card", o.jwt("alice"))
}
