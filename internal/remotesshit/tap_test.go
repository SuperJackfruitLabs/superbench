package remotesshit

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh/remotesshtest"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/termmirror"
)

// mirrored is a harness whose writer sessions are tapped into hub.
func mirrored(t *testing.T) (*Harness, *termmirror.Hub) {
	t.Helper()
	h := NewHarness(t, remotesshtest.Local{})
	hub := termmirror.New(time.Now)
	h.Cfg.Mirror = hub
	return h, hub
}

// collect reads sub until what it got contains every one of want.
func collect(t *testing.T, sub *termmirror.Sub, want ...string) string {
	t.Helper()
	var got bytes.Buffer
	timeout := time.After(10 * time.Second)
	for {
		done := true
		for _, w := range want {
			done = done && strings.Contains(got.String(), w)
		}
		if done {
			return got.String()
		}
		select {
		case data, ok := <-sub.C:
			if !ok {
				t.Fatalf("sub ended %q with %q, want %q", <-sub.Done, got.String(), want)
			}
			got.Write(data)
		case <-timeout:
			t.Fatalf("mirrored %q, want %q", got.String(), want)
		}
	}
}

// TestWriterOutputTapped: an exec session's stdout and stderr reach a watcher
// after the lease line and one header line naming the audited command (never
// its argv); a PTY shell's output passes as is, with no header.
func TestWriterOutputTapped(t *testing.T) {
	h, hub := mirrored(t)
	sub, err := hub.Subscribe(TestBench, "agentpod:watcher")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	c, _ := h.Connect(t)
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.CombinedOutput("printf 'out-%s\\n' secret-arg; printf 'err-%s\\n' 2 >&2"); err != nil {
		t.Fatalf("exec %q %v", out, err)
	}
	got := collect(t, sub, "out-secret-arg\n", "err-2\n")
	if want := "── lease: worker ──\r\n── printf ──\r\n"; !strings.HasPrefix(got, want) || strings.Count(got, "──") != 4 {
		t.Fatalf("exec mirrored %q, want it after %q", got, want)
	}

	if s, err = c.NewSession(); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err != nil {
		t.Fatal(err)
	}
	stdin, err := s.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	s.Stdout = io.Discard
	if err := s.Shell(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, "echo pty-$((6*7))\nexit\n"); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, sub, "pty-42"); strings.Contains(got, "──") {
		t.Fatalf("a PTY shell got a header: %q", got)
	}
	_ = s.Wait()
}

// TestInputMarksLastWrite: an input byte on a writer session is the bench's
// last write; a session with no input and a watcher's input are not.
func TestInputMarksLastWrite(t *testing.T) {
	w, hub := NewWatcher(t, remotesshtest.Local{}), termmirror.New(time.Now)
	w.Cfg.Mirror = hub
	writer, _ := w.Connect(t)
	watcher, _ := w.ConnectWatcher(t)
	run := func(c *ssh.Client, stdin string) {
		t.Helper()
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		s.Stdin = strings.NewReader(stdin)
		if err := s.Run("cat >/dev/null"); err != nil {
			t.Fatal(err)
		}
	}
	run(writer, "")
	run(watcher, "typed by a watcher\n")
	if _, ok := hub.LastWrite(TestBench); ok {
		t.Fatal("a last write without input on a writer session")
	}
	before := time.Now()
	run(writer, "x")
	if at, ok := hub.LastWrite(TestBench); !ok || at.Before(before) || at.After(time.Now()) {
		t.Fatalf("last write %v %v after input at %v", at, ok, before)
	}
}
