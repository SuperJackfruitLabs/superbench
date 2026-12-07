package webapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/termmirror"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

func streamBody(key, benchID string, cursor int64, waitMS int) string {
	raw, _ := json.Marshal(map[string]any{"version": webproto.StreamVersion, "key": key, "bench_id": benchID, "cursor": cursor, "wait_ms": waitMS})
	return string(raw)
}

// post is one stream request on the socket route; it is safe off the test
// goroutine.
func (f *fixture) post(handle, body string) (int, []byte) {
	r := httptest.NewRequest("POST", "/v2/web/stream", strings.NewReader(body))
	r.Header.Set(webproto.HeaderSession, handle)
	w := httptest.NewRecorder()
	f.h.Route(w, r, relay, false, nil)
	return w.Code, w.Body.Bytes()
}

// streamCall is post with its reply held to the contract: a Stream, or a
// refusal under its status.
func (f *fixture) streamCall(t *testing.T, handle, body string) (int, []byte, webproto.Stream) {
	t.Helper()
	status, raw := f.post(handle, body)
	got, err := webproto.ParseStreamReply(raw, status)
	if err != nil && !errors.As(err, new(*webproto.APIError)) {
		t.Fatal("reply off contract", status, string(raw), err)
	}
	return status, raw, got
}

func (f *fixture) carol(t *testing.T) *webproto.Session {
	t.Helper()
	return f.session(t, oidcBody(f.token("carol", nonce), nonce))
}

// A first call makes the viewer a watcher; bytes written after it come back
// from its cursor, and the next call from the new cursor. The session's
// audit counts every reply's bytes.
func TestStreamReturnsBytesAfterCursor(t *testing.T) {
	f := newFixture(t)
	s := f.carol(t)
	status, raw, first := f.streamCall(t, s.Session, streamBody("card", f.benchID, 0, 0))
	if status != 200 || len(first.Data) != 0 || first.Live {
		t.Fatal("first", status, string(raw))
	}
	sent := len(raw)
	_, _ = f.h.mirror.Writer(f.benchID).Write([]byte("$ make test\r\n"))
	status, raw, got := f.streamCall(t, s.Session, streamBody("card", f.benchID, first.Cursor, 8000))
	if status != 200 || string(got.Data) != "$ make test\r\n" || got.Start != first.Cursor || got.Cursor != first.Cursor+13 || got.Gap {
		t.Fatalf("after cursor %d: %d %s", first.Cursor, status, raw)
	}
	sent += len(raw)
	_, _ = f.h.mirror.Writer(f.benchID).Write([]byte("ok\r\n"))
	done := f.h.mirror.Open(f.benchID)
	defer done()
	status, raw, next := f.streamCall(t, s.Session, streamBody("card", f.benchID, got.Cursor, 0))
	if status != 200 || string(next.Data) != "ok\r\n" || next.Start != got.Cursor || !next.Live {
		t.Fatal("next", status, string(raw))
	}
	sent += len(raw)
	// A cursor past the end is clamped to the end.
	if _, raw, end := f.streamCall(t, s.Session, streamBody("card", f.benchID, 1<<40, 0)); end.Cursor != next.Cursor || end.Start != next.Cursor || len(end.Data) != 0 {
		t.Fatal("clamped", string(raw))
	} else {
		sent += len(raw)
	}
	if status, _ := f.call(t, relay, "DELETE", "/v2/web/sessions", "", webproto.HeaderSession, s.Session); status != 200 {
		t.Fatal("sign-out", status)
	}
	if rows := f.audit(t); len(rows) != 1 || rows[0].BytesOut != int64(sent) {
		t.Fatal("audit bytes", rows, sent)
	}
}

// With nothing new, the call is held for wait_ms and returns empty at the
// same cursor.
func TestStreamWaitsThenReturnsEmpty(t *testing.T) {
	f := newFixture(t)
	s := f.carol(t)
	_, _, first := f.streamCall(t, s.Session, streamBody("card", f.benchID, 0, 0))
	start := time.Now()
	status, raw, got := f.streamCall(t, s.Session, streamBody("card", f.benchID, first.Cursor, 200))
	took := time.Since(start)
	if status != 200 || len(got.Data) != 0 || got.Cursor != first.Cursor || got.Start != first.Cursor || got.Gap {
		t.Fatal(status, string(raw))
	}
	if took < 190*time.Millisecond || took > 2*time.Second {
		t.Fatal("held", took)
	}
}

func TestStreamWaitCapped(t *testing.T) {
	f := newFixture(t)
	s := f.carol(t)
	status, raw, _ := f.streamCall(t, s.Session, streamBody("card", f.benchID, 0, 8001))
	if status != 400 || !strings.Contains(string(raw), `"invalid_request"`) {
		t.Fatal(status, string(raw))
	}
	if n, _ := f.h.mirror.Watchers(f.benchID); n != 0 {
		t.Fatal("a refused request touched the bench", n)
	}
}

// Eight held streams fill benchd; the ninth is refused busy at once, a
// zero-wait call is still served, and a slot frees when a held stream
// returns.
func TestNinthStreamBusy(t *testing.T) {
	f := newFixture(t)
	s := f.carol(t)
	_, _, first := f.streamCall(t, s.Session, streamBody("card", f.benchID, 0, 0))
	var wg sync.WaitGroup
	for range MaxStreams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.post(s.Session, streamBody("card", f.benchID, first.Cursor, 8000))
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(f.h.streams) < MaxStreams {
		if time.Now().After(deadline) {
			t.Fatal("streams never held", len(f.h.streams))
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	status, raw, _ := f.streamCall(t, s.Session, streamBody("card", f.benchID, first.Cursor, 8000))
	if status != 503 || !strings.Contains(string(raw), `"busy"`) || time.Since(start) > time.Second {
		t.Fatal("ninth", status, string(raw))
	}
	if status, raw, _ := f.streamCall(t, s.Session, streamBody("card", f.benchID, first.Cursor, 0)); status != 200 {
		t.Fatal("a zero-wait call while eight are held", status, string(raw))
	}
	_, _ = f.h.mirror.Writer(f.benchID).Write([]byte("x"))
	wg.Wait()
	if status, raw, got := f.streamCall(t, s.Session, streamBody("card", f.benchID, first.Cursor, 0)); status != 200 || string(got.Data) != "x" {
		t.Fatal("after release", status, string(raw))
	}
}

// A viewer without a grant for the bench gets the refusal an unknown bench
// gets, with observe's status, and is never made a watcher; a dead session
// is forbidden. A grant removed while a call is held refuses that call.
func TestStreamRefusedWithoutGrant(t *testing.T) {
	f := newFixture(t)
	dave := f.session(t, oidcBody(f.token("dave", nonce), nonce))
	status, raw, _ := f.streamCall(t, dave.Session, streamBody("card", f.benchID, 0, 0))
	ostatus, _, _ := f.nowOf(t, dave.Session, "card", f.benchID)
	if status != 404 || ostatus != status || !strings.Contains(string(raw), `"not_found"`) {
		t.Fatal("no grant", status, ostatus, string(raw))
	}
	if ustatus, unknown, _ := f.streamCall(t, dave.Session, streamBody("card", strings.Repeat("0", 32), 0, 0)); ustatus != status || !bytes.Equal(unknown, raw) {
		t.Fatal("unknown bench differs", string(unknown))
	}
	if n, _ := f.h.mirror.Watchers(f.benchID); n != 0 {
		t.Fatal("refused viewer watches", n)
	}
	if status, raw, _ := f.streamCall(t, strings.Repeat("h", 43), streamBody("card", f.benchID, 0, 0)); status != 403 || !strings.Contains(string(raw), `"forbidden"`) {
		t.Fatal("dead session", status, string(raw))
	}

	// No priming call: cursor 0 on the empty ring holds, and the watcher
	// appears only once the first grant check passed, just before the hold.
	carol := f.carol(t)
	done := make(chan int)
	go func() {
		status, _ := f.post(carol.Session, streamBody("card", f.benchID, 0, 8000))
		done <- status
	}()
	deadline := time.Now().Add(5 * time.Second)
	for n, _ := f.h.mirror.Watchers(f.benchID); n != 1; n, _ = f.h.mirror.Watchers(f.benchID) {
		if time.Now().After(deadline) {
			t.Fatal("the held call never passed its first grant check")
		}
		time.Sleep(time.Millisecond)
	}
	f.skew.Store(int64(16 * time.Minute)) // the issuer grant runs out
	_, _ = f.h.mirror.Writer(f.benchID).Write([]byte("secret"))
	if status := <-done; status != 404 {
		t.Fatal("grant gone during the hold", status)
	}
}

// Through ServeRelay: the same reply as the socket, and a reply of 256 KiB
// raw data fits the relay's MaxReply and its framing.
func TestStreamOverRelay(t *testing.T) {
	f := newFixture(t)
	s := f.relaySession(t, "front", oidcBody(f.token("carol", nonce), nonce), "192.0.2.7")
	status, raw := f.relayCall(t, "POST", "/v2/web/stream", streamBody("card", f.benchID, 0, 0), webproto.HeaderSession, s.Session)
	first, err := webproto.ParseStreamReply(raw, status)
	if status != 200 || err != nil {
		t.Fatal("first", status, string(raw), err)
	}
	_, _ = f.h.mirror.Writer(f.benchID).Write(bytes.Repeat([]byte("y"), termmirror.RingBytes+4096))
	status, raw = f.relayCall(t, "POST", "/v2/web/stream", streamBody("card", f.benchID, first.Cursor, 0), webproto.HeaderSession, s.Session)
	got, err := webproto.ParseStreamReply(raw, status)
	if status != 200 || err != nil || len(got.Data) != webproto.MaxStreamData || !got.Gap || got.Start != first.Cursor+4096 || len(raw) > webproto.MaxReply {
		t.Fatal("full ring", status, len(raw), len(got.Data), got.Gap, got.Start, err)
	}
	var wire bytes.Buffer
	if err := webproto.WriteRelayReply(&wire, webproto.RelayReply{Status: status, Body: raw}); err != nil {
		t.Fatal(err)
	}
	if back, err := webproto.ReadRelayReply(&wire); err != nil || !bytes.Equal(back.Body, raw) {
		t.Fatal("framing", err)
	}
	if err := webproto.WriteRelayRequest(&wire, webproto.RelayRequest{Method: "POST", Path: "/v2/web/stream", Session: s.Session, Body: []byte(streamBody("card", f.benchID, 0, 0))}); err != nil {
		t.Fatal(err)
	}
	if _, err := webproto.ReadRelayRequest(&wire); err != nil {
		t.Fatal("relay refuses the stream path", err)
	}
}

// Every successful call makes the session's principal a watcher of the
// bench, and the reply lists it.
func TestStreamTouchesWatcher(t *testing.T) {
	f := newFixture(t)
	s := f.carol(t)
	if n, _ := f.h.mirror.Watchers(f.benchID); n != 0 {
		t.Fatal("watched before any call", n)
	}
	status, raw, got := f.streamCall(t, s.Session, streamBody("card", f.benchID, 0, 0))
	if status != 200 || got.Count != 1 || len(got.Principals) != 1 || got.Principals[0] != "acme:carol" {
		t.Fatal(status, string(raw))
	}
	if n, p := f.h.mirror.Watchers(f.benchID); n != 1 || p[0] != "acme:carol" {
		t.Fatal("hub watchers", n, p)
	}
	// A watcher whose principal the contract cannot list is counted, not
	// listed; the bench's replies still encode.
	f.h.mirror.Touch(f.benchID, strings.Repeat("p", webproto.MaxPrincipalRunes+1))
	status, raw, got = f.streamCall(t, s.Session, streamBody("card", f.benchID, got.Cursor, 0))
	if status != 200 || got.Count != 2 || len(got.Principals) != 1 || got.Principals[0] != "acme:carol" {
		t.Fatal("long principal", status, string(raw))
	}
}
