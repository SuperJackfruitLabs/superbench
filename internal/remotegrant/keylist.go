package remotegrant

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// KeyListCreator names a grant that comes from the operator key list's entry
// name. Such grants live in memory only; the policy file is their source.
func KeyListCreator(name string) string { return keyListPrefix + name }

// FromKeyList reports whether g came from the operator key list.
func (g Grant) FromKeyList() bool {
	name, ok := strings.CutPrefix(g.CreatedBy, keyListPrefix)
	return ok && name != ""
}

// ByOperator reports whether g was made by an operator uid on benchd's socket.
func ByOperator(g Grant) bool {
	uid, ok := strings.CutPrefix(g.CreatedBy, operatorPrefix)
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(uid, 10, 32)
	return err == nil && OperatorCreator(uint32(n)) == g.CreatedBy
}

// KeyListGrants makes one grant per grant of each listed key. The ID hashes the
// entry's name, key fingerprint, principal, mode and scope, so an unchanged
// entry keeps its IDs across reloads and any change gives new ones: a
// certificate issued under the old grant stops admitting. Grants never expire.
func KeyListGrants(p remotepolicy.Policy, now time.Time) []Grant {
	at := now.UTC().Truncate(time.Second)
	var out []Grant
	for _, k := range p.Keys {
		for _, kg := range k.Grants {
			scope := kg.Scope.String()
			sum := sha256.Sum256([]byte(strings.Join([]string{"superbench.keylist-grant.v1", k.Name, k.Fingerprint, k.Principal, kg.Mode, scope}, "\x00")))
			out = append(out, Grant{ID: hex.EncodeToString(sum[:16]), Principal: k.Principal, Scope: scope, Mode: kg.Mode, CreatedBy: KeyListCreator(k.Name), CreatedAt: at})
		}
	}
	return out
}
