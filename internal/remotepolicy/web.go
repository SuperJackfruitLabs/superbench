package remotepolicy

import (
	"path"
)

const (
	maxSecretPatterns   = 64
	maxSecretPatternLen = 128
)

// DefaultSecretPatterns are the file names the web reader hides when the
// policy's web block names no secret_patterns of its own.
var DefaultSecretPatterns = []string{".env", ".env.*", "*.pem", "*.key", "id_*"}

// WebPolicy is the optional "web" block. SecretPatterns is nil when the file
// does not set it, which means DefaultSecretPatterns; an explicit empty list
// hides nothing by name.
type WebPolicy struct{ SecretPatterns []string }

// Patterns is the effective secret-name patterns.
func (w WebPolicy) Patterns() []string {
	if w.SecretPatterns == nil {
		return DefaultSecretPatterns
	}
	return w.SecretPatterns
}

// web reads {"secret_patterns":[...]}: at most 64 path.Match patterns of 1 to
// 128 printable ASCII bytes. Unknown and duplicate keys are refused.
func (d decoder) web() (WebPolicy, error) {
	var w WebPolicy
	bad := refuse("secret_patterns must be at most 64 path.Match patterns of 1 to 128 printable ASCII characters")
	_, err := d.object(func(field string) error {
		if field != "secret_patterns" {
			return refuse("unknown web key " + field)
		}
		w.SecretPatterns = []string{}
		return d.array(field, func() error {
			p, err := d.text(field)
			if err != nil || len(w.SecretPatterns) == maxSecretPatterns || p == "" || len(p) > maxSecretPatternLen || !printable(p) {
				return bad
			}
			if _, err := path.Match(p, ""); err != nil {
				return bad
			}
			w.SecretPatterns = append(w.SecretPatterns, p)
			return nil
		})
	})
	return w, err
}
