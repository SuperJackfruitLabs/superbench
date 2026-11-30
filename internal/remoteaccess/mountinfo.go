package remoteaccess

import (
	"errors"
	"path"
	"strconv"
	"strings"
)

// A watcher's bench is read-only only where its session sees it: Enter covers
// DataRoot with a tmpfs by path, and the session's mount namespace is a copy
// of benchd's. Any other mount of the data root's filesystem that reaches
// DataRoot, or part of it, at a path outside DataRoot stays visible to a
// watcher, writable to the payload uid that owns every bench: a bind of
// DataRoot or of an ancestor, the same volume mounted twice, or an ostree
// host's /sysroot. Watchers are served only on a host without one (FR-SB-2).

// mountEntry is the part of a /proc/self/mountinfo line the check reads.
// root is "" when the line's root is not a path: a namespace file a
// container runtime binds onto a path (nsfs, root "net:[4026531833]").
type mountEntry struct{ device, root, point string }

// dataRootAlias returns the mount point of a mount, in mountinfo (the
// mount table of benchd's namespace), that exposes data at a path outside
// data, or "" when there is none. The mount containing data is the last
// whose mount point is data or its longest ancestor; data's path within its
// filesystem is that mount's root joined with the rest. Another mount of the
// same device (major:minor) exposes it when its root is that path, an
// ancestor of it or inside it, and the place it shows it is outside data
// (inside data, Enter's tmpfs covers it). A table it cannot read is an error,
// and so is a root that is not a path on data's device or on the mount
// containing data: where such a mount shows data cannot be placed. Elsewhere
// (a namespace file on nsfs) it shows nothing of data's filesystem.
func dataRootAlias(mountinfo []byte, data string) (string, error) {
	if !path.IsAbs(data) || path.Clean(data) != data {
		return "", errors.New("the data root must be an absolute, clean path")
	}
	var entries []mountEntry
	for _, line := range strings.Split(strings.TrimSuffix(string(mountinfo), "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return "", errors.New("malformed mountinfo line")
		}
		major, minor, _ := strings.Cut(fields[2], ":")
		if _, err := strconv.ParseUint(major, 10, 32); err != nil {
			return "", errors.New("malformed mountinfo device")
		}
		if _, err := strconv.ParseUint(minor, 10, 32); err != nil {
			return "", errors.New("malformed mountinfo device")
		}
		point, pointErr := unescapeMount(fields[4])
		if pointErr != nil || !path.IsAbs(point) {
			return "", errors.New("malformed mountinfo path")
		}
		root := ""
		if strings.HasPrefix(fields[3], "/") {
			var rootErr error
			if root, rootErr = unescapeMount(fields[3]); rootErr != nil {
				return "", errors.New("malformed mountinfo path")
			}
			root = path.Clean(root)
		}
		entries = append(entries, mountEntry{fields[2], root, path.Clean(point)})
	}
	containing := -1
	for i, e := range entries {
		if within(data, e.point) && (containing < 0 || len(e.point) >= len(entries[containing].point)) {
			containing = i
		}
	}
	if containing < 0 {
		return "", errors.New("no mount contains the data root")
	}
	c := entries[containing]
	if c.root == "" {
		return "", errors.New("the mount containing the data root has no path root")
	}
	inner := path.Join(c.root, strings.TrimPrefix(data, c.point))
	for _, e := range entries {
		if e.device != c.device {
			continue
		}
		if e.root == "" {
			return "", errors.New("a mount of the data root's filesystem has no path root")
		}
		shown := ""
		switch {
		case within(inner, e.root): // DataRoot is under this mount's root.
			shown = path.Join(e.point, strings.TrimPrefix(inner, e.root))
		case within(e.root, inner): // This mount shows part of DataRoot.
			shown = e.point
		default:
			continue
		}
		if !within(shown, data) {
			return e.point, nil
		}
	}
	return "", nil
}

// within reports whether p is base or under it, by whole components.
func within(p, base string) bool {
	return p == base || base == "/" || strings.HasPrefix(p, base+"/")
}

// unescapeMount decodes mountinfo's octal escapes (\040 space, \011 tab,
// \012 newline, \134 backslash).
func unescapeMount(s string) (string, error) {
	if !strings.Contains(s, `\`) {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+4 > len(s) {
			return "", errors.New("malformed escape")
		}
		n, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
		if err != nil {
			return "", errors.New("malformed escape")
		}
		b.WriteByte(byte(n))
		i += 3
	}
	return b.String(), nil
}
