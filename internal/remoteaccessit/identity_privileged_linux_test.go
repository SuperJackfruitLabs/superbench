//go:build linux && serviceidentityfixture

package remoteaccessit

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// sshAs runs command over the stock client with extra client environment,
// sent by SendEnv for the four git identity names, as a remote agent's
// terminal does.
func (f *watcherFixture) sshAs(env []string, command string) (string, int) {
	f.t.Helper()
	args := f.options()
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		args = append(args, "-o", "SendEnv="+name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append(args, "-p", f.port, f.user+"@"+f.host, command)...)
	cmd.Dir, cmd.Env = f.client, append([]string{"HOME=" + f.client, "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}, env...)
	out, _ := cmd.CombinedOutput()
	if ctx.Err() != nil {
		f.t.Fatalf("ssh %q timed out: %s", command, out)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// TestInstalledSessionGitIdentity: through the installed helper, a later
// writer's commits carry the identity its client sends, not the one the
// first holder left in the member's config; the payload sees exactly the
// four names; a value git would rewrite and a watcher's request never reach
// a payload.
func TestInstalledSessionGitIdentity(t *testing.T) {
	f := installedWatcher(t, keyListPolicy)
	f.ask("write")
	const last = `git -C api log -1 --format='IDENT=%an <%ae> | %cn <%ce>'`
	test := "Test Agent <test-agent@agents.example> | Test Agent <test-agent@agents.example>"
	fix := "Fix Agent <fix-agent@agents.example> | Fix Agent <fix-agent@agents.example>"
	identity := []string{"GIT_AUTHOR_NAME=Fix Agent", "GIT_AUTHOR_EMAIL=fix-agent@agents.example", "GIT_COMMITTER_NAME=Fix Agent", "GIT_COMMITTER_EMAIL=fix-agent@agents.example"}

	// The first holder, with no identity of its own, does what production's did.
	out, code := f.ssh(`git -C api config user.name "Test Agent" && git -C api config user.email test-agent@agents.example && git -C api commit --allow-empty -q -m test && ` + last)
	if code != 0 || !strings.Contains(out, "IDENT="+test+"\n") {
		t.Fatalf("first holder (exit %d):\n%s\ndaemon: %s", code, out, f.daemonErr.String())
	}
	t.Log("IDENTITY_FIRST_HOLDER_WRITES_CONFIG")

	// A later writer that sends its own commits as itself.
	out, code = f.sshAs(identity, `env | grep '^GIT_' | sort | sed 's/^/ENV /'; git -C api commit --allow-empty -q -m fix && `+last)
	if code != 0 || !strings.Contains(out, "IDENT="+fix+"\n") {
		t.Fatalf("second holder (exit %d):\n%s\ndaemon: %s", code, out, f.daemonErr.String())
	}
	var env []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "ENV ") {
			env = append(env, strings.TrimPrefix(line, "ENV "))
		}
	}
	want := []string{"GIT_AUTHOR_EMAIL=fix-agent@agents.example", "GIT_AUTHOR_NAME=Fix Agent", "GIT_COMMITTER_EMAIL=fix-agent@agents.example", "GIT_COMMITTER_NAME=Fix Agent", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	if strings.Join(env, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the payload's git environment is %q, want %q", env, want)
	}
	t.Log("IDENTITY_LATER_WRITER_COMMITS_AS_ITSELF")

	// A value git would rewrite is refused at the door; the session falls back.
	out, code = f.sshAs([]string{"GIT_AUTHOR_NAME=Evil <x@y>", "GIT_COMMITTER_NAME=Evil <x@y>"}, `git -C api commit --allow-empty -q -m bad && `+last)
	if code != 0 || !strings.Contains(out, "IDENT="+test+"\n") {
		t.Fatalf("an invalid identity (exit %d):\n%s", code, out)
	}
	t.Log("IDENTITY_INVALID_VALUE_NEVER_REACHES_PAYLOAD")

	// A watcher's request never reaches its payload.
	f.ask("read")
	out, code = f.sshAs(identity, `echo "AUTHOR=[$GIT_AUTHOR_NAME] COMMITTER=[$GIT_COMMITTER_NAME]"`)
	if code != 0 || !strings.Contains(out, "AUTHOR=[] COMMITTER=[]\n") {
		t.Fatalf("watcher (exit %d):\n%s", code, out)
	}
	t.Log("IDENTITY_WATCHER_GETS_NONE")
}
