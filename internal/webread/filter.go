package webread

import (
	"path"
	"strings"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// Hidden reports whether name, a slash-separated member-relative path, has a
// component whose base name matches one of patterns (path.Match syntax,
// case-sensitive). A malformed pattern hides every name: the filter fails
// closed. The web never serves a hidden path's bytes, size or counts.
func Hidden(name string, patterns []string) bool {
	for _, part := range strings.Split(name, "/") {
		for _, p := range patterns {
			if ok, err := path.Match(p, part); ok || err != nil {
				return true
			}
		}
	}
	return false
}

// nameable reports whether a name coming back from the payload can be named
// on the wire: valid UTF-8 and a canonical path (one component when single).
// Anything else (a control character, "..", ".git") is never listed.
func nameable(name string, single bool) bool {
	return utf8.ValidString(name) && webproto.CanonicalPath(name, false) && (!single || !strings.Contains(name, "/") && len(name) <= 255)
}
