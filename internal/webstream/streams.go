// Package webstream is bench-web's live terminal: one long-poll of benchd's
// /v2/web/stream per (host, bench) while anyone watches it, fanned out to
// every viewer of that bench as Server-Sent Events. It decides no access:
// each viewer's own session makes a stream call at connect and every 10 s,
// and benchd's refusal ends that viewer. It reaches hosts through the same
// webserver.Relayer the rest of bench-web uses, so one code path serves the
// socket (standalone) and the workspace front's relay.
package webstream

import (
	"context"
	"net/http"
	"regexp"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

const (
	// waitMS is the poller's hold: a reply arrives inside the relay's 10 s.
	waitMS = webproto.MaxWaitMS
	// maxPerHost is how many benches stream per host at once, so half the
	// relay's 16 channels stay free for page reads.
	maxPerHost = 8
	// checkEvery is how often each viewer's own session is checked.
	checkEvery = 10 * time.Second
	// retryAfter is the pause after a call the host could not answer.
	retryAfter = time.Second
	// staleAfter is how old a viewer's last successful own call may get
	// before its stream fails closed (closed with no end; the reconnect is
	// checked at join).
	staleAfter = checkEvery + 2*time.Second
	// keepAlive is how often an idle stream gets a comment line, so proxies
	// and tunnels do not close it.
	keepAlive = 20 * time.Second
	// catchUps bounds the extra own calls a joining viewer makes while the
	// poller is ahead of it.
	catchUps = 2
)

// The end event's reasons.
const (
	EndRevoked     = "revoked"
	EndBusy        = "busy"
	EndBenchGone   = "bench_gone"
	EndSignedOut   = "signed_out"
	EndUnavailable = "unavailable"
)

// Viewers is webserver's viewer accessor (*webserver.Server): the signed-in
// viewer a request's cookie names, and a key's bench ID in that viewer's
// inventory on the host webserver.WithHost names (200; 404 none; 401 the
// session is not live; a negative status: sign in again; else unreadable).
type Viewers interface {
	ViewerOf(r *http.Request) (webserver.Viewer, bool)
	Resolve(ctx context.Context, v webserver.Viewer, key string) (string, int)
}

// path: /api/k/<key>/stream, and /api/h/<host>/k/<key>/stream in workspace
// mode, the shapes of webserver's own /api/ routes.
var path = regexp.MustCompile(`^/api/(?:h/([^/]+)/)?k/([^/]+)/stream$`)

// Match reports whether p is a stream path, with its host ("" standalone)
// and key.
func Match(p string) (host, key string, ok bool) {
	m := path.FindStringSubmatch(p)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

type ref struct{ host, bench string }

// Streams is the stream handler. Use New.
type Streams struct {
	relay   webserver.Relayer
	front   webserver.Front // workspace mode: every stream names a known host
	viewers Viewers
	now     func() time.Time
	after   func(time.Duration) <-chan time.Time

	mu      sync.Mutex
	pollers map[ref]*poller
	hosts   map[string]int // host → pollers
	closed  bool
}

// New is the handler for relay's hosts and viewers' sessions; now and after
// are the clock (nil: time.Now and time.After) the checks, their age and the
// keep-alives run on.
func New(relay webserver.Relayer, viewers Viewers, now func() time.Time, after func(time.Duration) <-chan time.Time) *Streams {
	if now == nil {
		now = time.Now
	}
	if after == nil {
		after = time.After
	}
	front, _ := relay.(webserver.Front)
	return &Streams{relay: relay, front: front, viewers: viewers, now: now, after: after, pollers: map[ref]*poller{}, hosts: map[string]int{}}
}

// Front serves the stream paths and passes every other request to routes:
// the outer mux cmd/bench-web puts in front of webserver's routes.
func (s *Streams) Front(routes http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := Match(r.URL.Path); ok {
			s.ServeHTTP(w, r)
			return
		}
		routes.ServeHTTP(w, r)
	})
}

// ServeHTTP is GET on a stream path: an event stream that starts with
// retry: 3000 and carries out, state and, last, end events. A viewer
// refused before any output gets only end.
func (s *Streams) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, key, ok := Match(r.URL.Path)
	if !ok || (host != "") != (s.front != nil) || s.front != nil && !s.front.Known(host) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	out := start(w)
	who, ok := s.viewers.ViewerOf(r)
	if !ok {
		out.end(EndSignedOut)
		return
	}
	ctx := r.Context()
	if host != "" {
		ctx = webserver.WithHost(ctx, host)
	}
	id, status := s.viewers.Resolve(ctx, who, key)
	switch {
	case status == http.StatusOK:
	case status == http.StatusNotFound:
		out.end(EndRevoked)
		return
	case status == http.StatusUnauthorized || status < 0:
		out.end(EndSignedOut)
		return
	default: // the host could not answer now: the browser retries
		return
	}
	v := newViewer(who, out)
	defer v.finish()
	p, reason := s.join(ctx, ref{host, id}, key, v)
	if p == nil {
		if reason != "" {
			out.end(reason)
		}
		return
	}
	defer s.leave(p, v)
	go s.checker(ctx, p, v)
	v.pump(ctx, s.after)
}

// join makes v's own call at connect, from offset 0 so it gets the ring's
// output so far, then adds v to the bench's poller, starting one when the
// host has room. While the poller is ahead of v, v reads the difference
// with its own session first (catchUps times at most; past that, v's next
// output is marked as a gap). A nil poller ends v with reason, or with
// none when the host could not answer now (the browser retries).
func (s *Streams) join(ctx context.Context, at ref, key string, v *viewer) (*poller, string) {
	var cursor int64
	for i := 0; ; i++ {
		got, reason, transient := s.call(ctx, v.who, key, at.bench, cursor, 0)
		switch {
		case transient:
			return nil, ""
		case reason != "":
			return nil, reason
		}
		s.mu.Lock()
		v.lastOK = s.now() // its own call succeeded
		if s.closed || !v.deliverLocked(v.lastOK, cursor, got) {
			s.mu.Unlock()
			return nil, ""
		}
		p := s.pollers[at]
		if p == nil {
			if s.hosts[at.host] >= maxPerHost {
				s.mu.Unlock()
				return nil, EndBusy
			}
			p = &poller{at: at, key: key, cursor: got.Cursor, viewers: []*viewer{v}}
			p.ctx, p.cancel = context.WithCancel(webserver.WithHost(context.Background(), at.host))
			s.pollers[at], s.hosts[at.host] = p, s.hosts[at.host]+1
			go s.run(p)
			s.mu.Unlock()
			return p, ""
		}
		if p.cursor <= v.cursor || i == catchUps {
			p.viewers = append(p.viewers, v)
			s.mu.Unlock()
			return p, ""
		}
		cursor = v.cursor
		s.mu.Unlock()
	}
}

// leave takes v off p (it may already be off), stopping p with its last
// viewer, and ends v's checks.
func (s *Streams) leave(p *poller, v *viewer) {
	s.mu.Lock()
	s.removeLocked(p, v)
	s.mu.Unlock()
	v.end("")
}

// Close ends every stream without an end event, so each browser reconnects
// to the next bench-web, and refuses new ones. Call it when bench-web stops,
// before the listener's shutdown waits for handlers.
func (s *Streams) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, p := range s.pollers {
		s.endAllLocked(p, "")
	}
}
