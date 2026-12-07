package output

import (
	"io"
	"sync"
)

// PendingBytes bounds the output a capture keeps for its mirror while Tap
// has not answered; it matches the terminal mirror's per-bench ring.
const PendingBytes = 256 << 10

// tapState joins the pump and the Tap resolver. The pump never waits for
// the resolver: mu is held only to append, flush or hand over, never across
// the Tap call. A nil *tapState is no mirror.
type tapState struct {
	mu       sync.Mutex
	w        io.Writer // the mirror once Tap answered with one
	answered bool
	ended    bool   // the capture's output ended
	pending  []byte // output read before Tap answered
}

// resolve asks tap for the mirror, flushes what was read meanwhile and, if
// the output already ended, closes the mirror itself.
func (t *tapState) resolve(tap func(string) io.Writer, path string) {
	w := tap(path)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.answered = true
	if w != nil && len(t.pending) > 0 {
		_, _ = w.Write(t.pending)
	}
	t.pending = nil
	if t.ended {
		closeTap(w)
		return
	}
	t.w = w
}

// write mirrors p, or keeps it until Tap answers, dropping the oldest bytes
// past PendingBytes.
func (t *tapState) write(p []byte) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.w != nil:
		_, _ = t.w.Write(p)
	case t.answered:
	case len(p) >= PendingBytes:
		t.pending = append(t.pending[:0], p[len(p)-PendingBytes:]...)
	default:
		if over := len(t.pending) + len(p) - PendingBytes; over > 0 {
			t.pending = append(t.pending[:0], t.pending[over:]...)
		}
		t.pending = append(t.pending, p...)
	}
}

// end marks the output ended and closes a mirror Tap already gave; one
// still being resolved is closed by resolve.
func (t *tapState) end() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.ended = true
	w := t.w
	t.w = nil
	t.mu.Unlock()
	closeTap(w)
}

func closeTap(w io.Writer) {
	if closer, ok := w.(io.Closer); ok {
		_ = closer.Close()
	}
}
