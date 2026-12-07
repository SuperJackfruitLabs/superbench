package webstream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

const (
	// maxOut is the most raw bytes one out event carries.
	maxOut = 32 << 10
	// queueLen bounds the events waiting for one viewer: about four full
	// replies. A viewer further behind is dropped.
	queueLen = 32
	// writeTimeout bounds one event's write to a viewer.
	writeTimeout = 10 * time.Second
)

// stream is one viewer's event stream.
type stream struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

// start sends the event stream's headers and its reconnection delay.
func start(w http.ResponseWriter) *stream {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	o := &stream{w: w, rc: http.NewResponseController(w)}
	fmt.Fprint(w, "retry: 3000\n\n")
	o.rc.Flush()
	return o
}

// send writes one event; data is one line (base64 or JSON).
func (o *stream) send(name string, data []byte) error {
	o.rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := fmt.Fprintf(o.w, "event: %s\ndata: %s\n\n", name, data); err != nil {
		return err
	}
	return o.rc.Flush()
}

// comment writes one comment line, which EventSource ignores.
func (o *stream) comment(text string) error {
	o.rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := fmt.Fprintf(o.w, ": %s\n\n", text); err != nil {
		return err
	}
	return o.rc.Flush()
}

// end sends the last event: {"reason": reason}.
func (o *stream) end(reason string) {
	raw, _ := json.Marshal(map[string]string{"reason": reason})
	o.send("end", raw)
}

type event struct {
	name string
	data []byte
}

// viewer is one connected viewer: its session and its queue of events.
type viewer struct {
	who   webserver.Viewer
	out   *stream
	queue chan event
	done  chan struct{} // closed by end
	once  sync.Once
	// reason is the end event's; "" closes without one. Set before done
	// closes.
	reason string

	mu       sync.Mutex
	finished bool // the handler returned: out is not used again

	// Guarded by Streams.mu: the offset v has output up to, whether the
	// last output followed a gap, the last state event sent, and when v's
	// own call last succeeded.
	lastOK time.Time
	cursor int64
	gap    bool
	state  string
}

func newViewer(who webserver.Viewer, out *stream) *viewer {
	return &viewer{who: who, out: out, queue: make(chan event, queueLen), done: make(chan struct{})}
}

// deliverLocked queues what reply got (asked at cursor asked) holds for v:
// a state event when it changed, then the bytes past v's offset in out
// events of at most maxOut. Bytes v already has are skipped; bytes it never
// had are a gap. A reply behind v means the host started its offsets again.
// It reports false, queuing nothing, when v's last good own call is
// staleAfter old at now (v is closed with no end, so the browser connects
// again and join checks it), and when v's queue is full (v is dropped).
func (v *viewer) deliverLocked(now time.Time, asked int64, got webproto.Stream) bool {
	if now.Sub(v.lastOK) >= staleAfter {
		v.end("")
		return false
	}
	restarted := got.Cursor < v.cursor
	if restarted {
		v.cursor, v.gap = got.Start, true
	}
	var data []byte
	if got.Cursor > v.cursor {
		v.gap = restarted || got.Start > v.cursor || got.Gap && v.cursor <= asked
		// The codec checks the data spans start to cursor; bound it anyway.
		data = got.Data[min(max(v.cursor-got.Start, 0), int64(len(got.Data))):]
		v.cursor = got.Cursor
	}
	if st := stateLine(got.Live, v.gap, got.Count, got.Principals); st != v.state {
		v.state = st
		if !v.push("state", []byte(st)) {
			return false
		}
	}
	for len(data) > 0 {
		n := min(len(data), maxOut)
		if !v.push("out", []byte(base64.StdEncoding.EncodeToString(data[:n]))) {
			return false
		}
		data = data[n:]
	}
	return true
}

// stateLine is the state event's data.
func stateLine(live, gap bool, count int, principals []string) string {
	if principals == nil {
		principals = []string{}
	}
	type watchers struct {
		Count      int      `json:"count"`
		Principals []string `json:"principals"`
	}
	raw, _ := json.Marshal(struct {
		Live     bool     `json:"live"`
		Gap      bool     `json:"gap"`
		Watchers watchers `json:"watchers"`
	}{live, gap, watchers{count, principals}})
	return string(raw)
}

// push queues one event without waiting; a full queue drops v.
func (v *viewer) push(name string, data []byte) bool {
	select {
	case v.queue <- event{name, data}:
		return true
	default:
		v.end("")
		return false
	}
}

// end ends v once: with reason, its handler sends the end event; without,
// it closes the stream, and a write in progress fails at once, so a viewer
// that stopped reading frees its handler.
func (v *viewer) end(reason string) {
	v.once.Do(func() {
		v.reason = reason
		close(v.done)
		if reason == "" {
			v.mu.Lock()
			if !v.finished {
				v.out.rc.SetWriteDeadline(time.Now())
			}
			v.mu.Unlock()
		}
	})
}

// finish marks the handler returned.
func (v *viewer) finish() {
	v.mu.Lock()
	v.finished = true
	v.mu.Unlock()
}

// pump writes v's events until v ends, a write fails or the request ends,
// and a keep-alive comment every keepAlive on after's clock when nothing
// else was written since the last one.
func (v *viewer) pump(ctx context.Context, after func(time.Duration) <-chan time.Time) {
	tick, wrote := after(keepAlive), false
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.done:
			if v.reason != "" {
				v.out.end(v.reason)
			}
			return
		default:
		}
		select {
		case e := <-v.queue:
			if v.out.send(e.name, e.data) != nil {
				v.end("")
				return
			}
			wrote = true
		case <-tick:
			if !wrote && v.out.comment("keep-alive") != nil {
				v.end("")
				return
			}
			tick, wrote = after(keepAlive), false
		case <-v.done:
		case <-ctx.Done():
		}
	}
}
