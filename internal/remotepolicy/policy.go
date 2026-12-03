// Package remotepolicy reads the root-owned remote policy file, which names the
// suite coordinators and the ceiling each may grant watching within. benchd reads
// it once at start, and only when remote_watchers is on.
package remotepolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"strconv"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

const (
	// FixedPath is the only remote policy document benchd reads.
	FixedPath = "/etc/superbench/remote-policy.json"
	Version   = "superbench.remote-policy.v1"
	MaxPolicy = 64 << 10

	maxCoordinators      = 16
	maxCeiling           = 32
	defaultMaxGrantHours = 24
	maxGrantHours        = 168
	maxUID               = 4294967294 // 2^32-1 is (uid_t)-1, never a real user
)

var ErrPolicy = errors.New("invalid remote policy file")

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Coordinator is one suite coordinator: the peer uid that acts as it on
// benchd's socket, the label selectors it may grant within, and the longest
// grant it may make.
type Coordinator struct {
	Name          string
	UID           uint32
	Ceiling       []benchlabels.Selector
	MaxGrantHours uint32
}

// Policy is the parsed file. A missing file is the zero Policy: no coordinators
// and no keys. Keys is nil unless the file has a "keys" array.
type Policy struct {
	Coordinators []Coordinator
	Keys         []Key
	Relays       []Relay
	Issuers      []Issuer
	Web          WebPolicy
}

// InCeiling is the only ceiling check in SuperBench. It reports whether labels
// set by the uid labelsBy fall within c's ceiling: c must have set them itself,
// and some selector must match on key and value (or key=* for any value).
// Admission passes a bench's labels; AddGrant passes them for a bench scope and
// map[string]string{k: v} with c.UID for a label:k=v scope.
func (c Coordinator) InCeiling(labels map[string]string, labelsBy uint32) bool {
	if labelsBy != c.UID || len(labels) == 0 {
		return false
	}
	for _, s := range c.Ceiling {
		if s.Match(labels) {
			return true
		}
	}
	return false
}

func (p Policy) ByUID(uid uint32) (Coordinator, bool) {
	for _, c := range p.Coordinators {
		if c.UID == uid {
			return c, true
		}
	}
	return Coordinator{}, false
}

func (p Policy) ByName(name string) (Coordinator, bool) {
	for _, c := range p.Coordinators {
		if c.Name == name {
			return c, true
		}
	}
	return Coordinator{}, false
}

// Load reads FixedPath.
func Load() (Policy, error) { return LoadFrom(FixedPath) }

// LoadFrom reads the policy at path with activation's fixed-file checks. A
// missing file is the empty Policy; any other failure refuses.
func LoadFrom(path string) (Policy, error) {
	raw, err := activation.ReadFixed(path, MaxPolicy)
	if errors.Is(err, fs.ErrNotExist) {
		return Policy{}, nil
	}
	if err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrPolicy, err)
	}
	return Parse(raw)
}

func refuse(why string) error { return fmt.Errorf("%w: %s", ErrPolicy, why) }

// Parse accepts {"version","coordinators"} and an optional "keys" array, each
// coordinator exactly {"name","uid","ceiling"} and an optional
// "max_grant_hours", each key exactly {"name","principal","public_key"} and an
// optional "grants". Unknown, duplicate, missing or mistyped fields, null and
// trailing data are refused, as is any other top-level key. An optional
// "issuers" array holds token issuers (see issuer and rule); it is parsed and
// validated whether or not remote_oidc is on.
func Parse(raw []byte) (Policy, error) {
	if len(raw) == 0 || len(raw) > MaxPolicy || !utf8.Valid(raw) {
		return Policy{}, refuse("size or encoding")
	}
	d := decoder{json.NewDecoder(bytes.NewReader(raw))}
	d.UseNumber()
	var p Policy
	seen, err := d.object(func(key string) error {
		switch key {
		case "version":
			if v, err := d.text(key); err != nil || v != Version {
				return refuse("version must be " + Version)
			}
			return nil
		case "coordinators":
			p.Coordinators = []Coordinator{}
			return d.array(key, func() error {
				if len(p.Coordinators) == maxCoordinators {
					return refuse("at most 16 coordinators")
				}
				c, err := d.coordinator()
				if err != nil {
					return err
				}
				if _, dup := p.ByUID(c.UID); dup {
					return refuse("duplicate coordinator uid " + strconv.FormatUint(uint64(c.UID), 10))
				}
				if _, dup := p.ByName(c.Name); dup {
					return refuse("duplicate coordinator name " + c.Name)
				}
				p.Coordinators = append(p.Coordinators, c)
				return nil
			})
		case "keys":
			p.Keys = []Key{}
			return d.array(key, func() error {
				if len(p.Keys) == MaxKeys {
					return refuse("at most 128 keys")
				}
				k, isRelay, err := d.listed()
				if err != nil {
					return err
				}
				if isRelay {
					return p.addRelay(k)
				}
				if _, dup := p.ByKeyName(k.Name); dup {
					return refuse("duplicate key name " + k.Name)
				}
				if _, dup := p.RelayByFingerprint(k.Fingerprint); dup {
					return refuse("duplicate key fingerprint " + k.Fingerprint)
				}
				if _, dup := p.ByFingerprint(k.Fingerprint); dup {
					return refuse("duplicate key fingerprint " + k.Fingerprint)
				}
				p.Keys = append(p.Keys, k)
				return nil
			})
		case "web":
			var err error
			p.Web, err = d.web()
			return err
		case "issuers":
			p.Issuers = []Issuer{}
			return d.array(key, func() error {
				if len(p.Issuers) == MaxIssuers {
					return refuse("at most 8 issuers")
				}
				i, err := d.issuer()
				if err != nil {
					return err
				}
				if _, dup := p.ByIssuerName(i.Name); dup {
					return refuse("duplicate issuer name " + i.Name)
				}
				if _, dup := p.ByIssuerURL(i.Issuer); dup {
					return refuse("duplicate issuer " + i.Issuer)
				}
				p.Issuers = append(p.Issuers, i)
				return nil
			})
		}
		return refuse("unknown key " + key)
	})
	if err != nil {
		return Policy{}, err
	}
	if _, err := d.Token(); err != io.EOF {
		return Policy{}, refuse("trailing data")
	}
	if !seen["version"] || !seen["coordinators"] {
		return Policy{}, refuse("version and coordinators are required")
	}
	return p, nil
}

type decoder struct{ *json.Decoder }

func (d decoder) coordinator() (Coordinator, error) {
	c := Coordinator{MaxGrantHours: defaultMaxGrantHours}
	seen, err := d.object(func(key string) error {
		switch key {
		case "name":
			name, err := d.text(key)
			if err != nil || !namePattern.MatchString(name) {
				return refuse("coordinator name must match " + namePattern.String())
			}
			c.Name = name
			return nil
		case "uid":
			uid, err := d.whole(key, 1, maxUID)
			c.UID = uint32(uid)
			return err
		case "max_grant_hours":
			hours, err := d.whole(key, 1, maxGrantHours)
			c.MaxGrantHours = uint32(hours)
			return err
		case "ceiling":
			c.Ceiling = []benchlabels.Selector{}
			if err := d.array(key, func() error {
				text, err := d.text(key)
				if err != nil || len(c.Ceiling) == maxCeiling {
					return refuse("ceiling must be 1 to 32 label selectors")
				}
				s, err := benchlabels.ParseSelector(text)
				if err != nil {
					return refuse("ceiling selector " + strconv.Quote(text) + " must be key=value or key=*")
				}
				c.Ceiling = append(c.Ceiling, s)
				return nil
			}); err != nil {
				return err
			}
			if len(c.Ceiling) == 0 {
				return refuse("ceiling must be 1 to 32 label selectors")
			}
			return nil
		}
		return refuse("unknown coordinator key " + key)
	})
	if err != nil {
		return Coordinator{}, err
	}
	if !seen["name"] || !seen["uid"] || !seen["ceiling"] {
		return Coordinator{}, refuse("a coordinator needs name, uid and ceiling")
	}
	return c, nil
}

// object reads one JSON object, handing each key to field, which must consume
// its value. It refuses duplicate keys and returns the keys seen.
func (d decoder) object(field func(key string) error) (map[string]bool, error) {
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, refuse("not a JSON object")
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, refuse("malformed key")
		}
		if seen[key] {
			return nil, refuse("duplicate key " + key)
		}
		seen[key] = true
		if err := field(key); err != nil {
			return nil, err
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, refuse("unterminated object")
	}
	return seen, nil
}

// array reads one JSON array, calling item once per element.
func (d decoder) array(key string, item func() error) error {
	if token, err := d.Token(); err != nil || token != json.Delim('[') {
		return refuse(key + " must be an array")
	}
	for d.More() {
		if err := item(); err != nil {
			return err
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim(']') {
		return refuse(key + ": unterminated array")
	}
	return nil
}

func (d decoder) text(key string) (string, error) {
	token, err := d.Token()
	text, ok := token.(string)
	if err != nil || !ok {
		return "", refuse(key + " must be a string")
	}
	return text, nil
}

// whole accepts only a plain decimal integer in [lo, hi]: ParseUint refuses a
// sign, fraction or exponent, and the decoder a leading zero.
func (d decoder) whole(key string, lo, hi uint64) (uint64, error) {
	token, err := d.Token()
	n, ok := token.(json.Number)
	if err != nil || !ok {
		return 0, refuse(key + " must be a whole number")
	}
	v, err := strconv.ParseUint(string(n), 10, 64)
	if err != nil || v < lo || v > hi {
		return 0, refuse(fmt.Sprintf("%s must be %d to %d", key, lo, hi))
	}
	return v, nil
}
