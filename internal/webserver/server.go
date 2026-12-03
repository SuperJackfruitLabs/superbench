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
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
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
}

// Server is a bound listener and the handler it serves.
type Server struct {
	ln     net.Listener
	tls    *tls.Config
	relay  Relay
	now    func() time.Time
	static fs.FS // hashed page assets; nil serves none
}

// New checks the activation file's rules, loads the TLS files when they are
// set and binds web_address. With web off it returns ErrOff; a refusal is
// the activation error, and nothing is bound.
func New(c Config) (*Server, error) {
	ln, cfg, err := listen(c.Switches)
	if err != nil {
		return nil, err
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	return &Server{ln: ln, tls: cfg, relay: NewRelay(c.Socket), now: now}, nil
}

// Addr is the bound address.
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// Handler is every route, behind the security headers. Paths are matched
// as sent: nothing is cleaned or redirected.
func (s *Server) Handler() http.Handler {
	return secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			s.asset(w, r)
		default:
			notFound(w, r)
		}
	}))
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
		BaseContext:       func(net.Listener) context.Context { return ctx },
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

func notFound(w http.ResponseWriter, _ *http.Request) { plain(w, http.StatusNotFound, "not found\n") }

func plain(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	w.Write([]byte(text))
}
