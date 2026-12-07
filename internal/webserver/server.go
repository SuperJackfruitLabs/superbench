// Package webserver is bench-web: the web front end's listener, its security
// headers and the relay to benchd's /v2/web/* socket routes. It decides no
// access and reads no bench files, state or keys; every data request goes to
// benchd with the viewer's web session handle, and benchd decides.
package webserver

import (
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webreach"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webseal"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webui"
)

// ErrOff is New's answer while the activation file leaves web off.
var ErrOff = errors.New("web is off")

// Config is what bench-web starts from.
type Config struct {
	// Socket is benchd's Unix socket.
	Socket string
	// Switches are the activation file's switches (activation.Load).
	Switches activation.Switches
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// ACMECache is the certificate cache with web_acme; "" is
	// webreach.CacheDir.
	ACMECache string
	// Relay replaces the relay to Socket (workspace mode); nil is NewRelay(Socket).
	// A Relay that is also a Front is a workspace front: it binds
	// Switches.WebAddress (loopback, plain HTTP) without the activation
	// rules, serves /h/<host>/… and has no key links.
	Relay Relayer
}

// Server is a bound listener and the handler it serves.
type Server struct {
	ln     net.Listener
	tls    *tls.Config
	relay  Relayer
	front  Front // workspace mode; nil standalone
	now    func() time.Time
	static fs.FS  // the page app: index.html and hashed assets; nil serves none
	style  string // the page app's stylesheet, which the server's own pages link

	address netip.AddrPort // web_address as configured, for redirect_uri
	public  string         // web_public_url: the origin when set
	proxy   bool           // behind a loopback proxy: the viewer is its X-Forwarded-For
	keys    bool           // listed keys are on: the sign-in page says how
	seal    webseal.Sealer // __Host-sb_login's in-memory key
	tokens  *http.Client   // issuers' token endpoints
	signins *signins

	// Outer, set before Serve, gets every request behind the security
	// headers and passes the routes what it does not serve itself.
	Outer func(routes http.Handler) http.Handler
}

// New checks the activation file's rules, loads the TLS files when they are
// set and binds web_address. With web off it returns ErrOff; a refusal is
// the activation error, and nothing is bound.
func New(c Config) (*Server, error) {
	cache := c.ACMECache
	if cache == "" {
		cache = webreach.CacheDir
	}
	front, _ := c.Relay.(Front)
	var (
		ln  net.Listener
		cfg *tls.Config
		err error
	)
	if front != nil {
		ln, err = bindLoopback(c.Switches.WebAddress)
	} else {
		ln, cfg, err = listen(c.Switches, cache)
	}
	if err != nil {
		return nil, err
	}
	seal, err := webseal.New()
	if err != nil {
		ln.Close()
		return nil, err
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	sw := c.Switches
	relay := c.Relay
	if relay == nil {
		relay = NewRelay(c.Socket)
	}
	return &Server{ln: ln, tls: cfg, relay: relay, front: front, now: now, static: webui.Dist(), style: webui.Stylesheet(webui.Dist()), address: sw.WebAddress,
		public: sw.WebPublicURL, proxy: front != nil || sw.WebPublicURL != "" && sw.WebAddress.Addr().Unmap().IsLoopback(),
		keys: sw.RemoteKeys, seal: seal, tokens: newTokenClient(), signins: newSignins()}, nil
}

// Addr is the bound address.
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// Handler is every route, behind the security headers. Paths are matched
// as sent: nothing is cleaned or redirected.
func (s *Server) Handler() http.Handler {
	var routes http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/healthz":
			healthz(w, r)
		case strings.HasPrefix(p, "/assets/"):
			s.asset(w, r)
		case p == "/signin":
			s.signin(w, r)
		case p == "/callback":
			s.callback(w, r)
		case s.front != nil && (p == "/key-login" || p == "/key-login.js"):
			notFound(w, r) // key links stay per host
		case p == "/key-login":
			s.keyLogin(w, r)
		case p == "/key-login.js":
			serveKeyLoginScript(w, r)
		case p == "/signout":
			s.signout(w, r)
		case p == "/" || strings.HasPrefix(p, "/k/") || strings.HasPrefix(p, "/api/") || s.front != nil && strings.HasPrefix(p, "/h/"):
			s.requireSession(http.HandlerFunc(s.app)).ServeHTTP(w, r)
		default:
			notFound(w, r)
		}
	})
	if s.Outer != nil {
		routes = s.Outer(routes)
	}
	return secure(strings.HasPrefix(s.origin(), "https://"), routes)
}

// Serve answers on the listener until ctx ends, then shuts down. It closes
// the listener either way.
func (s *Server) Serve(ctx context.Context) error {
	ln := s.ln
	if s.tls != nil {
		ln = tls.NewListener(ln, s.tls)
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		// Not cancelled by ctx: Shutdown lets calls in flight finish.
		BaseContext:                  func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
		DisableGeneralOptionsHandler: true,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := srv.Shutdown(stop)
	if served := <-done; !errors.Is(served, http.ErrServerClosed) {
		return served
	}
	return err
}

// healthz is GET /healthz: 200 "ok" while the process serves. It needs no
// session and says nothing about hosts, benchd or the issuer, so a probe in
// front of the listener learns only that bench-web is up.
func healthz(w http.ResponseWriter, r *http.Request) {
	if allow(w, r, http.MethodGet, http.MethodHead) {
		plain(w, http.StatusOK, "ok\n")
	}
}

func notFound(w http.ResponseWriter, _ *http.Request) { plain(w, http.StatusNotFound, "not found\n") }

func plain(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	w.Write([]byte(text))
}
