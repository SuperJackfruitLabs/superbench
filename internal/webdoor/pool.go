// Package webdoor is a workspace front's SSH client to each host's relay
// door: one pinned connection per host, authenticated with the front's
// relay key on the credential user, and one channel per request carrying
// the webproto.RelaySubsystem. A host whose key does not match its pinned
// fingerprint is refused before anything is sent to it; there is no trust
// on first use.
package webdoor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

const (
	// MaxChannels bounds one host's concurrent requests, as the host bounds
	// one relay connection's channels. A request past it waits for a slot
	// within its request timeout.
	MaxChannels = 16
	// BackoffMin and BackoffMax bound the wait before a host that failed to
	// connect is dialled again; the wait doubles with each failure in a row.
	BackoffMin = 5 * time.Second
	BackoffMax = 60 * time.Second
)

// The connect and request timeouts; tests shorten them.
var (
	connectTimeout = 5 * time.Second
	requestTimeout = 10 * time.Second
)

var (
	// ErrUnreachable is a host that could not be reached or did not answer
	// in time, or one that is waiting out its reconnect backoff.
	ErrUnreachable = errors.New("webdoor: host unreachable")
	// ErrHostKey is a host whose key does not match its pinned fingerprint.
	ErrHostKey = errors.New("webdoor: host key does not match the pinned key")
	// ErrUnknownHost names a host the pool was not given.
	ErrUnknownHost = errors.New("webdoor: unknown host")
)

// Host is one host's door: Door is its ip:port and HostKey the pinned
// SHA256 fingerprint of its host key ("SHA256:…").
type Host struct {
	Name, Door string
	HostKey    string
}

// Pool holds one connection per host, dialled on first need and reused by
// every request until it ends.
type Pool struct {
	signer ssh.Signer
	now    func() time.Time
	hosts  map[string]*host

	mu     sync.Mutex
	closed bool
}

// host is one host's connection state; mu guards everything below it.
type host struct {
	Host
	slots chan struct{} // MaxChannels request slots

	mu       sync.Mutex
	client   *ssh.Client   // nil while not connected
	dialing  chan struct{} // closed when the dial in progress ends
	failures int           // failed dials in a row
	retryAt  time.Time     // no dial before this while failures > 0
	lastErr  error         // the last dial's error, returned during backoff
}

// New is a pool for hosts that authenticates with signer; now is the clock
// the reconnect backoff reads (time.Now when nil).
func New(signer ssh.Signer, hosts []Host, now func() time.Time) *Pool {
	if now == nil {
		now = time.Now
	}
	p := &Pool{signer: signer, now: now, hosts: make(map[string]*host, len(hosts))}
	for _, h := range hosts {
		p.hosts[h.Name] = &host{Host: h, slots: make(chan struct{}, MaxChannels)}
	}
	return p
}

// Do sends req to the named host on a channel of its own and returns the
// host's reply. It waits for a channel slot, the connection and the reply
// within the request timeout. A host in reconnect backoff fails at once.
func (p *Pool) Do(ctx context.Context, name string, req webproto.RelayRequest) (webproto.RelayReply, error) {
	h, ok := p.hosts[name]
	if !ok {
		return webproto.RelayReply{}, ErrUnknownHost
	}
	var msg bytes.Buffer
	if err := webproto.WriteRelayRequest(&msg, req); err != nil {
		return webproto.RelayReply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
	case <-ctx.Done():
		return webproto.RelayReply{}, fmt.Errorf("%w: no free channel", ErrUnreachable)
	}
	defer func() { <-h.slots }()
	c, err := p.connect(ctx, h)
	if err != nil {
		return webproto.RelayReply{}, err
	}
	reply, err := h.exchange(ctx, c, msg.Bytes())
	if errors.Is(err, errGone) {
		// The connection ended before the request went out: once more on
		// a new one.
		h.drop(c)
		_ = c.Close()
		if c, err = p.connect(ctx, h); err != nil {
			return webproto.RelayReply{}, err
		}
		reply, err = h.exchange(ctx, c, msg.Bytes())
	}
	return reply, err
}

// connect returns the host's connection, dialling it if there is none. One
// dial runs at a time per host; concurrent requests wait for its outcome.
// A failed dial starts or extends the backoff, during which connect fails
// at once with the failed dial's error.
func (p *Pool) connect(ctx context.Context, h *host) (*ssh.Client, error) {
	for {
		if p.isClosed() {
			return nil, fmt.Errorf("%w: pool closed", ErrUnreachable)
		}
		h.mu.Lock()
		if h.client != nil {
			c := h.client
			h.mu.Unlock()
			return c, nil
		}
		if h.dialing == nil {
			if h.failures > 0 && p.now().Before(h.retryAt) {
				err := h.lastErr
				h.mu.Unlock()
				return nil, err
			}
			h.dialing = make(chan struct{})
			go p.dial(h, h.dialing)
		}
		wait := h.dialing
		h.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: connect timed out", ErrUnreachable)
		}
		h.mu.Lock()
		c, err := h.client, h.lastErr
		h.mu.Unlock()
		if c != nil {
			continue // returned above, unless already gone
		}
		if err == nil {
			err = errGone // connected, then closed before this request
		}
		return nil, err
	}
}

// dial connects the host once, detached from any one request, and records
// the outcome: the connection, or a failure and the next backoff.
func (p *Pool) dial(h *host, done chan struct{}) {
	c, err := dialHost(h.Host, p.signer)
	h.mu.Lock()
	defer h.mu.Unlock()
	defer close(done)
	h.dialing = nil
	if err == nil && p.isClosed() {
		_ = c.Close()
		err = fmt.Errorf("%w: pool closed", ErrUnreachable)
	}
	if err != nil {
		h.failures++
		h.retryAt = p.now().Add(backoff(h.failures))
		h.lastErr = err
		return
	}
	h.client, h.failures, h.lastErr = c, 0, nil
	go func() {
		_ = c.Wait()
		h.drop(c)
	}()
}

// backoff is the wait after n failed dials in a row.
func backoff(n int) time.Duration {
	d := BackoffMin
	for i := 1; i < n && d < BackoffMax; i++ {
		d *= 2
	}
	return min(d, BackoffMax)
}

// drop forgets c if it is still the host's connection; the next request
// dials again.
func (h *host) drop(c *ssh.Client) {
	h.mu.Lock()
	if h.client == c {
		h.client = nil
	}
	h.mu.Unlock()
}

func (p *Pool) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// Close closes every connection; Do fails afterwards.
func (p *Pool) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	for _, h := range p.hosts {
		h.mu.Lock()
		c := h.client
		h.client = nil
		h.mu.Unlock()
		if c != nil {
			_ = c.Close()
		}
	}
	return nil
}
