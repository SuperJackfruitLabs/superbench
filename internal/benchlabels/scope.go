package benchlabels

import (
	"errors"
	"regexp"
	"strings"
)

// ErrScope is returned for every invalid grant scope.
var ErrScope = errors.New("invalid grant scope")

var benchIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Scope names what a grant reaches: exactly one of a bench ID, a label
// selector or the whole host. A label scope never carries the value wildcard.
// Host covers every bench in read mode and unlocks host totals; only an
// operator may create it (remotegrant.Covers, remotestate.AddGrant).
type Scope struct {
	BenchID string
	Label   Selector
	Host    bool
}

// ParseScope reads "bench:<32 hex>", "label:<k>=<v>" or "host".
func ParseScope(s string) (Scope, error) {
	if s == "host" {
		return Scope{Host: true}, nil
	}
	if id, ok := strings.CutPrefix(s, "bench:"); ok && benchIDPattern.MatchString(id) {
		return Scope{BenchID: id}, nil
	}
	if text, ok := strings.CutPrefix(s, "label:"); ok {
		if sel, err := ParseSelector(text); err == nil && sel.Value != "*" {
			return Scope{Label: sel}, nil
		}
	}
	return Scope{}, ErrScope
}

func (s Scope) String() string {
	if s.Host {
		return "host"
	}
	if s.BenchID != "" {
		return "bench:" + s.BenchID
	}
	return "label:" + s.Label.String()
}
