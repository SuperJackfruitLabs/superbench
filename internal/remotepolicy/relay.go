package remotepolicy

import "strings"

const (
	kindRelay = "relay"

	// MaxRelays bounds the relay entries of the key list.
	MaxRelays = 32
)

// Relay is one workspace front's key: it opens long-lived connections that
// carry only the web subsystem. It names no principal and holds no grant.
// PublicKey is "ssh-ed25519 base64"; Fingerprint its SHA256 fingerprint.
type Relay struct {
	Name, PublicKey, Fingerprint string
}

// RelayByFingerprint finds the relay entry whose key has fingerprint fp.
func (p Policy) RelayByFingerprint(fp string) (Relay, bool) {
	for _, r := range p.Relays {
		if r.Fingerprint == fp {
			return r, true
		}
	}
	return Relay{}, false
}

// relayShape checks a "kind":"relay" entry read by listed: name and public_key
// only, an ed25519 key, and no principal or grants.
func relayShape(e Key, seen map[string]bool) error {
	if seen["principal"] || seen["grants"] {
		return refuse("a relay key takes no principal and no grants")
	}
	if !seen["name"] || !seen["public_key"] {
		return refuse("a relay key needs name and public_key")
	}
	if !strings.HasPrefix(e.PublicKey, "ssh-ed25519 ") {
		return refuse("a relay key must be ssh-ed25519")
	}
	return nil
}

// addRelay appends the relay entry k, refusing a repeated name or a key already
// listed, as a relay or as an operator key.
func (p *Policy) addRelay(k Key) error {
	if len(p.Relays) == MaxRelays {
		return refuse("at most 32 relay keys")
	}
	for _, r := range p.Relays {
		if r.Name == k.Name {
			return refuse("duplicate relay name " + k.Name)
		}
	}
	if _, dup := p.RelayByFingerprint(k.Fingerprint); dup {
		return refuse("duplicate key fingerprint " + k.Fingerprint)
	}
	if _, dup := p.ByFingerprint(k.Fingerprint); dup {
		return refuse("duplicate key fingerprint " + k.Fingerprint)
	}
	p.Relays = append(p.Relays, Relay{Name: k.Name, PublicKey: k.PublicKey, Fingerprint: k.Fingerprint})
	return nil
}
