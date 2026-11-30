package payloadsession

import "strings"

// WatcherEnvironment applies read access to the session's fixed environment.
// For read, HOME and TMPDIR become /tmp (the session's private tmpfs, never
// inside the read-only bench), each exactly once, and GIT_OPTIONAL_LOCKS=0
// keeps Git's reads from attempting an index refresh. For write, env is
// returned unchanged. read is only ever the benchd-written frame's Access.
func WatcherEnvironment(env []string, read bool) []string {
	if !read {
		return env
	}
	result := make([]string, 0, len(env)+1)
	seen := map[string]bool{}
	for _, item := range env {
		key, _, _ := strings.Cut(item, "=")
		switch key {
		case "HOME", "TMPDIR":
			if !seen[key] {
				result = append(result, key+"=/tmp")
			}
			seen[key] = true
		case "GIT_OPTIONAL_LOCKS":
		default:
			result = append(result, item)
		}
	}
	for _, key := range []string{"HOME", "TMPDIR"} {
		if !seen[key] {
			result = append(result, key+"=/tmp")
		}
	}
	return append(result, "GIT_OPTIONAL_LOCKS=0")
}
