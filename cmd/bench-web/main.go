// bench-web serves SuperBench web: it binds web_address from the activation
// file and relays every data request to benchd's /v2/web/* socket routes
// with the viewer's web session. It decides no access, holds no grants and
// reads no bench files. It refuses to run as root or as the superbench user;
// with web off it exits 0 at once.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"syscall"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webfront"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

func main() {
	os.Exit(run(os.Args, env{uid: os.Getuid(), euid: os.Geteuid(), lookup: user.Lookup, load: activation.Load, workspace: webfront.Load, stderr: os.Stderr}))
}

// env is what run reads from the process, replaceable in tests.
type env struct {
	uid, euid int
	lookup    func(string) (*user.User, error)
	load      func() (activation.Switches, error)
	workspace func() (webfront.Config, error) // nil or fs.ErrNotExist: standalone
	stderr    io.Writer
}

func run(args []string, e env) int {
	flags := flag.NewFlagSet("bench-web", flag.ContinueOnError)
	flags.SetOutput(e.stderr)
	socket := flags.String("socket", "/run/superbench/benchd.sock", "benchd's Unix socket")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(e.stderr, "bench-web: unexpected arguments")
		return 2
	}
	if !filepath.IsAbs(*socket) || filepath.Clean(*socket) != *socket {
		fmt.Fprintln(e.stderr, "bench-web: --socket must be an absolute, clean path")
		return 2
	}
	if err := webserver.RefuseUser(e.uid, e.euid, e.lookup); err != nil {
		fmt.Fprintln(e.stderr, err)
		return 1
	}
	// A workspace config file selects workspace mode: the activation file's
	// web keys are not read and the local socket is never dialled.
	if e.workspace != nil {
		cfg, err := e.workspace()
		if err == nil {
			return serveWorkspace(cfg, e)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintln(e.stderr, "bench-web:", err)
			return 1
		}
	}
	// Activation comes only from the fixed root-owned file, as for benchd.
	switches, err := e.load()
	if err != nil {
		fmt.Fprintf(e.stderr, "bench-web: %s: %v\n", activation.FixedPath, err)
		return 1
	}
	s, err := webserver.New(webserver.Config{Socket: *socket, Switches: switches})
	if errors.Is(err, webserver.ErrOff) {
		fmt.Fprintln(e.stderr, "bench-web: web is off")
		return 0
	}
	return serve(s, err, e)
}

// serveWorkspace serves workspace mode: plain HTTP on the config's loopback
// listen address in proxy mode, every host reached through its door. On
// stopping it ends the viewers' host sessions, within webfront.EndWithin.
func serveWorkspace(cfg webfront.Config, e env) int {
	wc := cfg.Server()
	s, err := webserver.New(wc)
	if err == nil {
		fmt.Fprintf(e.stderr, "bench-web: workspace %s: %d hosts\n", cfg.Workspace, len(cfg.Hosts))
	}
	code := serve(s, err, e)
	if front, ok := wc.Relay.(*webfront.Sessions); ok && err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), webfront.EndWithin)
		front.EndAll(ctx)
		cancel()
	}
	return code
}

// serve answers until SIGINT or SIGTERM; err is New's.
func serve(s *webserver.Server, err error, e env) int {
	if err != nil {
		fmt.Fprintln(e.stderr, "bench-web:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(e.stderr, "bench-web: serving on %s\n", s.Addr())
	if err := s.Serve(ctx); err != nil {
		fmt.Fprintln(e.stderr, "bench-web:", err)
		return 1
	}
	return 0
}
