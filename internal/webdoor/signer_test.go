package webdoor_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
)

func writeKey(t *testing.T, mode os.FileMode) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, pem.EncodeToMemory(block), mode)
}

func writeFile(t *testing.T, data []byte, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "relay_key")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadSignerRefusals(t *testing.T) {
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalECPrivateKey(ecKey)
	ec := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	good := writeKey(t, 0o600)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path, want string }{
		{"relative", "relay_key", "must be an absolute, clean path"},
		{"unclean", filepath.Dir(good) + "/../x", "must be an absolute, clean path"},
		{"missing", filepath.Join(t.TempDir(), "none"), "cannot be opened"},
		{"symlink", link, "cannot be opened"},
		{"directory", t.TempDir(), "must be a regular file"},
		{"group readable", writeKey(t, 0o640), "must have mode 0600"},
		{"world readable", writeKey(t, 0o604), "must have mode 0600"},
		{"read only", writeKey(t, 0o400), "must have mode 0600"},
		{"not a key", writeFile(t, []byte("not a key"), 0o600), "must be an unencrypted"},
		{"wrong type", writeFile(t, ec, 0o600), "must be an ed25519 key"},
		{"empty", writeFile(t, nil, 0o600), "unusable size"},
	} {
		_, err := webdoor.LoadSigner(tc.path)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if _, err := webdoor.LoadSigner(good); err != nil {
		t.Fatalf("good key: %v", err)
	}
	if _, err := webdoor.LoadSignerAs(good, os.Getuid()+1); err == nil || !strings.Contains(err.Error(), "must be owned by the user running bench-web") {
		t.Fatalf("foreign owner: %v", err)
	}
}
