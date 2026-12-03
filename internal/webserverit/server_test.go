package webserverit

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os/user"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	. "forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

// webOn is a valid web setup on loopback (plain HTTP allowed there).
func webOn(addr string) activation.Switches {
	return activation.Switches{FreshPayload: true, Cancellation: true, RemoteAccess: true,
		RemoteFleetAddress: netip.MustParseAddrPort("100.64.0.7:2222"), RemoteWatchers: true, RemoteKeys: true,
		Web: true, WebAddress: netip.MustParseAddrPort(addr)}
}

// serve starts s and stops it when the test ends.
func serve(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
}

func checkHeaders(t *testing.T, what string, h http.Header, cache string) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy": "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           cache,
	}
	for name, value := range want {
		if got := h.Values(name); len(got) != 1 || got[0] != value {
			t.Errorf("%s: %s = %q, want %q", what, name, got, value)
		}
	}
}

func TestRefusesRootAndServiceUser(t *testing.T) {
	service := func(name string) (*user.User, error) {
		if name != "superbench" {
			t.Fatalf("looked up %q", name)
		}
		return &user.User{Uid: "991", Username: "superbench"}, nil
	}
	missing := func(name string) (*user.User, error) { return nil, user.UnknownUserError(name) }
	broken := func(string) (*user.User, error) { return nil, errors.New("passwd unreadable") }
	cases := []struct {
		name      string
		uid, euid int
		lookup    func(string) (*user.User, error)
		refused   bool
	}{
		{"root", 0, 0, service, true},
		{"euid root", 1000, 0, service, true},
		{"uid root", 0, 1000, service, true},
		{"service user", 991, 991, service, true},
		{"service euid", 1000, 991, service, true},
		{"web user", 1000, 1000, service, false},
		{"no service user, root", 0, 0, missing, true},
		{"no service user", 991, 991, missing, false},
		{"lookup fails", 1000, 1000, broken, true},
	}
	for _, tc := range cases {
		err := RefuseUser(tc.uid, tc.euid, tc.lookup)
		if (err != nil) != tc.refused {
			t.Errorf("%s: %v, want refused %v", tc.name, err, tc.refused)
		}
	}
}

// TestOptionsStarCarriesHeaders: "OPTIONS *" reaches the handler (no
// general OPTIONS reply without the security headers).
func TestOptionsStarCarriesHeaders(t *testing.T) {
	s, err := New(Config{Socket: "/nonexistent", Switches: webOn("127.0.0.1:0")})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, s)
	conn, err := net.Dial("tcp", s.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("OPTIONS * HTTP/1.1\r\nHost: bench\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("OPTIONS *: %d", resp.StatusCode)
	}
	checkHeaders(t, "OPTIONS *", resp.Header, "no-store")
}
