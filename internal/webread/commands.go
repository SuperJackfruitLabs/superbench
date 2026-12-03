package webread

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// The payload commands. Each is a constant: no request value, path, member
// or commit is ever part of a command string. Every input arrives on stdin as
// NUL-terminated fields, read by the shell's read builtin into variables that
// are only ever expanded quoted, after `set -f`. The session's working
// directory is the bench root; the first field is the member, whose checkout
// is the directory of that name. git diff runs with --literal-pathspecs, so a
// path is never a pattern or magic, and without external diff or textconv
// helpers. Every git runs with core.fsmonitor=false: a member's own repo config
// must not start a program in the viewer's scope. git check-ignore refuses --literal-pathspecs and reads its stdin
// as pathspecs, so every name it is given starts with "./": no magic (":(…)",
// ":!", ":/") can begin it.
//
// Exit codes: 2 malformed input, 3 a symlink on the path, 4 no such file or
// directory (or not exactly the one path asked), 5 inside a git-ignored
// directory, 6 git failed (a commit the member does not have).
const prelude = `set -f
export LC_ALL=C
nolink() { local q=. c IFS=/; for c in $1; do q=$q/$c; [ -L "$q" ] && exit 3; done; return 0; }
commit() { case $1 in *[!0-9a-f]*) exit 2;; esac; [ ${#1} -eq 40 ] || [ ${#1} -eq 64 ] || exit 2; }
IFS= read -r -d '' m || exit 2
case $m in ''|*/*|.*|-*) exit 2;; esac
[ -L "./$m" ] && exit 3
cd -- "./$m" || exit 4
`

// treeCommand lists one directory (input: member, path; "" is the member
// root): "<type> <size> <name>" per entry from find (%y), then "#", then
// those child directories git ignores (as "./<path>/"). A path through a symlink or inside an
// ignored directory is refused: an ignored directory is never walked.
const treeCommand = prelude + `IFS= read -r -d '' p || exit 2
d=.
if [ -n "$p" ]; then
  nolink "$p"
  d=./$p
  ancestors() { local a= c IFS=/; for c in $1; do a=${a:+$a/}$c; printf './%s/\0' "$a"; done; }
  ancestors "$p" | git -c core.fsmonitor=false -c core.quotePath=false check-ignore -q -z --stdin
  case $? in 0) exit 5;; 1) ;; *) exit 6;; esac
fi
[ -d "$d" ] || exit 4
find "$d" -mindepth 1 -maxdepth 1 -printf '%y %s %f\0' || exit 6
printf '#\0'
find "$d" -mindepth 1 -maxdepth 1 -type d -printf '%f\0' | while IFS= read -r -d '' n; do
  [ "${n,,}" = .git ] || printf './%s/\0' "${p:+$p/}$n"
done | git -c core.fsmonitor=false -c core.quotePath=false check-ignore -z --stdin
[ $? -le 1 ] || exit 6
`

// fileCommand reads one regular file (input: member, path), at most one byte
// more than the text limit, refusing a symlink in any component.
const fileCommand = prelude + `IFS= read -r -d '' p || exit 2
nolink "$p"
[ -f "./$p" ] || exit 4
exec head -c 1048577 -- "./$p"
`

// diffListCommand is the changes list of one member (input: member, base
// commit, head commit or "" for the working tree): name-status records, "#",
// then numstat records, each cut after 2 001 files. No rename detection: a
// rename is a deletion and an addition.
const diffListCommand = prelude + `IFS= read -r -d '' b || exit 2
commit "$b"
IFS= read -r -d '' h || exit 2
set -- "$b"
if [ -n "$h" ]; then commit "$h"; set -- "$b" "$h"; fi
g() { git -c core.fsmonitor=false -c core.quotePath=false --literal-pathspecs diff --no-ext-diff --no-textconv --no-color --no-renames "$@" --; }
g --name-status -z "$@" | head -z -n 4002
case ${PIPESTATUS[0]} in 0|141) ;; *) exit 6;; esac
printf '#\0'
g --numstat -z "$@" | head -z -n 2001
case ${PIPESTATUS[0]} in 0|141) ;; *) exit 6;; esac
`

// diffPathCommand is one file's diff (input: member, base, head or "",
// path), only when exactly that path changed: a directory, or a path that
// did not change, is refused. Against the working tree a symlink on the path
// is refused here; Go refuses a symlink's diff by its mode.
const diffPathCommand = prelude + `IFS= read -r -d '' b || exit 2
commit "$b"
IFS= read -r -d '' h || exit 2
IFS= read -r -d '' p || exit 2
set -- "$b"
if [ -n "$h" ]; then commit "$h"; set -- "$b" "$h"; else nolink "$p"; fi
g() { git -c core.fsmonitor=false -c core.quotePath=false --literal-pathspecs diff --no-ext-diff --no-textconv --no-color --no-renames "$@" -- "$p"; }
g --name-only -z "$@" | { IFS= read -r -d '' a && [ "$a" = "$p" ] && ! IFS= read -r -d '' a; } || exit 4
g -U3 "$@" || exit 6
`

// commands is every command the web ever runs in a payload.
var commands = []string{treeCommand, fileCommand, diffListCommand, diffPathCommand}

// stdin frames fields as the commands read them. No field holds a NUL: every
// one is a validated member, path or commit.
func stdin(fields ...string) []byte {
	var out []byte
	for _, f := range fields {
		out = append(append(out, f...), 0)
	}
	return out
}

// Output is a command's stdout, at most the limit asked; Cut says more was
// written (the command was then stopped, and Code means nothing).
type Output struct {
	Stdout []byte
	Cut    bool
	Code   int
}

// Runner runs one of the fixed commands for v in bench b's read-only web
// scope, with stdin as its only input.
type Runner interface {
	Run(ctx context.Context, v Viewer, b model.Bench, command string, stdin []byte, limit int) (Output, error)
}

// Scopes opens and fences web watch scopes; remotestate.Manager is one.
type Scopes interface {
	OpenWebWatch(a remotestate.Admission, webSession string) (remotestate.Admission, error)
	CloseWatch(scopeID string) error
}

// commandTimeout bounds one payload command.
const commandTimeout = 30 * time.Second

// ScopeRunner runs commands as the payload user through Launcher (in
// production remotesession.Installed) in exec mode, each in the watch scope
// of the viewer's web session for that bench: opened on the first read,
// reused after, and reopened once when a launch fails (a fence ended it).
// Policy and Now pick the grant the scope is opened under; remotestate checks
// it again. Use it by pointer.
type ScopeRunner struct {
	Scopes   Scopes
	Launcher remotessh.Launcher
	Policy   func() remotepolicy.Policy
	Now      func() time.Time

	mu   sync.Mutex
	open map[[2]string]remotestate.Admission
}

// Run implements Runner.
func (s *ScopeRunner) Run(ctx context.Context, v Viewer, b model.Bench, command string, input []byte, limit int) (Output, error) {
	if !slices.Contains(commands, command) {
		return Output{}, errors.New("webread: not a fixed command")
	}
	for attempt := 0; ; attempt++ {
		a, err := s.scope(v, b)
		if err != nil {
			return Output{}, err
		}
		out, started, err := launch(ctx, s.Launcher, a, command, input, limit)
		if started || attempt == 1 || ctx.Err() != nil {
			return out, err
		}
		s.drop(v.Session, b.Workspace.ID, a.Execution.ID)
	}
}

// End closes every scope this runner opened for session. The service also
// fences them in the state (remotestate.Manager.FenceWebSession).
func (s *ScopeRunner) End(session string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var failed error
	for key, a := range s.open {
		if key[0] == session {
			failed = errors.Join(failed, s.Scopes.CloseWatch(a.Execution.ID))
			delete(s.open, key)
		}
	}
	return failed
}

// scope is the session's open scope for b, opened under a grant of v that
// covers b now. A cached scope is reused only while the grant it was opened
// under still covers b for v: otherwise it is closed (fenced) first, and a
// new one is opened under a current grant, or none and not_found. Nothing
// else fences a web scope when a grant is removed. No session opens nothing.
func (s *ScopeRunner) scope(v Viewer, b model.Bench) (remotestate.Admission, error) {
	if v.Session == "" || b.Workspace == nil || s.Scopes == nil || s.Launcher == nil {
		return remotestate.Admission{}, ErrContentUnavailable
	}
	key := [2]string{v.Session, b.Workspace.ID}
	now, policy := time.Now(), remotepolicy.Policy{}
	if s.Now != nil {
		now = s.Now()
	}
	if s.Policy != nil {
		policy = s.Policy()
	}
	subject := remotegrant.Bench{ID: b.Workspace.ID, Labels: b.Workspace.Labels, LabelsBy: b.Workspace.LabelsBy}
	covering := map[string]bool{}
	first := ""
	for _, g := range v.Grants {
		if g.Covers(subject, v.Principal, remotegrant.ModeRead, now, policy) {
			covering[g.ID] = true
			if first == "" {
				first = g.ID
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.open[key]; ok {
		if covering[a.Claims.GrantID] {
			return a, nil
		}
		if err := s.Scopes.CloseWatch(a.Execution.ID); err != nil {
			return remotestate.Admission{}, err
		}
		delete(s.open, key)
	}
	if first == "" {
		return remotestate.Admission{}, ErrNotFound
	}
	a := remotestate.Admission{Key: b.Key, BenchID: b.Workspace.ID, LayoutID: b.Workspace.ID, Root: b.Path, Access: remotegrant.ModeRead,
		Claims: remoteca.Claims{BenchID: b.Workspace.ID, Mode: remotegrant.ModeRead, GrantID: first, Principal: v.Principal}}
	a, err := s.Scopes.OpenWebWatch(a, v.Session)
	if errors.Is(err, remotestate.ErrRevoked) {
		return remotestate.Admission{}, ErrContentUnavailable
	}
	if err != nil {
		return remotestate.Admission{}, err
	}
	if s.open == nil {
		s.open = map[[2]string]remotestate.Admission{}
	}
	s.open[key] = a
	return a, nil
}

// drop forgets and closes a scope that would not start a command.
func (s *ScopeRunner) drop(session, benchID, scopeID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]string{session, benchID}
	if a, ok := s.open[key]; ok && a.Execution.ID == scopeID {
		delete(s.open, key)
		_ = s.Scopes.CloseWatch(scopeID)
	}
}

// launch runs command once: stdin written and closed, stdout read up to
// limit (one byte more stops the command and says Cut), stderr discarded.
// started is false when the launcher refused before the command ran.
func launch(ctx context.Context, l remotessh.Launcher, a remotestate.Admission, command string, input []byte, limit int) (_ Output, started bool, _ error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	var ends [6]*os.File // stdin r/w, stdout r/w, stderr r/w
	for i := 0; i < 6; i += 2 {
		r, w, err := os.Pipe()
		if err != nil {
			closeFiles(ends[:])
			return Output{}, false, err
		}
		ends[i], ends[i+1] = r, w
	}
	inW, outR, errR := ends[1], ends[2], ends[4]
	// Start owns the child's ends and closes them on every path.
	p, err := l.Start(ctx, a, remotessh.SessionSpec{Mode: "exec", Command: command}, []*os.File{ends[0], ends[3], ends[5]})
	if err != nil {
		closeFiles([]*os.File{inW, outR, errR})
		return Output{}, false, err
	}
	go func() { _, _ = inW.Write(input); _ = inW.Close() }()
	go func() { _, _ = io.Copy(io.Discard, errR); _ = errR.Close() }()
	stop := context.AfterFunc(ctx, p.Terminate)
	defer stop()
	raw, err := io.ReadAll(io.LimitReader(outR, int64(limit)+1))
	cut := len(raw) > limit
	if cut {
		p.Terminate()
		raw = raw[:limit]
	}
	_ = outR.Close()
	code, signal, waitErr := p.Wait()
	switch {
	case ctx.Err() != nil:
		return Output{}, true, ctx.Err()
	case cut:
		return Output{Stdout: raw, Cut: true}, true, nil
	case err != nil || waitErr != nil || signal != "":
		return Output{}, true, errors.Join(errors.New("webread: payload command did not finish"), err, waitErr)
	}
	return Output{Stdout: raw, Code: code}, true, nil
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// fields splits NUL-terminated output into its fields.
func fields(raw []byte) []string {
	s := strings.Split(string(raw), "\x00")
	if len(s) > 0 && s[len(s)-1] == "" {
		s = s[:len(s)-1]
	}
	return s
}
