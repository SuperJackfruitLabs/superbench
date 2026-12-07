package output

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// logTap records what the mirror is handed and, on each Write, that the log
// already held everything mirrored so far, in order.
type logTap struct {
	mu     sync.Mutex
	path   string
	got    bytes.Buffer
	early  bool
	fail   bool
	closes int
	closed chan struct{}
}

func newTap(path string, fail bool) *logTap {
	return &logTap{path: path, fail: fail, closed: make(chan struct{})}
}

func (l *logTap) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got.Write(p)
	if raw, _ := os.ReadFile(l.path); !bytes.HasPrefix(raw, l.got.Bytes()) {
		l.early = true
	}
	if l.fail {
		return 0, errors.New("tap failed")
	}
	return len(p), nil
}

func (l *logTap) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closes++; l.closes == 1 {
		close(l.closed)
	}
	return nil
}

// wait returns what the tap got once it is closed, and how often it was.
func (l *logTap) wait(t *testing.T) ([]byte, int, bool) {
	t.Helper()
	select {
	case <-l.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the tap was never closed")
	}
	time.Sleep(20 * time.Millisecond) // a second Close would show here
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.got.Bytes()), l.closes, l.early
}

// lines is a shell command printing n numbered 34-byte lines.
func lines(n int) string {
	return fmt.Sprintf("i=0; while [ $i -lt %d ]; do printf 'line %%06d of the run output....\\n' $i; i=$((i+1)); done", n)
}

// capture runs script through a capture at path with limit, and returns
// after Finish and Close.
func capture(t *testing.T, path string, limit uint64, script string) {
	t.Helper()
	if e := runCapture(path, limit, script); e != nil {
		t.Fatal(e)
	}
}

func runCapture(path string, limit uint64, script string) error {
	c, e := Open(path, limit)
	if e != nil {
		return e
	}
	defer c.Close()
	cmd := exec.Command("sh", "-c", script)
	cmd.Stdout, cmd.Stderr = c.Writer, c.Writer
	if e = cmd.Start(); e != nil {
		return e
	}
	c.Writer.Close()
	return errors.Join(cmd.Wait(), c.Finish())
}

// plain is script's output, captured with no Tap.
func plain(t *testing.T, script string) []byte {
	t.Helper()
	Tap = nil
	path := filepath.Join(t.TempDir(), "run-plain.log")
	capture(t, path, 1<<30, script)
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	return raw
}

func TestTapGetsBytesAfterLog(t *testing.T) {
	t.Cleanup(func() { Tap = nil })
	script := lines(1000)
	want := plain(t, script)
	if len(want) != 34000 {
		t.Fatal("plain run", len(want))
	}
	dir := t.TempDir()
	for _, fail := range []bool{false, true} {
		path := filepath.Join(dir, fmt.Sprintf("run-%v.log", fail))
		tap := newTap(path, fail)
		asked := make(chan string, 4)
		Tap = func(p string) io.Writer { asked <- p; return tap }
		capture(t, path, 1<<20, script)
		got, closes, early := tap.wait(t)
		if raw, e := os.ReadFile(path); e != nil || !bytes.Equal(raw, want) {
			t.Fatalf("fail=%v: the tap changed the log (%d bytes, %v)", fail, len(raw), e)
		}
		if !bytes.Equal(got, want) || early || closes != 1 || len(asked) != 1 || <-asked != path {
			t.Fatalf("fail=%v: tap got %d bytes, early %v, closed %d times, asked %d", fail, len(got), early, closes, len(asked))
		}
	}
	// A Tap that names no mirror leaves the capture as it was.
	Tap = func(string) io.Writer { return nil }
	capture(t, filepath.Join(dir, "run-none.log"), 1<<20, script)
	if raw, _ := os.ReadFile(filepath.Join(dir, "run-none.log")); !bytes.Equal(raw, want) {
		t.Fatal("a nil tap changed the log")
	}
}

// blockedTap is a Tap that answers tap only once release is closed.
func blockedTap(tap *logTap) (release func()) {
	ch := make(chan struct{})
	Tap = func(string) io.Writer { <-ch; return tap }
	return func() { close(ch) }
}

// A Tap that has not answered never holds up the run: the child, Finish
// and Close all complete, and the mirror gets the output kept meanwhile.
func TestBlockedTapNeverBlocksTheRun(t *testing.T) {
	t.Cleanup(func() { Tap = nil })
	for _, n := range []int{4000, 10000} { // 136 KB (past a pipe's buffer), 340 KB (past PendingBytes)
		script := lines(n)
		want := plain(t, script)
		path := filepath.Join(t.TempDir(), "run-blocked.log")
		tap := newTap(path, false)
		release := blockedTap(tap)
		done := make(chan error, 1)
		go func() { done <- runCapture(path, 1<<30, script) }()
		select {
		case e := <-done:
			if e != nil {
				t.Fatal(e)
			}
		case <-time.After(20 * time.Second):
			release()
			t.Fatal("the run waited for the tap")
		}
		if raw, _ := os.ReadFile(path); !bytes.Equal(raw, want) {
			t.Fatalf("%d lines: log %d bytes, want %d", n, len(raw), len(want))
		}
		tap.mu.Lock()
		if tap.got.Len() != 0 || tap.closes != 0 {
			t.Fatal("the tap was used before it answered")
		}
		tap.mu.Unlock()
		release()
		got, closes, _ := tap.wait(t)
		if keep := want[max(0, len(want)-PendingBytes):]; !bytes.Equal(got, keep) || closes != 1 {
			t.Fatalf("%d lines: tap got %d bytes (want the last %d), closed %d times", n, len(got), len(keep), closes)
		}
	}
}

// A Tap that answers after the output ended closes its mirror once.
func TestLateTapClosesOnce(t *testing.T) {
	t.Cleanup(func() { Tap = nil })
	path := filepath.Join(t.TempDir(), "run-late.log")
	tap := newTap(path, false)
	release := blockedTap(tap)
	capture(t, path, 1<<20, "printf done")
	release()
	if got, closes, _ := tap.wait(t); string(got) != "done" || closes != 1 {
		t.Fatalf("tap got %q, closed %d times", got, closes)
	}
}

// A run past its log limit is truncated, with the marker, in the log alone:
// the mirror gets all of it.
func TestLimitedRunTapGetsAll(t *testing.T) {
	t.Cleanup(func() { Tap = nil })
	script := lines(1000)
	want := plain(t, script)
	path := filepath.Join(t.TempDir(), "run-limited.log")
	tap := newTap(path, false)
	Tap = func(string) io.Writer { return tap }
	capture(t, path, 4096, script)
	raw, _ := os.ReadFile(path)
	if len(raw) != 4096 || !bytes.HasSuffix(raw, []byte(Marker)) || !bytes.HasPrefix(want, raw[:4096-len(Marker)]) {
		t.Fatalf("log %d bytes, not truncated with its marker", len(raw))
	}
	if got, closes, _ := tap.wait(t); !bytes.Equal(got, want) || closes != 1 {
		t.Fatalf("tap got %d of %d bytes, closed %d times", len(got), len(want), closes)
	}
}
