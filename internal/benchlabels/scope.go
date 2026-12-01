package benchlabels

import (
	"errors"
	"regexp"
	"strings"
)

// ErrScope is returned for every invalid grant scope.
var ErrScope = errors.New("invalid grant scope")

var benchIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Scope names what a grant reaches: exactly one of a bench ID or a label
// selector. A label scope never carries the value wildcard.
type Scope struct {
	BenchID string
	Label   Selector
}

// ParseScope reads "bench:<32 hex>" or "label:<k>=<v>".
func ParseScope(s string) (Scope, error) {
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
	if s.BenchID != "" {
		return "bench:" + s.BenchID
	}
	return "label:" + s.Label.String()
}
