package webfront_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webfront"
)

const pin = "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"

func keyFile(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "relay_key")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// config returns a valid config text with the key path, after replacing
// each old with its new.
func config(key string, edits ...string) string {
	s := `{"workspace":"acme","public_url":"https://bench.example.com","listen":"127.0.0.1:8080",
"issuer":{"name":"main","issuer":"https://id.example.com","client_id":"client-1","authorization_endpoint":"https://id.example.com/authorize","token_endpoint":"https://id.example.com/token"},
"relay_key":"` + key + `",
"hosts":[{"name":"alpha","door":"100.64.0.1:2222","host_key":"` + pin + `"},{"name":"beta","door":"100.64.0.2:2222","host_key":"` + pin + `","issuer_name":"other"}]}`
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(s, edits[i]) {
			panic("edit target missing: " + edits[i])
		}
		s = strings.Replace(s, edits[i], edits[i+1], 1)
	}
	return s
}

func TestParseValid(t *testing.T) {
	c, err := webfront.Parse([]byte(config(keyFile(t), `"https://bench.example.com"`, `"https://bench.example.com:443"`)))
	if err != nil {
		t.Fatal(err)
	}
	if c.Workspace != "acme" || c.PublicURL != "https://bench.example.com" || c.Listen.String() != "127.0.0.1:8080" || c.Signer == nil {
		t.Fatalf("config: %+v", c)
	}
	if len(c.Hosts) != 2 || c.Hosts[0].IssuerName != "main" || c.Hosts[1].IssuerName != "other" || c.Hosts[0].Name != "alpha" || c.Hosts[1].Door != "100.64.0.2:2222" {
		t.Fatalf("hosts: %+v", c.Hosts)
	}
	if _, err := webfront.Parse([]byte(strings.Replace(config(keyFile(t)), `"127.0.0.1:8080"`, `"[::1]:8080"`, 1))); err != nil {
		t.Fatalf("ipv6 loopback: %v", err)
	}
}

func TestIssuerNameBoundary(t *testing.T) {
	key := keyFile(t)
	n32 := "a" + strings.Repeat("b", 31)
	if _, err := webfront.Parse([]byte(config(key, `"name":"main"`, `"name":"`+n32+`"`, `"other"`, `"`+n32+`"`))); err != nil {
		t.Fatalf("32-character issuer names: %v", err)
	}
}

// The issuer-name rule is the hosts' (remotepolicy's namePattern).
func TestIssuerNameParity(t *testing.T) {
	src, err := os.ReadFile("../remotepolicy/policy.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("namePattern = regexp.MustCompile\\(`([^`]+)`\\)").FindSubmatch(src)
	if m == nil || string(m[1]) != webfront.IssuerNamePattern {
		t.Fatalf("remotepolicy namePattern %q, webfront %q", m, webfront.IssuerNamePattern)
	}
}

func TestParseRefusals(t *testing.T) {
	key := keyFile(t)
	many := `"hosts":[`
	for i := 0; i < 65; i++ {
		if i > 0 {
			many += ","
		}
		many += `{"name":"h` + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `","door":"100.64.0.1:2222","host_key":"` + pin + `"}`
	}
	many += `]}`
	good := config(key)
	for _, tc := range []struct{ name, text, want string }{
		{"not json", `nope`, "workspace config: not a JSON object"},
		{"array", `[]`, "workspace config: not a JSON object"},
		{"unknown field", config(key, `"workspace":"acme"`, `"workspace":"acme","extra":1`), `unknown field "extra"`},
		{"unknown nested field", config(key, `"client_id":"client-1"`, `"client_id":"client-1","x":1`), `unknown field "x"`},
		{"duplicate key", config(key, `"workspace":"acme"`, `"workspace":"acme","workspace":"b"`), "workspace config: duplicate key workspace"},
		{"duplicate nested key", config(key, `"door":"100.64.0.1:2222"`, `"door":"100.64.0.1:2222","door":"100.64.0.3:2222"`), "workspace config: duplicate key door"},
		{"key case", config(key, `"workspace":"acme"`, `"Workspace":"acme"`), `workspace config: unknown field "Workspace"`},
		{"duplicate key case", config(key, `"workspace":"acme"`, `"workspace":"acme","Workspace":"b"`), `unknown field "Workspace"`},
		{"nested key case", config(key, `"door":"100.64.0.1:2222"`, `"Door":"100.64.0.1:2222"`), `unknown field "Door"`},
		{"key folded", config(key, `"hosts":[`, `"hoſts":[`), `unknown field "hoſts"`},
		{"null", config(key, `"client_id":"client-1"`, `"client_id":null`), "workspace config: null is not allowed"},
		{"trailing data", good + `{}`, "workspace config: trailing data after the JSON object"},
		{"workspace empty", config(key, `"workspace":"acme"`, `"workspace":""`), "workspace config: workspace must be 1 to 32 characters of a-z, 0-9 and '-', starting with a letter"},
		{"workspace upper", config(key, `"acme"`, `"Acme"`), "workspace must be 1 to 32"},
		{"workspace digit first", config(key, `"acme"`, `"1acme"`), "workspace must be 1 to 32"},
		{"workspace 33", config(key, `"acme"`, `"a`+strings.Repeat("b", 32)+`"`), "workspace must be 1 to 32"},
		{"public http", config(key, `"https://bench.example.com"`, `"http://bench.example.com"`), "workspace config: public_url must be https://<hostname>"},
		{"public ip", config(key, `"https://bench.example.com"`, `"https://10.0.0.1"`), "workspace config: public_url must be https://<hostname>"},
		{"public path", config(key, `"https://bench.example.com"`, `"https://bench.example.com/x"`), "public_url must be https://<hostname>"},
		{"listen public", config(key, `"127.0.0.1:8080"`, `"10.0.0.1:8080"`), "workspace config: listen must be a loopback ip:port with a nonzero port"},
		{"listen wildcard", config(key, `"127.0.0.1:8080"`, `"0.0.0.0:8080"`), "listen must be a loopback"},
		{"listen no port", config(key, `"127.0.0.1:8080"`, `"127.0.0.1"`), "listen must be a loopback"},
		{"listen port 0", config(key, `"127.0.0.1:8080"`, `"127.0.0.1:0"`), "listen must be a loopback"},
		{"listen name", config(key, `"127.0.0.1:8080"`, `"localhost:8080"`), "listen must be a loopback"},
		{"issuer missing", `{"workspace":"acme","public_url":"https://bench.example.com","listen":"127.0.0.1:8080","relay_key":"` + key + `","hosts":[]}`, "workspace config: issuer is required"},
		{"issuer name", config(key, `"name":"main"`, `"name":"Main"`), "workspace config: issuer.name must be 1 to 32 characters of a-z, 0-9 and '-', starting with a letter"},
		{"issuer name digit first", config(key, `"name":"main"`, `"name":"1main"`), "issuer.name must be 1 to 32"},
		{"issuer name 33", config(key, `"name":"main"`, `"name":"a`+strings.Repeat("b", 32)+`"`), "issuer.name must be 1 to 32"},
		{"issuer_name digit first", config(key, `"other"`, `"1other"`), "host beta: issuer_name must be 1 to 32"},
		{"issuer_name 33", config(key, `"other"`, `"a`+strings.Repeat("b", 32)+`"`), "host beta: issuer_name must be 1 to 32"},
		{"client id empty", config(key, `"client-1"`, `""`), "workspace config: issuer.client_id must be 1 to 256 printable characters"},
		{"issuer http", config(key, `"issuer":"https://id.example.com"`, `"issuer":"http://id.example.com"`), "workspace config: issuer.issuer must be an https URL without credentials or fragment"},
		{"authorization http", config(key, `"https://id.example.com/authorize"`, `"http://id.example.com/authorize"`), "workspace config: issuer.authorization_endpoint must be an https URL without credentials or fragment"},
		{"token userinfo", config(key, `"https://id.example.com/token"`, `"https://u:p@id.example.com/token"`), "workspace config: issuer.token_endpoint must be an https URL without credentials or fragment"},
		{"token fragment", config(key, `"https://id.example.com/token"`, `"https://id.example.com/token#x"`), "issuer.token_endpoint must be an https URL"},
		{"relay key missing field", config(key, `"relay_key":"`+key+`"`, `"relay_key":""`), "workspace config: relay_key is required"},
		{"relay key relative", config(key, `"relay_key":"`+key+`"`, `"relay_key":"key"`), "workspace config: relay_key must be an absolute, clean path"},
		{"no hosts", config(key, `"hosts":[`, `"hosts":[],"zz":[`), "unknown field"},
		{"hosts empty", `{"workspace":"acme","public_url":"https://bench.example.com","listen":"127.0.0.1:8080","issuer":{"name":"m","issuer":"https://i.example","client_id":"c","authorization_endpoint":"https://i.example/a","token_endpoint":"https://i.example/t"},"relay_key":"` + key + `","hosts":[]}`, "workspace config: hosts must list 1 to 64 hosts"},
		{"hosts 65", strings.Replace(good, good[strings.Index(good, `"hosts"`):], many, 1), "workspace config: hosts must list 1 to 64 hosts"},
		{"host name", config(key, `"alpha"`, `"Alpha"`), "workspace config: host name must be 1 to 40 characters of a-z, 0-9 and '-'"},
		{"host duplicate", config(key, `"beta"`, `"alpha"`), "workspace config: host alpha is listed twice"},
		{"door hostname", config(key, `"100.64.0.1:2222"`, `"host.example:2222"`), "workspace config: host alpha: door must be an ip:port with a nonzero port"},
		{"door no port", config(key, `"100.64.0.1:2222"`, `"100.64.0.1"`), "host alpha: door must be an ip:port"},
		{"pin sha1 form", config(key, pin, "SHA1:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"), "workspace config: host alpha: host_key must be a SHA256:<43 base64 characters> fingerprint"},
		{"pin short", config(key, pin, pin[:len(pin)-1]), "host alpha: host_key must be a SHA256:"},
		{"pin long", config(key, pin, pin+"A"), "host alpha: host_key must be a SHA256:"},
		{"pin padded", config(key, pin, pin[:len(pin)-1]+"="), "host alpha: host_key must be a SHA256:"},
		{"pin empty", config(key, `"host_key":"`+pin+`"`, `"host_key":""`), "host alpha: host_key must be a SHA256:"},
		{"pin newline", config(key, pin, pin+`\n`), "host alpha: host_key must be a SHA256:"},
		{"issuer name bad", config(key, `"other"`, `"Other!"`), "workspace config: host beta: issuer_name must be 1 to 32 characters of a-z, 0-9 and '-', starting with a letter"},
	} {
		_, err := webfront.Parse([]byte(tc.text))
		if err == nil || !strings.Contains(err.Error(), tc.want) || !errors.Is(err, webfront.ErrConfig) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

// An exact message, character for character, for one rule of each shape.
func TestExactMessages(t *testing.T) {
	key := keyFile(t)
	for _, tc := range []struct{ text, want string }{
		{config(key, `"https://bench.example.com"`, `"http://x"`), "workspace config: public_url must be https://<hostname>"},
		{config(key, pin, "SHA256:short"), "workspace config: host alpha: host_key must be a SHA256:<43 base64 characters> fingerprint"},
		{config(key, `"beta"`, `"alpha"`), "workspace config: host alpha is listed twice"},
	} {
		if _, err := webfront.Parse([]byte(tc.text)); err == nil || err.Error() != tc.want {
			t.Errorf("%v, want exactly %q", err, tc.want)
		}
	}
}

func TestRelayKeyRefusals(t *testing.T) {
	key := keyFile(t)
	if err := os.Chmod(key, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := webfront.Parse([]byte(config(key))); err == nil || err.Error() != "workspace config: relay_key must have mode 0600" {
		t.Fatalf("group-readable key: %v", err)
	}
	if err := os.WriteFile(key, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(key, 0o600); err != nil {
		t.Fatal(err)
	}
	err := func() error { _, err := webfront.Parse([]byte(config(key))); return err }()
	if err == nil || strings.Contains(err.Error(), "garbage") || !strings.Contains(err.Error(), "relay_key must be an unencrypted") {
		t.Fatalf("garbage key: %v", err)
	}
}

func writeConfig(t *testing.T, key string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "workspace.json")
	if err := os.WriteFile(p, []byte(config(key)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadFileChecks(t *testing.T) {
	key := keyFile(t)
	uid, gid := uint32(os.Getuid()), uint32(os.Getgid())
	good := writeConfig(t, key, 0o640)
	if c, err := webfront.LoadFile(good, uid, gid); err != nil || c.Workspace != "acme" {
		t.Fatalf("good file: %+v, %v", c, err)
	}
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		path     string
		uid, gid uint32
		want     string
	}{
		{"mode 0600", writeConfig(t, key, 0o600), uid, gid, "must have mode 0640"},
		{"mode 0644", writeConfig(t, key, 0o644), uid, gid, "must have mode 0640"},
		{"mode 0660", writeConfig(t, key, 0o660), uid, gid, "must have mode 0640"},
		{"mode 0641", writeConfig(t, key, 0o641), uid, gid, "must have mode 0640"},
		{"wrong owner", good, uid + 1, gid, "must be owned by root"},
		{"wrong group", good, uid, gid + 1, "must belong to group superbench-web"},
		{"symlink", link, uid, gid, "cannot be opened"},
		{"directory", t.TempDir(), uid, gid, "must be a regular file"},
	} {
		_, err := webfront.LoadFile(tc.path, tc.uid, tc.gid)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !errors.Is(err, webfront.ErrConfig) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if _, err := webfront.LoadFile(filepath.Join(t.TempDir(), "none.json"), uid, gid); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file: %v, want fs.ErrNotExist (standalone)", err)
	}
}
