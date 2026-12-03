package remotecli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"runtime"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// openURL opens a web sign-in link in the browser; tests replace it.
var openURL = func(ctx context.Context, u string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.CommandContext(ctx, opener, u).Run()
}

// webLogin is `bench web-login`: it asks the SSH door, with a listed key, for
// a one-time web sign-in link valid for 60 seconds, prints it and, with
// --open, opens it in the browser. Only a well-formed sign-in link is printed
// or opened.
func webLogin(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := flag.NewFlagSet("web-login", flag.ContinueOnError)
	f.SetOutput(stderr)
	door := f.String("door", "", "the SSH door at HOST:PORT (required)")
	identity := f.String("identity", "", "the listed key's private key file (required)")
	knownHosts := f.String("known-hosts", "", "known_hosts file naming the door's host key (required)")
	open := f.Bool("open", false, "open the link in the browser")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *door == "" || f.NArg() != 0 {
		return errors.New("usage: bench web-login --door HOST:PORT --identity FILE --known-hosts FILE [--open]")
	}
	host, port, err := doorAddress(*door)
	if err != nil {
		return errors.New("--door must be HOST:PORT")
	}
	if *knownHosts == "" {
		return errors.New("--known-hosts is required: ssh must check the door's host key")
	}
	if err := checkPrivateKey(*identity); err != nil {
		return err
	}
	raw, readErr, waitErr := askDoor(ctx, host, port, *identity, *knownHosts, nil, stderr, remoteproto.DoorWebLogin)
	if raw == nil {
		return readErr
	}
	w, err := remoteproto.ParseWebLoginReply(raw)
	var api *remoteproto.APIError
	switch {
	case errors.As(err, &api):
		return fmt.Errorf("web sign-in refused: %s", api)
	case err != nil && waitErr != nil:
		return fmt.Errorf("ssh failed: %v", waitErr)
	case err != nil || readErr != nil:
		return errors.New("the SSH door's reply was not a web sign-in link")
	case waitErr != nil:
		return fmt.Errorf("ssh failed: %v", waitErr)
	}
	if _, err := fmt.Fprintln(stdout, w.URL); err != nil {
		return err
	}
	if *open {
		if err := openURL(ctx, w.URL); err != nil {
			return fmt.Errorf("cannot open the browser: %v", err)
		}
	}
	return nil
}
