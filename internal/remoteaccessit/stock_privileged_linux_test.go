//go:build linux && serviceidentityfixture

package remoteaccessit

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// stock is a stock OpenSSH client configured only by flags, as a remote
// agent runs it: one key, one certificate, a pinned host key.
type stock struct {
	dir, key, cert, known, host, port string
}

func (s *stock) command(ctx context.Context, user string, extra []string, remote ...string) *exec.Cmd {
	args := []string{"-F", "/dev/null", "-i", s.key, "-o", "CertificateFile=" + s.cert, "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "UserKnownHostsFile=" + s.known, "-o", "StrictHostKeyChecking=yes", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-p", s.port}
	args = append(append(args, extra...), user+"@"+s.host)
	cmd := exec.CommandContext(ctx, "ssh", append(args, remote...)...)
	cmd.Dir, cmd.Env = s.dir, []string{"HOME=" + s.dir, "PATH=" + os.Getenv("PATH"), "LANG=C"}
	return cmd
}

// live is a running ssh client: what it printed first, and its stderr.
type live struct {
	cmd    *exec.Cmd
	first  string
	done   chan struct{}
	err    error
	stderr lockedBuffer
}

// start runs ssh in the background with a remote command that prints one
// line and keeps running; it returns once the line arrived.
func (s *stock) start(t *testing.T, user string, extra []string, remote ...string) *live {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	l := &live{done: make(chan struct{})}
	l.cmd = s.command(ctx, user, extra, remote...)
	out, err := l.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	errPipe, err := l.cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := l.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-l.done })
	first := make(chan string, 1)
	var copied sync.WaitGroup
	copied.Add(2)
	go func() {
		defer copied.Done()
		lines := bufio.NewReader(out)
		line, _ := lines.ReadString('\n')
		first <- strings.TrimSpace(line)
		_, _ = io.Copy(io.Discard, lines)
	}()
	go func() {
		defer copied.Done()
		_, _ = io.Copy(&l.stderr, errPipe)
	}()
	go func() {
		copied.Wait()
		l.err = l.cmd.Wait()
		close(l.done)
	}()
	select {
	case l.first = <-first:
		return l
	case <-time.After(30 * time.Second):
	}
	t.Fatalf("ssh %v never became live: %s", remote, l.stderr.String())
	return nil
}

// alive reports whether pid exists and is not a zombie.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
