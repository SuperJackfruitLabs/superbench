// Package benchlabels is the one definition of workspace labels, label
// selectors and principal names. It has no authority and no dependencies.
package benchlabels

import (
	"errors"
	"flag"
	"regexp"
	"strings"
)

// MaxLabels bounds the labels one workspace may carry.
const MaxLabels = 8

// PrincipalPattern is the syntax of a grant principal.
const PrincipalPattern = `^[A-Za-z0-9][A-Za-z0-9._@:+-]{0,127}$`

// ErrLabel is returned for every invalid label, selector or flag.
var ErrLabel = errors.New("invalid workspace label")

var (
	keyPattern       = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)
	valuePattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	principalPattern = regexp.MustCompile(PrincipalPattern)
)

// Validate accepts a nil map or one with 1 to MaxLabels valid entries.
func Validate(m map[string]string) error {
	if m == nil {
		return nil
	}
	if len(m) == 0 || len(m) > MaxLabels {
		return ErrLabel
	}
	for k, v := range m {
		if !keyPattern.MatchString(k) || !valuePattern.MatchString(v) {
			return ErrLabel
		}
	}
	return nil
}

// ValidPrincipal is the only principal check in SuperBench.
func ValidPrincipal(p string) bool { return principalPattern.MatchString(p) }

// Selector picks workspaces by one label. Value "*" matches any value of Key.
type Selector struct{ Key, Value string }

// ParseSelector reads "k=v" or "k=*".
func ParseSelector(s string) (Selector, error) {
	k, v, ok := strings.Cut(s, "=")
	if !ok || !keyPattern.MatchString(k) || v != "*" && !valuePattern.MatchString(v) {
		return Selector{}, ErrLabel
	}
	return Selector{k, v}, nil
}

func (s Selector) String() string { return s.Key + "=" + s.Value }

// Match reports whether labels carry the selected key and value.
func (s Selector) Match(labels map[string]string) bool {
	v, ok := labels[s.Key]
	return ok && (s.Value == "*" || v == s.Value)
}

// Flag collects repeated --label k=v flags and refuses a repeated key.
type Flag map[string]string

func (f Flag) String() string { return "" }

// Set implements flag.Value.
func (f Flag) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	if !ok || !keyPattern.MatchString(k) || !valuePattern.MatchString(v) {
		return ErrLabel
	}
	if _, dup := f[k]; dup {
		return ErrLabel
	}
	f[k] = v
	return nil
}

// Register adds the repeatable --label flag to f.
func Register(f *flag.FlagSet) Flag {
	l := Flag{}
	f.Var(l, "label", "k=v label set at creation (create, recover); repeatable")
	return l
}

// Into sets the request's labels field when any --label was given.
func (f Flag) Into(fields map[string]any) {
	if len(f) > 0 {
		fields["labels"] = map[string]string(f)
	}
}
