//go:build linux && serviceidentityfixture

package remoteaccessit

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
)

// OIDC is whether the door takes tokens: issuers in the live policy.
func (k *keyDaemon) OIDC() bool { return k.Manager.OIDC && len(k.Policy.Load().Issuers) > 0 }

// AnswerOIDC verifies the token with remoteoidc's verifier, caches the
// grants of cmd's mode its rules earn until a certificate issued now ends,
// and issues as Answer does. A refusal logs only its class.
func (k *keyDaemon) AnswerOIDC(ctx context.Context, publicKey string, cmd remoteproto.DoorCommand, token []byte) ([]byte, uint32) {
	if !k.OIDC() || k.verifier == nil {
		return nil, 1
	}
	id, err := k.verifier.Verify(ctx, k.Policy.Load(), bytes.TrimSpace(token))
	if err != nil {
		fmt.Fprintf(os.Stderr, "oidc refused: %v\n", err)
		return nil, 1
	}
	now, validity := time.Now(), remoteca.WatcherValidity
	if cmd.Mode == remotegrant.ModeWrite {
		validity = remoteca.WriterValidity
	}
	for _, g := range id.Grants {
		if g.Mode == cmd.Mode {
			k.Grants.PutIssuer(remotegrant.IssuerGrant(g.CreatedBy, id.Principal, g.Mode, g.Scope, now.Add(validity)), now)
		}
	}
	return k.issue(publicKey, cmd.Mode)
}

// issuer signs tokens with an Ed25519 key its inline key set publishes.
type issuer struct {
	priv ed25519.PrivateKey
	n    int
}

var b64 = base64.RawURLEncoding.EncodeToString

// policy trusts the issuer, with no listed key: carol reads and writes benchID.
func (i *issuer) policy(_, benchID string) []byte {
	grant := func(mode string) string { return `{"mode":"` + mode + `","scope":"bench:` + benchID + `"}` }
	x := b64(i.priv.Public().(ed25519.PublicKey))
	return []byte(`{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[{"name":"acme","issuer":"https://id.example","audience":"https://h.example",` +
		`"jwks":{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + x + `","kid":"k1"}]},"rules":[{"match":{"sub":"carol"},"grants":[` + grant("read") + `,` + grant("write") + `]}]}]}`)
}

// token is a fresh token for carol, valid five minutes, and a newline.
func (i *issuer) token() string {
	i.n++
	now := time.Now().Unix()
	claims, _ := json.Marshal(map[string]any{"iss": "https://id.example", "aud": "https://h.example", "sub": "carol", "iat": now, "exp": now + 300, "jti": strconv.Itoa(i.n)})
	input := b64([]byte(`{"alg":"EdDSA","kid":"k1"}`)) + "." + b64(claims)
	return input + "." + b64(ed25519.Sign(i.priv, []byte(input))) + "\n"
}

// The client key is in no list: a token on stdin, through the real door and
// verifier, certifies it; its writer and watcher run as installed; the door
// launches nothing for it; removing the rule fences its watcher.
func TestInstalledOIDCSessions(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	i := &issuer{priv: priv}
	f := installedWatcher(t, i.policy)
	token := i.token()
	f.askDoor(token, "oidc write "+fixtureKey)
	out, code := f.ssh(`echo "UID=$(id -u)"; touch oidc-wrote && echo WROTE`)
	if _, err := os.Lstat(filepath.Join(f.bench, "oidc-wrote")); code != 0 || err != nil || !strings.Contains(out, "UID="+strconv.Itoa(int(f.p.PayloadUID))+"\n") || !strings.Contains(out, "WROTE\n") {
		t.Fatalf("OIDC writer (exit %d, file %v):\n%s\ndaemon: %s", code, err, out, f.daemonErr.String())
	}
	t.Log("OIDC_WRITER_RUNS_AS_PAYLOAD")

	// door is ssh's arguments for command at the door, after extra options.
	door := func(command string, extra ...string) []string {
		args := append(append(f.options(), extra...), "-p", f.port, remotessh.CredentialUser+"@"+f.host)
		if command != "" {
			args = append(args, command)
		}
		return args
	}
	if out, code := f.run(token, "ssh", door("oidc write "+fixtureKey)...); code == 0 || strings.Contains(out, "-cert-v01@openssh.com ") {
		t.Fatalf("a token used twice (exit %d): %s", code, out)
	}
	t.Log("OIDC_TOKEN_SINGLE_USE")

	f.askDoor(i.token(), "oidc read "+fixtureKey)
	if out, _ := f.ssh("touch x"); !strings.Contains(out, "Read-only file system") {
		t.Fatalf("OIDC watcher touch:\n%s", out)
	}
	t.Log("OIDC_WATCHER_WRITES_EROFS")

	time.Sleep(time.Second) // the sessions above have been reaped
	children, rows := f.children(), f.command("audit").Sessions
	for _, args := range [][]string{door("read " + fixtureKey), door("", "-t"), door("sftp", "-s")} {
		out, code := f.run(i.token(), "ssh", args...)
		if code == 0 || f.children() != children || f.command("audit").Sessions != rows {
			t.Fatalf("unlisted key %v (exit %d): %s\nchildren %q -> %q", args[len(args)-2:], code, out, children, f.children())
		}
	}
	t.Log("OIDC_UNLISTED_KEY_NEVER_LAUNCHES")

	f.reloadFencesWatcher()
	if out, code := f.run(i.token(), "ssh", door("oidc read "+fixtureKey)...); code == 0 || !strings.Contains(out, "Permission denied") {
		t.Fatalf("the door after the issuer went (exit %d): %s", code, out)
	}
	t.Log("OIDC_RULE_REMOVAL_FENCES_WATCHER")
}
