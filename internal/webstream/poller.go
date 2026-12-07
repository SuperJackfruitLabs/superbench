package webstream

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

// poller is the one long-poll of a bench while it has viewers. Its fields
// but at, key and ctx are guarded by Streams.mu.
type poller struct {
	at      ref
	key     string
	ctx     context.Context // ends when the poller stops
	cancel  context.CancelFunc
	cursor  int64
	viewers []*viewer // viewers[0]'s session polls
	stopped bool
}

// run long-polls with the first viewer's session and hands each reply to
// every viewer, until the poller stops. A refusal that is that viewer's
// own ends that viewer, and the next call uses the next viewer's session;
// a host without the route or answering off the contract ends them all; a
// call that failed otherwise (the host unreachable, or busy with other
// fronts' holds, or that viewer's call erring) is retried after retryAfter
// with the next viewer's session, so one viewer cannot stall the others.
func (s *Streams) run(p *poller) {
	for {
		s.mu.Lock()
		if p.stopped {
			s.mu.Unlock()
			return
		}
		v, asked := p.viewers[0], p.cursor
		s.mu.Unlock()
		got, reason, transient := s.call(p.ctx, v.who, p.key, p.at.bench, asked, waitMS)
		transient = transient || reason == EndBusy
		s.mu.Lock()
		switch {
		case p.stopped:
		case transient:
			if len(p.viewers) > 1 && p.viewers[0] == v {
				p.viewers = append(p.viewers[1:], v)
			}
		case viewerOnly(reason):
			s.endLocked(p, v, reason)
		case reason != "":
			s.endAllLocked(p, reason)
		default:
			p.cursor = got.Cursor
			for _, w := range slices.Clone(p.viewers) {
				if !w.deliverLocked(asked, got) {
					s.removeLocked(p, w) // fell behind: dropped
				}
			}
		}
		stopped := p.stopped
		s.mu.Unlock()
		if stopped {
			return
		}
		if transient {
			select {
			case <-s.after(retryAfter):
			case <-p.ctx.Done():
			}
		}
	}
}

// checker makes v's own call every checkEvery while v streams; a refusal
// of v's session or grants ends v. Any other failed check is made again
// after retryAfter, and the stream fails closed: once v's last successful
// own call is staleAfter old, v gets no more bytes and ends unavailable.
// The age is the clock's waits between calls; each call is bounded by
// retryAfter, so a call that hangs counts as failed.
func (s *Streams) checker(ctx context.Context, p *poller, v *viewer) {
	var since time.Duration // waited since v's last successful own call
	wait := checkEvery
	for {
		select {
		case <-v.done:
			return
		case <-ctx.Done():
			return
		case <-s.after(wait):
		}
		since += wait
		s.mu.Lock()
		cursor := p.cursor // only the check matters, not the bytes
		s.mu.Unlock()
		call, cancel := context.WithTimeout(ctx, retryAfter)
		_, reason, transient := s.call(call, v.who, p.key, p.at.bench, cursor, 0)
		cancel()
		switch {
		case reason == "" && !transient:
			since, wait = 0, checkEvery
			continue
		case viewerOnly(reason):
		case since < staleAfter:
			wait = min(retryAfter, staleAfter-since)
			continue
		default:
			reason = EndUnavailable
		}
		s.mu.Lock()
		s.endLocked(p, v, reason)
		s.mu.Unlock()
		return
	}
}

// viewerOnly reports whether reason concerns one viewer's session or grants.
func viewerOnly(reason string) bool {
	return reason == EndRevoked || reason == EndBenchGone || reason == EndSignedOut
}

// call is one stream call with who's session: the reply, or the end reason
// it means, or transient for a host that could not answer now (unreachable,
// or its unavailable refusal). Forbidden is a session the host no longer
// has; not_found is a bench the viewer no longer sees, or one gone.
func (s *Streams) call(ctx context.Context, who webserver.Viewer, key, bench string, cursor int64, wait int) (webproto.Stream, string, bool) {
	body, err := json.Marshal(webproto.StreamRequest{Version: webproto.StreamVersion, Key: key, BenchID: bench, Cursor: cursor, WaitMS: wait})
	if err != nil {
		return webproto.Stream{}, EndUnavailable, false
	}
	status, reply, err := s.relay.Do(ctx, http.MethodPost, "/v2/web/stream", who.Handle, body)
	switch {
	case errors.Is(err, webserver.ErrSignInAgain), errors.Is(err, webserver.ErrRefused):
		return webproto.Stream{}, EndSignedOut, false
	case err != nil:
		return webproto.Stream{}, "", true
	}
	got, err := webproto.ParseStreamReply(reply, status)
	var refused *webproto.APIError
	switch {
	case err == nil && got.Cursor-got.Start != int64(len(got.Data)):
		log.Printf("web: stream: the host's reply does not span start to cursor")
		return webproto.Stream{}, EndUnavailable, false
	case err == nil:
		return got, "", false
	case !errors.As(err, &refused):
		// A host older than the stream route answers a bare 404.
		if status != http.StatusNotFound {
			log.Printf("web: stream: the host's reply is off the contract (%d)", status)
		}
		return webproto.Stream{}, EndUnavailable, false
	}
	switch refused.Code {
	case webproto.CodeForbidden:
		return webproto.Stream{}, EndSignedOut, false
	case webproto.CodeNotFound:
		return webproto.Stream{}, s.gone(ctx, who, key, bench), false
	case webproto.CodeBusy:
		return webproto.Stream{}, EndBusy, false
	case webproto.CodeUnavailable:
		return webproto.Stream{}, "", true
	}
	return webproto.Stream{}, EndUnavailable, false
}

// gone tells a bench that is gone from one the viewer no longer sees: the
// viewer's key now names another bench. Otherwise the two look the same.
func (s *Streams) gone(ctx context.Context, who webserver.Viewer, key, bench string) string {
	if id, status := s.viewers.Resolve(ctx, who, key); status == http.StatusOK && id != bench {
		return EndBenchGone
	}
	return EndRevoked
}

// endLocked ends v with reason and takes it off p.
func (s *Streams) endLocked(p *poller, v *viewer, reason string) {
	s.removeLocked(p, v)
	v.end(reason)
}

// endAllLocked ends every viewer of p with reason and stops p.
func (s *Streams) endAllLocked(p *poller, reason string) {
	for _, v := range p.viewers {
		v.end(reason)
	}
	p.viewers = nil
	s.stopLocked(p)
}

// removeLocked takes v off p, stopping p with its last viewer.
func (s *Streams) removeLocked(p *poller, v *viewer) {
	if i := slices.Index(p.viewers, v); i >= 0 {
		p.viewers = slices.Delete(p.viewers, i, i+1)
	}
	if len(p.viewers) == 0 {
		s.stopLocked(p)
	}
}

// stopLocked stops p: its call in flight is cancelled and its bench and
// host slot are free for the next viewer.
func (s *Streams) stopLocked(p *poller) {
	if p.stopped {
		return
	}
	p.stopped = true
	p.cancel()
	if s.pollers[p.at] == p {
		delete(s.pollers, p.at)
		if s.hosts[p.at.host]--; s.hosts[p.at.host] == 0 {
			delete(s.hosts, p.at.host)
		}
	}
}
