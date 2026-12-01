package remoteoidc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// Ruling 6 bounds on a jwks_uri key set.
const (
	jwksFresh   = 10 * time.Minute // a fetched set is used without refetching
	jwksRefetch = 30 * time.Second // at most one fetch attempt per issuer
	jwksStale   = 24 * time.Hour   // the last good set is served this long
	jwksTimeout = 5 * time.Second  // one whole fetch, connect to last byte
)

// Fetch failure classes, the only detail Status and errors carry.
const (
	FetchNetwork     = "network"
	FetchStatus      = "status"
	FetchTooLarge    = "too_large"
	FetchRedirect    = "redirect"
	FetchContentType = "content_type"
	FetchParse       = "parse"
)

var errRedirect = errors.New("redirect refused")

// Source supplies an issuer's keys to the Verifier: the policy's inline set,
// or the set at jwks_uri, fetched lazily (never at start) and cached per
// Ruling 6. A redirect, a non-https URL, a proxy, a body over MaxJWKS or a
// fetch over 5 s fail, whatever Client is set. Client and Now are set before
// first use; Client nil uses system roots and TLS 1.2 or later. It is safe for
// concurrent use.
type Source struct {
	Client *http.Client
	Now    func() time.Time

	timeout time.Duration // tests shorten jwksTimeout

	mu      sync.Mutex
	guarded *http.Client
	inline  map[string][]JWK      // parsed inline sets by their compact bytes
	issuers map[string]*jwksEntry // by issuer name
}

type jwksEntry struct {
	uri     string // "" for an inline issuer
	keys    []JWK
	got     time.Time     // when keys were fetched; zero when inline or never
	tried   time.Time     // the last fetch attempt
	lastErr string        // class of the last attempt, "" after a success
	flight  chan struct{} // closed when the fetch in progress ends
}

// Status is an issuer's key set as `remote-policy show` reports it.
// LastFetched is when the current set was fetched (RFC 3339 UTC, "" when
// inline or never fetched), Keys its usable key count, LastError the class of
// the last failed attempt ("" after a success).
type Status struct {
	LastFetched string
	Keys        int
	LastError   string
}

// Keys returns iss's keys for a token naming kid. An inline set is parsed
// once. A fetched set is reused while fresh and holding kid; otherwise it is
// refetched, at most once per 30 s, and a failed fetch serves the last good
// set up to 24 h old. Concurrent callers share one fetch. Errors are
// ErrUnavailable and never hold the kid, the URL or the response.
func (s *Source) Keys(ctx context.Context, iss remotepolicy.Issuer, kid string) ([]JWK, error) {
	if iss.JWKS != nil {
		s.lock()
		defer s.mu.Unlock()
		e := s.inlineLocked(iss)
		if e.keys == nil {
			return nil, fmt.Errorf("%w: issuer %s: inline key set does not parse", ErrUnavailable, iss.Name)
		}
		return e.keys, nil
	}
	for {
		s.lock()
		e := s.issuers[iss.Name]
		if e == nil || e.uri != iss.JWKSURI {
			e = &jwksEntry{uri: iss.JWKSURI}
			s.issuers[iss.Name] = e
		}
		now := s.now()
		if e.keys != nil && now.Sub(e.got) <= jwksFresh && (kid == "" || hasKid(e.keys, kid)) {
			s.mu.Unlock()
			return e.keys, nil
		}
		if f := e.flight; f != nil {
			s.mu.Unlock()
			select {
			case <-f:
				continue // judged again against what the shared fetch left
			case <-ctx.Done():
				return nil, fmt.Errorf("%w: issuer %s: %s", ErrUnavailable, iss.Name, FetchNetwork)
			}
		}
		if e.tried.IsZero() || now.Sub(e.tried) >= jwksRefetch {
			done := make(chan struct{})
			e.flight, e.tried = done, now
			s.mu.Unlock()
			keys, class := s.fetch(ctx, iss.JWKSURI)
			s.mu.Lock()
			e.flight = nil
			close(done)
			if e.lastErr = class; class == "" {
				e.keys, e.got = keys, s.now()
			}
		}
		keys, err := e.serve(iss.Name, s.now())
		s.mu.Unlock()
		return keys, err
	}
}

// serve is the entry's set while the last good one is at most 24 h old.
func (e *jwksEntry) serve(name string, now time.Time) ([]JWK, error) {
	if e.keys != nil && now.Sub(e.got) <= jwksStale {
		return e.keys, nil
	}
	why := e.lastErr
	if why == "" {
		why = "no key set"
	}
	return nil, fmt.Errorf("%w: issuer %s: %s", ErrUnavailable, name, why)
}

// Status reports issuer name's key set; the zero Status when it has none yet.
func (s *Source) Status(name string) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.issuers[name]
	if e == nil {
		return Status{}
	}
	st := Status{Keys: len(e.keys), LastError: e.lastErr}
	if !e.got.IsZero() {
		st.LastFetched = e.got.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	return st
}

// Retain keeps the caches of p's issuers whose jwks_uri is unchanged and drops
// the rest. Inline issuers are parsed now, so Status reports their key count.
func (s *Source) Retain(p remotepolicy.Policy) {
	s.lock()
	defer s.mu.Unlock()
	old, oldInline := s.issuers, s.inline
	s.issuers, s.inline = map[string]*jwksEntry{}, map[string][]JWK{}
	for _, iss := range p.Issuers {
		if iss.JWKS != nil {
			if keys, ok := oldInline[string(iss.JWKS)]; ok {
				s.inline[string(iss.JWKS)] = keys
			}
			s.inlineLocked(iss)
		} else if e := old[iss.Name]; e != nil && e.uri == iss.JWKSURI {
			s.issuers[iss.Name] = e
		}
	}
}

// inlineLocked returns iss's inline entry, parsing its set once per content.
func (s *Source) inlineLocked(iss remotepolicy.Issuer) *jwksEntry {
	keys, ok := s.inline[string(iss.JWKS)]
	if !ok {
		keys, _ = ParseJWKS(iss.JWKS) // CheckPolicy refused a bad set at load
		s.inline[string(iss.JWKS)] = keys
	}
	e := &jwksEntry{keys: keys}
	s.issuers[iss.Name] = e
	return e
}

// lock takes mu, making the maps on first use.
func (s *Source) lock() {
	s.mu.Lock()
	if s.issuers == nil {
		s.issuers, s.inline = map[string]*jwksEntry{}, map[string][]JWK{}
	}
}

func (s *Source) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func hasKid(keys []JWK, kid string) bool {
	for _, k := range keys {
		if k.Kid == kid {
			return true
		}
	}
	return false
}

// fetch GETs a JWK Set from an https URL and returns its keys, or the class
// of the failure.
func (s *Source) fetch(ctx context.Context, uri string) ([]JWK, string) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, FetchNetwork // never dialed
	}
	timeout := s.timeout
	if timeout <= 0 {
		timeout = jwksTimeout
	}
	// One caller's cancellation must not fail the fetch others share.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, FetchNetwork
	}
	req.Header.Set("Accept", "application/jwk-set+json, application/json")
	resp, err := s.client().Do(req)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return nil, FetchRedirect
		}
		return nil, FetchNetwork
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, FetchStatus
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" && media != "application/jwk-set+json" {
		return nil, FetchContentType
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxJWKS+1))
	switch {
	case err != nil:
		return nil, FetchNetwork
	case len(body) > MaxJWKS:
		return nil, FetchTooLarge
	}
	keys, err := ParseJWKS(body)
	if err != nil {
		return nil, FetchParse
	}
	return keys, ""
}

// client is Client, or the default, with the fetch policy imposed: no
// redirects, no cookie jar, no proxy and only https GETs on the wire.
func (s *Source) client() *http.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guarded == nil {
		base := s.Client
		if base == nil {
			base = defaultJWKSClient()
		}
		c := *base
		rt := c.Transport
		if rt == nil {
			rt = http.DefaultTransport
		}
		if t, ok := rt.(*http.Transport); ok {
			t = t.Clone()
			t.Proxy = nil
			rt = t
		}
		c.Transport = httpsGetOnly{rt}
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
		c.Jar = nil
		s.guarded = &c
	}
	return s.guarded
}

func defaultJWKSClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:            (&net.Dialer{Timeout: jwksTimeout}).DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12}, // nil RootCAs: system roots
		TLSHandshakeTimeout:    jwksTimeout,
		ResponseHeaderTimeout:  jwksTimeout,
		MaxResponseHeaderBytes: 16 << 10,
	}}
}

// httpsGetOnly refuses any request but an https GET before it reaches the
// network, whichever transport sits below.
type httpsGetOnly struct{ next http.RoundTripper }

func (h httpsGetOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.Method != http.MethodGet {
		return nil, errors.New("only https GET")
	}
	return h.next.RoundTrip(r)
}
