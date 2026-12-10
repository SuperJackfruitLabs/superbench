// Package gitident is who a remote session commits as: the four git identity
// variables a writer's SSH client may send, and the one rule for their values.
// A bench's checkout outlives its holders, so an identity in its config names
// whoever set it first; the session's environment names its own, and git
// prefers it.
package gitident

import (
	"strings"
	"unicode/utf8"
)

// MaxValue bounds one value, in bytes.
const MaxValue = 256

// Names are the environment names an Identity sets, in field order.
var Names = [4]string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"}

// Identity holds the four values, each optional.
type Identity struct {
	AuthorName     string `json:",omitempty"`
	AuthorEmail    string `json:",omitempty"`
	CommitterName  string `json:",omitempty"`
	CommitterEmail string `json:",omitempty"`
}

func (g *Identity) fields() [4]*string {
	return [4]*string{&g.AuthorName, &g.AuthorEmail, &g.CommitterName, &g.CommitterEmail}
}

// ValidValue is the rule for one value: one git ident field, at most MaxValue
// bytes of printable UTF-8 with no '<', '>' or surrounding space, which git
// would otherwise strip or rewrite into a name nobody chose.
func ValidValue(v string) bool {
	if v == "" || len(v) > MaxValue || !utf8.ValidString(v) || strings.TrimSpace(v) != v || strings.ContainsAny(v, "<>") {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return false
		}
	}
	return true
}

// Valid reports whether every value that is set follows ValidValue.
func (g Identity) Valid() bool {
	for _, v := range g.fields() {
		if *v != "" && !ValidValue(*v) {
			return false
		}
	}
	return true
}

// Set takes one name=value: only the four names, each once, with a valid value.
func (g *Identity) Set(name, value string) bool {
	for i, n := range Names {
		if n == name {
			field := g.fields()[i]
			if *field != "" || !ValidValue(value) {
				return false
			}
			*field = value
			return true
		}
	}
	return false
}

// Environment is the NAME=value entries for the values that are set.
func (g Identity) Environment() []string {
	var env []string
	for i, v := range g.fields() {
		if *v != "" {
			env = append(env, Names[i]+"="+*v)
		}
	}
	return env
}
