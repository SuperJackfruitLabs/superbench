package remotestate

import "forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"

// policy is the remote policy as of now: a reload shows at the next call.
func (m Manager) policy() remotepolicy.Policy { return m.Policy.Load() }

// Lookup names the key caller whose listed public key has this fingerprint.
// With the remote_keys switch off nobody is listed.
func (m Manager) Lookup(fingerprint string) (Caller, bool) {
	if !m.Keys {
		return Caller{}, false
	}
	k, ok := m.policy().ByFingerprint(fingerprint)
	if !ok {
		return Caller{}, false
	}
	return Caller{Key: k.Name, Principal: k.Principal}, true
}
