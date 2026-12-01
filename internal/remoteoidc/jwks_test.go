package remoteoidc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
)

// jwksServer serves a JWK Set at every path and counts requests.
type jwksServer struct {
	*httptest.Server
	hits   atomic.Int32
	mu     sync.Mutex
	body   string
	status int
	gate   chan struct{} // when set, each request waits for it to close
}

func newJWKSServer(t *testing.T, body string) *jwksServer {
	s := &jwksServer{body: body, status: http.StatusOK}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.hits.Add(1)
		s.mu.Lock()
		body, status, gate := s.body, s.status, s.gate
		s.mu.Unlock()
		if gate != nil {
			<-gate
		}
		w.Header().Set("Content-Type", "application/jwk-set+json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *jwksServer) set(body string, status int) {
	s.mu.Lock()
	s.body, s.status = body, status
	s.mu.Unlock()
}

func jwksBody(keys ...testKey) string {
	var parts []string
	for _, k := range keys {
		parts = append(parts, jwkJSON(k))
	}
	return `{"keys":[` + strings.Join(parts, ",") + `]}`
}

func uriIssuer(name, uri string) remotepolicy.Issuer {
	return remotepolicy.Issuer{Name: name, Issuer: "https://" + name + ".example", Audience: acmeAud, JWKSURI: uri, MaxTokenSeconds: 900}
}

func newSource(client *http.Client) (*Source, *clock) {
	c := &clock{testNow}
	return &Source{Client: client, Now: c.now}, c
}

func kids(keys []JWK) string {
	var out []string
	for _, k := range keys {
		out = append(out, k.Kid)
	}
	return strings.Join(out, ",")
}

// mustKeys asks for kid and checks the kids returned and the server's count.
func mustKeys(t *testing.T, s *Source, iss remotepolicy.Issuer, kid, want string, srv *jwksServer, hits int32) {
	t.Helper()
	keys, err := s.Keys(context.Background(), iss, kid)
	if err != nil || kids(keys) != want || srv.hits.Load() != hits {
		t.Fatalf("Keys(%s) = %q, %v after %d fetches; want %q after %d", iss.Name, kids(keys), err, srv.hits.Load(), want, hits)
	}
}

func TestJWKSFetchAndCache(t *testing.T) {
	f := fixtureOnce()
	srv := newJWKSServer(t, jwksBody(f.ed, f.ec))
	s, c := newSource(srv.Client())
	a, b := uriIssuer("a", srv.URL+"/a"), uriIssuer("b", srv.URL+"/b")
	if st := s.Status("a"); st != (Status{}) {
		t.Fatalf("status before any fetch = %+v", st)
	}
	mustKeys(t, s, a, "ed1", "ed1,ec1", srv, 1)
	mustKeys(t, s, a, "", "ed1,ec1", srv, 1)
	c.unix += 600 // ten minutes: still fresh
	mustKeys(t, s, a, "ec1", "ed1,ec1", srv, 1)
	if st := s.Status("a"); st != (Status{LastFetched: "2027-01-15T08:00:00Z", Keys: 2}) {
		t.Fatalf("status = %+v", st)
	}
	c.unix++
	mustKeys(t, s, a, "ed1", "ed1,ec1", srv, 2)
	mustKeys(t, s, b, "ed1", "ed1,ec1", srv, 3) // a second issuer has its own cache
	if st := s.Status("a"); st.LastFetched != "2027-01-15T08:10:01Z" {
		t.Fatalf("status after refetch = %+v", st)
	}

	// Concurrent callers share one fetch.
	gate := make(chan struct{})
	srv.mu.Lock()
	srv.gate = gate
	srv.mu.Unlock()
	cc := uriIssuer("c", srv.URL+"/c")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if keys, err := s.Keys(context.Background(), cc, "ed1"); err != nil || len(keys) != 2 {
				t.Errorf("concurrent Keys = %d keys, %v", len(keys), err)
			}
		}()
	}
	for srv.hits.Load() < 4 {
		time.Sleep(time.Millisecond)
	}
	close(gate)
	wg.Wait()
	if n := srv.hits.Load(); n != 4 {
		t.Fatalf("8 concurrent callers made %d fetches, want 1", n-3)
	}
}

func TestJWKSUnknownKidRefetchLimited(t *testing.T) {
	f := fixtureOnce()
	srv := newJWKSServer(t, jwksBody(f.ed))
	s, c := newSource(srv.Client())
	a := uriIssuer("a", srv.URL)
	mustKeys(t, s, a, "ed1", "ed1", srv, 1)
	srv.set(jwksBody(f.ed, f.ed2), http.StatusOK) // the issuer rotates in ed2
	c.unix += 10
	mustKeys(t, s, a, "ed2", "ed1", srv, 1) // within 30 s of the fetch: no refetch
	c.unix += 20
	mustKeys(t, s, a, "ed2", "ed1,ed2", srv, 2) // 30 s on: refetched
	mustKeys(t, s, a, "ed2", "ed1,ed2", srv, 2)
	c.unix += 29
	mustKeys(t, s, a, "nope", "ed1,ed2", srv, 2) // another unknown kid within 30 s
	c.unix++
	mustKeys(t, s, a, "nope", "ed1,ed2", srv, 3)
}

func TestJWKSLastGoodSet(t *testing.T) {
	f := fixtureOnce()
	srv := newJWKSServer(t, jwksBody(f.ed))
	s, c := newSource(srv.Client())
	a := uriIssuer("a", srv.URL+"/jwks?tenant=t-secret")
	mustKeys(t, s, a, "ed1", "ed1", srv, 1)
	srv.set(`{"error":"body-secret"}`, http.StatusInternalServerError)
	c.unix += 601
	mustKeys(t, s, a, "ed1", "ed1", srv, 2) // stale and failing: the last good set
	if st := s.Status("a"); st != (Status{LastFetched: "2027-01-15T08:00:00Z", Keys: 1, LastError: FetchStatus}) {
		t.Fatalf("status = %+v", st)
	}
	c.unix = testNow + 24*3600
	mustKeys(t, s, a, "ed1", "ed1", srv, 3) // exactly 24 h old: still served
	c.unix++
	_, err := s.Keys(context.Background(), a, "kid-secret") // within 30 s: no fetch, set too old
	if !errors.Is(err, ErrUnavailable) || srv.hits.Load() != 3 {
		t.Fatalf("after 24 h: %v after %d fetches", err, srv.hits.Load())
	}
	for _, secret := range []string{"t-secret", "body-secret", "kid-secret", srv.URL} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q holds %q", err, secret)
		}
	}
	srv.set(jwksBody(f.ed2), http.StatusOK)
	c.unix += 30
	mustKeys(t, s, a, "ed2", "ed2", srv, 4)
	if st := s.Status("a"); st.LastError != "" || st.Keys != 1 {
		t.Fatalf("status after recovery = %+v", st)
	}
	// An issuer never reached has nothing to serve.
	srv.set("", http.StatusServiceUnavailable)
	if _, err := s.Keys(context.Background(), uriIssuer("b", srv.URL), ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("never fetched: %v", err)
	}
}

func TestJWKSFetchRefusals(t *testing.T) {
	f := fixtureOnce()
	good := jwksBody(f.ed)
	var redirected atomic.Int32
	mux := http.NewServeMux()
	reply := func(ctype string, status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", ctype)
			w.WriteHeader(status)
			io.WriteString(w, body)
		}
	}
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/target", http.StatusFound) })
	mux.HandleFunc("/target", func(http.ResponseWriter, *http.Request) { redirected.Add(1) })
	mux.HandleFunc("/large", reply("application/json", 200, good+strings.Repeat(" ", MaxJWKS+1-len(good))))
	mux.HandleFunc("/max", reply("application/json", 200, good+strings.Repeat(" ", MaxJWKS-len(good))))
	mux.HandleFunc("/html", reply("text/html", 200, good))
	mux.HandleFunc("/charset", reply("application/json; charset=utf-8", 200, good))
	mux.HandleFunc("/missing", reply("application/json", 404, good))
	mux.HandleFunc("/parse", reply("application/json", 200, `{"keys":[]}`))
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	for _, tc := range []struct{ path, class string }{
		{"/redirect", FetchRedirect}, {"/large", FetchTooLarge}, {"/max", ""}, {"/html", FetchContentType},
		{"/charset", ""}, {"/missing", FetchStatus}, {"/parse", FetchParse}, {"/slow", FetchNetwork},
	} {
		s, _ := newSource(srv.Client())
		s.timeout = 100 * time.Millisecond
		keys, err := s.Keys(context.Background(), uriIssuer("a", srv.URL+tc.path), "")
		if st := s.Status("a"); st.LastError != tc.class || (tc.class == "") != (err == nil) {
			t.Errorf("%s: %d keys, %v, status %+v; want class %q", tc.path, len(keys), err, st, tc.class)
		}
		if err != nil && !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v is not ErrUnavailable", tc.path, err)
		}
	}
	if redirected.Load() != 0 {
		t.Fatal("the redirect was followed")
	}

	// The injected client's proxy is ignored.
	client := srv.Client()
	client.Transport.(*http.Transport).Proxy = func(*http.Request) (*url.URL, error) {
		t.Error("proxy consulted")
		return url.Parse("http://127.0.0.1:1")
	}
	s, _ := newSource(client)
	if _, err := s.Keys(context.Background(), uriIssuer("a", srv.URL+"/charset"), ""); err != nil {
		t.Fatalf("with a proxy configured: %v", err)
	}

	// Plain http is never dialed, by Keys or by the guarded client itself.
	var plain atomic.Int32
	httpSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { plain.Add(1) }))
	defer httpSrv.Close()
	if _, err := s.Keys(context.Background(), uriIssuer("h", httpSrv.URL), ""); !errors.Is(err, ErrUnavailable) || s.Status("h").LastError != FetchNetwork {
		t.Fatalf("http jwks_uri: %v", err)
	}
	if resp, err := s.client().Get(httpSrv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("guarded client fetched over http")
	}
	if plain.Load() != 0 {
		t.Fatal("an http server was dialed")
	}
}

type failTransport struct{ t *testing.T }

func (f failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	f.t.Error("inline issuer used the network")
	return nil, errors.New("no network")
}

func TestJWKSInlineNoNetwork(t *testing.T) {
	f := fixtureOnce()
	s, _ := newSource(&http.Client{Transport: failTransport{t}})
	acme, _ := f.policy.ByIssuerName("acme")
	for range 2 {
		keys, err := s.Keys(context.Background(), acme, "unknown")
		if err != nil || kids(keys) != "ed1,ec1,rsa1" {
			t.Fatalf("inline Keys = %q, %v", kids(keys), err)
		}
	}
	if st := s.Status("acme"); st != (Status{Keys: 3}) {
		t.Fatalf("inline status = %+v", st)
	}
	s.Retain(f.policy)
	if st := s.Status("other"); st != (Status{Keys: 1}) {
		t.Fatalf("inline status after Retain = %+v", st)
	}
}

func TestRetainKeepsUnchanged(t *testing.T) {
	f := fixtureOnce()
	srv := newJWKSServer(t, jwksBody(f.ed))
	s, _ := newSource(srv.Client())
	a, b, gone := uriIssuer("a", srv.URL+"/a"), uriIssuer("b", srv.URL+"/b"), uriIssuer("gone", srv.URL+"/g")
	for _, iss := range []remotepolicy.Issuer{a, b, gone} {
		if _, err := s.Keys(context.Background(), iss, ""); err != nil {
			t.Fatal(err)
		}
	}
	b2 := uriIssuer("b", srv.URL+"/b2")
	a.Rules = []remotepolicy.Rule{{}} // a rule change keeps the cache; only jwks_uri counts
	s.Retain(remotepolicy.Policy{Issuers: []remotepolicy.Issuer{a, b2}})
	if s.Status("a").Keys != 1 || s.Status("b") != (Status{}) || s.Status("gone") != (Status{}) {
		t.Fatalf("after Retain: a %+v, b %+v, gone %+v", s.Status("a"), s.Status("b"), s.Status("gone"))
	}
	mustKeys(t, s, a, "ed1", "ed1", srv, 3)
	mustKeys(t, s, b2, "ed1", "ed1", srv, 4)
	s.Retain(remotepolicy.Policy{})
	if s.Status("a") != (Status{}) {
		t.Fatal("Retain of an empty policy kept a")
	}
}
