// Package webfront is bench-web's workspace mode: a front that signs viewers
// in once and shows the benches of many hosts. This file reads its fixed
// config, /etc/superbench-web/workspace.json.
package webfront

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
)

// FixedPath is the config file whose presence selects workspace mode.
const FixedPath = "/etc/superbench-web/workspace.json"

// IssuerNamePattern is remotepolicy's namePattern.
const IssuerNamePattern = `^[a-z][a-z0-9-]{0,31}$`

// Group is the group that may read FixedPath.
const Group = "superbench-web"

// maxConfig bounds the file read; 64 hosts fit well within it.
const maxConfig = 64 << 10

// ErrConfig is every refusal of the config file; messages never carry key
// material.
var ErrConfig = errors.New("workspace config")

var (
	workspaceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	// issuerName is remotepolicy's namePattern, the hosts' rule for issuer
	// names (a parity test holds the two equal).
	issuerName = regexp.MustCompile(IssuerNamePattern)
	hostName   = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	hostKeyPin = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
)

// Issuer is the one OpenID provider the front signs viewers in with.
type Issuer struct {
	Name, Issuer, ClientID, AuthorizationEndpoint, TokenEndpoint string
}

// Host is one host of the workspace: its door and pinned key, and the name
// the host knows the front's issuer by.
type Host struct {
	webdoor.Host
	IssuerName string
}

// Config is a validated workspace config.
type Config struct {
	Workspace string
	PublicURL string
	Listen    netip.AddrPort
	Issuer    Issuer
	RelayKey  string
	Signer    webdoor.Signer
	Hosts     []Host
}

type rawConfig struct {
	Workspace string     `json:"workspace"`
	PublicURL string     `json:"public_url"`
	Listen    string     `json:"listen"`
	Issuer    *rawIssuer `json:"issuer"`
	RelayKey  string     `json:"relay_key"`
	Hosts     []rawHost  `json:"hosts"`
}

type rawIssuer struct {
	Name                  string `json:"name"`
	Issuer                string `json:"issuer"`
	ClientID              string `json:"client_id"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
}

type rawHost struct {
	Name       string `json:"name"`
	Door       string `json:"door"`
	HostKey    string `json:"host_key"`
	IssuerName string `json:"issuer_name"`
}

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrConfig, fmt.Sprintf(format, args...))
}

// Load reads FixedPath. A missing file is fs.ErrNotExist (standalone mode);
// any other problem is an ErrConfig refusal.
func Load() (Config, error) {
	g, err := user.LookupGroup(Group)
	if err != nil {
		if _, statErr := os.Lstat(FixedPath); errors.Is(statErr, fs.ErrNotExist) {
			return Config{}, fs.ErrNotExist
		}
		return Config{}, refuse("group %s: %v", Group, err)
	}
	var gid uint32
	if _, err := fmt.Sscanf(g.Gid, "%d", &gid); err != nil {
		return Config{}, refuse("group %s has no numeric id", Group)
	}
	return LoadFile(FixedPath, 0, gid)
}

// LoadFile reads the config at path, which must be a regular file owned by
// uid and gid with mode exactly 0640 (never a symlink), then validates it.
func LoadFile(path string, uid, gid uint32) (Config, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		return Config{}, fs.ErrNotExist
	}
	if err != nil {
		return Config{}, refuse("%s cannot be opened: %v", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Config{}, refuse("%s cannot be read: %v", path, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.Mode().IsRegular():
		return Config{}, refuse("%s must be a regular file", path)
	case !ok || st.Uid != uid:
		return Config{}, refuse("%s must be owned by root", path)
	case !ok || st.Gid != gid:
		return Config{}, refuse("%s must belong to group %s", path, Group)
	case fi.Mode().Perm() != 0o640 || fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0:
		return Config{}, refuse("%s must have mode 0640", path)
	case fi.Size() < 1 || fi.Size() > maxConfig:
		return Config{}, refuse("%s must be 1 to %d bytes", path, maxConfig)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err != nil || len(raw) > maxConfig {
		return Config{}, refuse("%s cannot be read", path)
	}
	return Parse(raw)
}

// Parse validates the JSON text of a config, loading the relay key it names.
func Parse(raw []byte) (Config, error) {
	var r rawConfig
	if err := strictDecode(raw, &r); err != nil {
		return Config{}, err
	}
	var c Config
	if !workspaceName.MatchString(r.Workspace) {
		return c, refuse("workspace must be 1 to 32 characters of a-z, 0-9 and '-', starting with a letter")
	}
	c.Workspace = r.Workspace
	publicURL, ok := activation.ValidPublicURL(r.PublicURL)
	if !ok {
		return c, refuse("public_url must be https://<hostname>")
	}
	c.PublicURL = publicURL
	listen, err := netip.ParseAddrPort(r.Listen)
	if err != nil || listen.Port() == 0 || listen.Addr().Zone() != "" || !listen.Addr().IsLoopback() {
		return c, refuse("listen must be a loopback ip:port with a nonzero port")
	}
	c.Listen = listen
	if c.Issuer, err = issuer(r.Issuer); err != nil {
		return c, err
	}
	if c.RelayKey = r.RelayKey; r.RelayKey == "" {
		return c, refuse("relay_key is required")
	}
	if c.Hosts, err = hosts(r.Hosts, c.Issuer.Name); err != nil {
		return c, err
	}
	if c.Signer, err = webdoor.LoadSigner(c.RelayKey); err != nil {
		return c, refuse("relay_key %v", err)
	}
	return c, nil
}

func issuer(r *rawIssuer) (Issuer, error) {
	if r == nil {
		return Issuer{}, refuse("issuer is required")
	}
	if !issuerName.MatchString(r.Name) {
		return Issuer{}, refuse("issuer.name must be 1 to 32 characters of a-z, 0-9 and '-', starting with a letter")
	}
	if r.ClientID == "" || len(r.ClientID) > 256 || !printable(r.ClientID) {
		return Issuer{}, refuse("issuer.client_id must be 1 to 256 printable characters")
	}
	for _, f := range []struct{ name, value string }{
		{"issuer.issuer", r.Issuer},
		{"issuer.authorization_endpoint", r.AuthorizationEndpoint},
		{"issuer.token_endpoint", r.TokenEndpoint},
	} {
		if !httpsURL(f.value) {
			return Issuer{}, refuse("%s must be an https URL without credentials or fragment", f.name)
		}
	}
	return Issuer{r.Name, r.Issuer, r.ClientID, r.AuthorizationEndpoint, r.TokenEndpoint}, nil
}

func hosts(in []rawHost, defaultIssuer string) ([]Host, error) {
	if len(in) < 1 || len(in) > 64 {
		return nil, refuse("hosts must list 1 to 64 hosts")
	}
	seen := map[string]bool{}
	out := make([]Host, 0, len(in))
	for _, h := range in {
		if !hostName.MatchString(h.Name) {
			return nil, refuse("host name must be 1 to 40 characters of a-z, 0-9 and '-'")
		}
		if seen[h.Name] {
			return nil, refuse("host %s is listed twice", h.Name)
		}
		seen[h.Name] = true
		if a, err := netip.ParseAddrPort(h.Door); err != nil || a.Port() == 0 || a.Addr().Zone() != "" {
			return nil, refuse("host %s: door must be an ip:port with a nonzero port", h.Name)
		}
		if !hostKeyPin.MatchString(h.HostKey) {
			return nil, refuse("host %s: host_key must be a SHA256:<43 base64 characters> fingerprint", h.Name)
		}
		name := h.IssuerName
		if name == "" {
			name = defaultIssuer
		} else if !issuerName.MatchString(name) {
			return nil, refuse("host %s: issuer_name must be 1 to 32 characters of a-z, 0-9 and '-', starting with a letter", h.Name)
		}
		out = append(out, Host{webdoor.Host{Name: h.Name, Door: h.Door, HostKey: h.HostKey}, name})
	}
	return out, nil
}

func httpsURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && s != "" && len(s) <= 2048 && printable(s) && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == "" && u.Opaque == ""
}

func printable(s string) bool {
	for _, r := range s {
		if r < 0x21 || r == 0x7f {
			return false
		}
	}
	return utf8.ValidString(s)
}

// fieldNames are the config's keys exactly as documented: encoding/json
// matches a key to a field ignoring case, so "Workspace" or a duplicate
// differing only in case would pass its own checks.
var fieldNames = func() map[string]bool {
	names := map[string]bool{}
	for _, v := range []any{rawConfig{}, rawIssuer{}, rawHost{}} {
		t := reflect.TypeOf(v)
		for i := range t.NumField() {
			names[strings.Split(t.Field(i).Tag.Get("json"), ",")[0]] = true
		}
	}
	return names
}()

// strictDecode reads one JSON object into v: unknown fields, keys not
// spelled exactly as documented, duplicate keys (at any depth), null and
// trailing data are refused.
func strictDecode(raw []byte, v any) error {
	if !utf8.Valid(raw) {
		return refuse("not valid UTF-8")
	}
	if err := noDuplicates(raw); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return refuse("%v", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return refuse("trailing data after the JSON object")
	}
	return nil
}

func noDuplicates(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return refuse("not a JSON object")
	}
	if err := walk(d, '}'); err != nil {
		return err
	}
	return nil
}

// walk consumes one object or array body up to its closing delimiter.
func walk(d *json.Decoder, end json.Delim) error {
	seen := map[string]bool{}
	for d.More() {
		if end == '}' {
			t, err := d.Token()
			key, ok := t.(string)
			if err != nil || !ok {
				return refuse("malformed key")
			}
			if !fieldNames[key] {
				return refuse("unknown field %q", key)
			}
			if seen[key] {
				return refuse("duplicate key %s", key)
			}
			seen[key] = true
		}
		t, err := d.Token()
		if err != nil {
			return refuse("malformed JSON: %v", err)
		}
		switch t {
		case json.Delim('{'):
			err = walk(d, '}')
		case json.Delim('['):
			err = walk(d, ']')
		case nil:
			err = refuse("null is not allowed")
		}
		if err != nil {
			return err
		}
	}
	if _, err := d.Token(); err != nil {
		return refuse("malformed JSON: %v", err)
	}
	return nil
}
