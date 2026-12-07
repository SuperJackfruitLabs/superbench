package webapi

import (
	"log"
	"net/http"
	"time"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webread"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/websession"
)

// MaxStreams is how many stream requests benchd holds at once (those with a
// wait_ms over 0); one more is refused busy. A zero-wait call never is.
const MaxStreams = 8

// stream answers one long-poll over the terminal mirror of the bench the
// request names, for the session the header names: the bytes after the
// cursor, held up to wait_ms while there are none. The grants are checked as
// for an observation, before the mirror is touched and again after the hold,
// so a bench the viewer cannot see, or no longer sees, gets observe's
// refusal code and status. A served call makes the session's principal a
// watcher of the bench for termmirror.WebWatchTTL. Every reply is encoded
// by webproto.EncodeStream or EncodeStreamRefusal and counted in the
// session's bytes out.
//
// Time budget: the socket server's 10 s ReadTimeout cancels r.Context()
// about 10 s after the request started (the relay channel's 10 s likewise);
// a hold of at most 8 s leaves about 2 s for the checks and encoding. A
// call that overruns fails safe: Read returns the context's error and the
// reply is 503 unavailable.
func (h *Handler) stream(w http.ResponseWriter, r *http.Request, via string, admit func(*http.Request) error) {
	raw, ok := body(r)
	if !ok {
		h.refuseStream(w, webproto.CodeInvalidRequest)
		return
	}
	req, err := webproto.ParseStreamRequest(raw)
	if err != nil {
		h.refuseStream(w, webproto.CodeInvalidRequest)
		return
	}
	s, live := h.sessions.Get(r.Header.Get(webproto.HeaderSession), via)
	if !live {
		h.refuseStream(w, webproto.CodeForbidden)
		return
	}
	var sent []byte
	defer func() { h.count(s, sent) }()
	m, _, reader, ok := h.serving()
	if !ok || !admitted(r, admit) {
		sent = h.refuseStream(w, webproto.CodeUnavailable)
		return
	}
	if req.WaitMS > 0 {
		select {
		case h.streams <- struct{}{}:
			defer func() { <-h.streams }()
		default:
			sent = h.refuseStream(w, webproto.CodeBusy)
			return
		}
	}
	visible := func() error {
		grants := h.grants(m, s)
		h.track(m, s, grants)
		return reader.Visible(r.Context(), webread.Viewer{Principal: s.Principal, Grants: grants, Session: publicID(s.ID)}, req.Key, req.BenchID)
	}
	if err := visible(); err != nil {
		sent = h.refuseStream(w, webread.Code(err))
		return
	}
	h.mirror.Touch(req.BenchID, s.Principal)
	c, err := h.mirror.Read(r.Context(), req.BenchID, req.Cursor, time.Duration(req.WaitMS)*time.Millisecond, webproto.MaxStreamData)
	if err != nil { // the caller went away
		sent = h.refuseStream(w, webproto.CodeUnavailable)
		return
	}
	if !h.sessions.Live(s.ID) {
		sent = h.refuseStream(w, webproto.CodeForbidden)
		return
	}
	if err := visible(); err != nil {
		sent = h.refuseStream(w, webread.Code(err))
		return
	}
	count, all := h.mirror.Watchers(req.BenchID)
	principals := make([]string, 0, len(all))
	for _, p := range all { // one the contract cannot list is counted only
		if n := utf8.RuneCountInString(p); n >= 1 && n <= webproto.MaxPrincipalRunes && len(principals) < webproto.MaxStreamPrincipals {
			principals = append(principals, p)
		}
	}
	reply := webproto.Stream{Cursor: c.Cursor, Start: c.Cursor - int64(len(c.Data)), Gap: c.Gap, Data: c.Data, Live: h.mirror.Live(req.BenchID), Count: count, Principals: principals}
	if sent, err = webproto.EncodeStream(reply); err != nil {
		log.Printf("web: stream reply not encoded: %v", err)
		sent = h.refuseStream(w, webproto.CodeUnavailable)
		return
	}
	write(w, 200, sent)
}

// count adds a reply's bytes to the session's bytes out, as observe does.
func (h *Handler) count(s websession.Session, sent []byte) {
	h.mu.Lock()
	if h.sessions.Live(s.ID) { // never recreated after ended
		h.bytes[s.ID] += int64(len(sent))
	}
	h.mu.Unlock()
}

// refuseStream sends the one refusal every stream request of code gets.
func (h *Handler) refuseStream(w http.ResponseWriter, code string) []byte {
	raw, status, err := webproto.EncodeStreamRefusal(code)
	if err != nil {
		log.Printf("web: stream refusal not encoded: %v", err)
		status, raw = 503, offBody[503]
	}
	write(w, status, raw)
	return raw
}
