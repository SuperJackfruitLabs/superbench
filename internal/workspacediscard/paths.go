package workspacediscard

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

// MaxPathBytes bounds one path named in a response.
const MaxPathBytes = 256

type entry struct{ status, path, from string }

// entries parses `status --porcelain=v1 -z` output: "XY path\0", with a
// rename or copy followed by its source path as its own field.
func entries(raw []byte) []entry {
	fields := strings.Split(string(raw), "\x00")
	var out []entry
	for n := 0; n < len(fields); n++ {
		f := fields[n]
		if len(f) < 4 || f[2] != ' ' {
			continue
		}
		e := entry{status: f[:2], path: f[3:]}
		if (f[0] == 'R' || f[0] == 'C') && n+1 < len(fields) {
			n++
			e.from = fields[n]
		}
		out = append(out, e)
	}
	return out
}

// shown is a path as a refusal names it (model.Dirty's rule): quoted when it
// is not printable UTF-8, and shortened on a rune boundary past MaxPathBytes.
func shown(path string) string {
	if strings.IndexFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 || !utf8.ValidString(path) {
		path = strconv.Quote(path)
	}
	if len(path) <= MaxPathBytes {
		return path
	}
	path = path[:MaxPathBytes-3]
	for !utf8.ValidString(path) {
		path = path[:len(path)-1]
	}
	return path + "..."
}

// first is the first model.MaxDirtyPaths paths, as shown.
func first(list []entry) []string {
	out := []string{}
	for _, e := range list {
		if len(out) == model.MaxDirtyPaths {
			break
		}
		out = append(out, shown(e.path))
	}
	return out
}

// lines is paths.txt: one line per entry, "member<TAB>XY<TAB>path", with a
// rename's source as a fourth field. A path with a tab, newline or anything
// unprintable is Go-quoted.
func lines(member string, list []entry) string {
	var b strings.Builder
	field := func(s string) string {
		if strings.ContainsAny(s, "\t\n\"") || strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 || !utf8.ValidString(s) {
			return strconv.Quote(s)
		}
		return s
	}
	for _, e := range list {
		b.WriteString(member + "\t" + e.status + "\t" + field(e.path))
		if e.from != "" {
			b.WriteString("\t" + field(e.from))
		}
		b.WriteString("\n")
	}
	return b.String()
}
