package remotepolicy

import (
	"regexp"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
)

const (
	// MaxKeys bounds the operator key list; MaxKeyGrants bounds one key's grants.
	MaxKeys, MaxKeyGrants = 128, 32

	modeRead, modeWrite = "read", "write"
)

// holderPattern is a private copy of protocolv2.HolderPattern (this package may
// not import protocolv2); TestHolderPatternParity pins it.
var holderPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,199}$`)

// ValidHolder reports whether s may hold a lease, and so whether a principal
// named s could ever write.
func ValidHolder(s string) bool { return holderPattern.MatchString(s) }

// KeyGrant is one thing a listed key may do: Mode "read" or "write" within Scope.
type KeyGrant struct {
	Mode  string
	Scope benchlabels.Scope
}

// Key is one operator-listed client key. PublicKey is "type base64" with no
// comment; Fingerprint is its SHA256 fingerprint.
type Key struct {
	Name, Principal, PublicKey, Fingerprint string
	Grants                                  []KeyGrant
}

func (p Policy) ByFingerprint(fp string) (Key, bool) {
	for _, k := range p.Keys {
		if k.Fingerprint == fp {
			return k, true
		}
	}
	return Key{}, false
}

func (p Policy) ByKeyName(name string) (Key, bool) {
	for _, k := range p.Keys {
		if k.Name == name {
			return k, true
		}
	}
	return Key{}, false
}

// listed reads one entry of "keys": exactly name, principal and public_key, and
// an optional grants array. An entry with a write grant needs a principal that
// is also a valid lease holder, since the lease is what lets it write.
func (d decoder) listed() (Key, bool, error) {
	var entry Key
	relay := false
	seen, err := d.object(func(field string) error {
		switch field {
		case "kind":
			if kind, err := d.text(field); err != nil || kind != kindRelay {
				return refuse(`key kind must be "relay" when given`)
			}
			relay = true
			return nil
		case "name":
			name, err := d.text(field)
			if err != nil || !namePattern.MatchString(name) {
				return refuse("key name must match " + namePattern.String())
			}
			entry.Name = name
			return nil
		case "principal":
			principal, err := d.text(field)
			if err != nil || !benchlabels.ValidPrincipal(principal) {
				return refuse("key principal must match " + benchlabels.PrincipalPattern)
			}
			entry.Principal = principal
			return nil
		case "public_key":
			line, err := d.text(field)
			if err != nil {
				return err
			}
			if entry.PublicKey, entry.Fingerprint, err = remoteca.ClientKey(line); err != nil {
				return refuse("public_key: " + err.Error())
			}
			return nil
		case "grants":
			entry.Grants = []KeyGrant{}
			return d.array(field, func() error {
				if len(entry.Grants) == MaxKeyGrants {
					return refuse("at most 32 grants per key")
				}
				g, err := d.grant()
				if err != nil {
					return err
				}
				if g.Scope.Host {
					return refuse("a key grant cannot name the host scope")
				}
				for _, have := range entry.Grants {
					if have == g {
						return refuse("duplicate grant " + g.Mode + " " + g.Scope.String())
					}
				}
				entry.Grants = append(entry.Grants, g)
				return nil
			})
		}
		return refuse("unknown key entry key " + field)
	})
	if err != nil {
		return Key{}, false, err
	}
	if relay {
		return entry, true, relayShape(entry, seen)
	}
	if !seen["name"] || !seen["principal"] || !seen["public_key"] {
		return Key{}, false, refuse("a key needs name, principal and public_key")
	}
	for _, g := range entry.Grants {
		if g.Mode == modeWrite && !holderPattern.MatchString(entry.Principal) {
			return Key{}, false, refuse("key " + entry.Name + " has a write grant, so its principal must be a valid lease holder")
		}
	}
	return entry, false, nil
}

func (d decoder) grant() (KeyGrant, error) {
	var g KeyGrant
	seen, err := d.object(func(field string) error {
		switch field {
		case "mode":
			mode, err := d.text(field)
			if err != nil || mode != modeRead && mode != modeWrite {
				return refuse("grant mode must be read or write")
			}
			g.Mode = mode
			return nil
		case "scope":
			text, err := d.text(field)
			if err != nil {
				return err
			}
			if g.Scope, err = benchlabels.ParseScope(text); err != nil {
				return refuse("grant scope must be bench:<32 hex> or label:<key>=<value>")
			}
			return nil
		}
		return refuse("unknown grant key " + field)
	})
	if err != nil {
		return KeyGrant{}, err
	}
	if !seen["mode"] || !seen["scope"] {
		return KeyGrant{}, refuse("a grant needs mode and scope")
	}
	return g, nil
}
