package webstream

import (
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

// A reply whose data is shorter than start to cursor is bounded by its data,
// never sliced past it: call refuses such replies, and this is the backstop.
func TestDeliverBoundsTheData(t *testing.T) {
	v := newViewer(webserver.Viewer{}, nil)
	v.cursor, v.lastOK = 500, time.Now()
	if !v.deliverLocked(v.lastOK, 500, webproto.Stream{Start: 0, Cursor: 1000, Data: make([]byte, 10)}) || v.cursor != 1000 {
		t.Fatal("not delivered", v.cursor)
	}
	for range len(v.queue) {
		if e := <-v.queue; e.name == "out" {
			t.Fatal("bytes past the data were sent", len(e.data))
		}
	}
}
