// Package remotegrant is the watch grant store and its one check. A grant lets
// a principal reach a bench, named by ID or by label, in one mode. Every issuer
// (the socket in M3, the key list and OIDC later) feeds the same rows, and
// Grant.Covers is the only place a grant is matched against a bench.
package remotegrant

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

const (
	ModeRead  = "read"
	ModeWrite = "write"

	operatorPrefix    = "operator:"
	coordinatorPrefix = "coordinator:"
	keyListPrefix     = "keylist:"
	issuerPrefix      = "issuer:"
)

var (
	ErrGrant    = errors.New("invalid remote grant")
	ErrNotFound = errors.New("remote grant not found")
)

// Scope names what a grant reaches: exactly one of a bench ID, a label
// selector or the whole host (benchlabels owns the syntax, the key list shares
// it). The host scope is read only and operator-made (see Grant.Covers).
type Scope = benchlabels.Scope

// ParseScope reads "bench:<32 hex>", "label:<k>=<v>" or "host"; it refuses with ErrGrant.
func ParseScope(s string) (Scope, error) {
	scope, err := benchlabels.ParseScope(s)
	if err != nil {
		return Scope{}, ErrGrant
	}
	return scope, nil
}

// OperatorCreator names a grant made by an operator uid on benchd's socket.
func OperatorCreator(uid uint32) string {
	return operatorPrefix + strconv.FormatUint(uint64(uid), 10)
}

// CoordinatorCreator names a grant made by a remote policy coordinator.
func CoordinatorCreator(name string) string { return coordinatorPrefix + name }

// validCreator accepts "operator:<uid>" in canonical decimal or
// "coordinator:<name>".
func validCreator(s string) bool {
	if strings.HasPrefix(s, operatorPrefix) {
		return ByOperator(Grant{CreatedBy: s})
	}
	name, ok := strings.CutPrefix(s, coordinatorPrefix)
	return ok && name != ""
}

// Grant is one row of remote_grants. Times are whole seconds in UTC; a zero
// ExpiresAt never expires and a zero RemovedAt is not removed.
type Grant struct {
	ID, Principal, Scope, Mode, CreatedBy string
	CreatedAt, ExpiresAt, RemovedAt       time.Time
}

// Bench is what Covers needs to know of a workspace: its ID, its labels and
// the uid that set them.
type Bench struct {
	ID       string
	Labels   map[string]string
	LabelsBy uint32
}

// Active reports whether g is neither removed nor expired at now.
func (g Grant) Active(now time.Time) bool {
	return g.RemovedAt.IsZero() && (g.ExpiresAt.IsZero() || now.Before(g.ExpiresAt))
}

// Covers is the one grant check: g lets principal reach b in mode at now. A
// coordinator's grant also needs that coordinator still in the policy and b
// within its ceiling, which includes b's labels having been set by its uid. An
// operator's, key list's or issuer's label grant covers any bench carrying the
// label. An operator's host grant covers any bench in read mode, never write.
func (g Grant) Covers(b Bench, principal, mode string, now time.Time, p remotepolicy.Policy) bool {
	if !g.Active(now) || g.Mode != mode || g.Principal != principal || principal == "" {
		return false
	}
	scope, err := ParseScope(g.Scope)
	if err != nil {
		return false
	}
	if scope.Host {
		// The host scope covers every bench, read only, and only as an
		// operator made it: no coordinator, key list or issuer reaches it.
		return mode == ModeRead && ByOperator(g)
	}
	if scope.BenchID != "" {
		if b.ID != scope.BenchID {
			return false
		}
	} else if !scope.Label.Match(b.Labels) {
		return false
	}
	if name, ok := strings.CutPrefix(g.CreatedBy, coordinatorPrefix); ok {
		c, ok := p.ByName(name)
		return ok && c.InCeiling(b.Labels, b.LabelsBy)
	}
	return validCreator(g.CreatedBy) || g.FromKeyList() || g.FromIssuer()
}
