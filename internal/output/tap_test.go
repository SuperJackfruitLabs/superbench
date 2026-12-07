package output

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// logTap records what the pump hands it and, on each Write, that the log
// already held those bytes.
type logTap struct {
	mu     sync.Mutex
	path   string
	got    bytes.Buffer
	early  bool
	fail   bool
	closed bool
}

func (l *logTap) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if raw, _ := os.ReadFile(l.path); !bytes.HasSuffix(raw, p) {
		l.early = true
	}
	l.got.Write(p)
	if l.fail {
		return 0, errors.New("tap failed")
	}
	return len(p), nil
}

func (l *logTap) Close() error { l.mu.Lock(); l.closed = true; l.mu.Unlock(); return nil }

// capture runs a command that prints more than one pump buffer through a capture at path.
func capture(t *testing.T, path string) {
	t.Helper()
	c, e := Open(path, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	cmd := exec.Command("sh", "-c", "i=0; while [ $i -lt 1000 ]; do printf 'line %04d of the run output......\\n' $i; i=$((i+1)); done")
	cmd.Stdout, cmd.Stderr = c.Writer, c.Writer
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	c.Writer.Close()
	if e = cmd.Wait(); e != nil {
		t.Fatal(e)
	}
	if e = c.Finish(); e != nil {
		t.Fatal(e)
	}
}

func TestTapGetsBytesAfterLog(t *testing.T) {
	t.Cleanup(func() { Tap = nil })
	dir := t.TempDir()
	capture(t, filepath.Join(dir, "run-plain.log"))
	plain, e := os.ReadFile(filepath.Join(dir, "run-plain.log"))
	if e != nil || len(plain) < 32<<10 {
		t.Fatal("plain run", len(plain), e)
	}
	for _, fail := range []bool{false, true} {
		path := filepath.Join(dir, "run-tapped.log")
		_ = os.Remove(path)
		tap := &logTap{path: path, fail: fail}
		asked := []string{}
		Tap = func(p string) io.Writer { asked = append(asked, p); return tap }
		capture(t, path)
		raw, e := os.ReadFile(path)
		if e != nil || !bytes.Equal(raw, plain) {
			t.Fatalf("fail=%v: the tap changed the log (%d bytes, %v)", fail, len(raw), e)
		}
		tap.mu.Lock()
		if !bytes.Equal(tap.got.Bytes(), plain) || tap.early || !tap.closed || len(asked) != 1 || asked[0] != path {
			t.Fatalf("fail=%v: tap got %d bytes, early %v, closed %v, asked %v", fail, tap.got.Len(), tap.early, tap.closed, asked)
		}
		tap.mu.Unlock()
	}
	// A Tap that names no mirror leaves the capture as it was.
	Tap = func(string) io.Writer { return nil }
	capture(t, filepath.Join(dir, "run-none.log"))
	if raw, _ := os.ReadFile(filepath.Join(dir, "run-none.log")); !bytes.Equal(raw, plain) {
		t.Fatal("a nil tap changed the log")
	}
}
