// Package payloadfill is the payload helper's shared-store leaf: the cache
// account and the store's fixed layout as root sees them, and the fetch the
// helper runs after it has dropped to the cache account for good. Only the
// fixed helper (payloadexec) imports it.
package payloadfill

import (
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
	"strconv"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
)

// ErrStore is a missing or unusable shared package store or cache account.
// It is never fatal to a payload: the payload keeps its own caches.
var ErrStore = errors.New("the shared package store is not available")

// Account is the store's account as the host's account files name it.
type Account struct{ UID, GID uint32 }

var noLogin = map[string]bool{"/usr/sbin/nologin": true, "/sbin/nologin": true, "/bin/false": true, "/usr/bin/false": true}

// ParseAccount finds payloadstore.Account in passwd and group contents.
// It must be a no-login system account with its own group, shared with no
// other account, and distinct from root, the daemon and the payload account.
func ParseAccount(p payloadpolicy.Policy, passwd, group []byte) (Account, error) {
	var found []Account
	users := map[uint32]int{}
	primary := map[uint32]int{}
	for _, line := range strings.Split(string(passwd), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) != 7 {
			continue
		}
		uid, uerr := strconv.ParseUint(fields[2], 10, 32)
		gid, gerr := strconv.ParseUint(fields[3], 10, 32)
		if uerr != nil || gerr != nil {
			if fields[0] == payloadstore.Account {
				return Account{}, ErrStore
			}
			continue
		}
		users[uint32(uid)]++
		primary[uint32(gid)]++
		if fields[0] == payloadstore.Account {
			if !noLogin[fields[6]] {
				return Account{}, ErrStore
			}
			found = append(found, Account{UID: uint32(uid), GID: uint32(gid)})
		}
	}
	if len(found) != 1 {
		return Account{}, ErrStore
	}
	a := found[0]
	reserved := []uint32{0, p.DaemonUID, p.PayloadUID, p.DaemonGID, p.PayloadGID}
	for _, id := range reserved {
		if a.UID == id || a.GID == id {
			return Account{}, ErrStore
		}
	}
	if users[a.UID] != 1 || primary[a.GID] != 1 {
		return Account{}, ErrStore
	}
	groups := 0
	for _, line := range strings.Split(string(group), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) != 4 {
			continue
		}
		gid, err := strconv.ParseUint(fields[2], 10, 32)
		if err != nil {
			continue
		}
		if fields[0] == payloadstore.Account || uint32(gid) == a.GID {
			if fields[0] != payloadstore.Account || uint32(gid) != a.GID || fields[3] != "" {
				return Account{}, ErrStore
			}
			groups++
		}
	}
	if groups != 1 {
		return Account{}, ErrStore
	}
	return a, nil
}
