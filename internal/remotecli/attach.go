package remotecli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/client"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// attachSubsystem is the host's read-only mirror of a bench's terminal
// (remotessh.AttachSubsystem; the host serves it to watcher certificates only).
const attachSubsystem = "superbench-attach"

// exitStatus carries ssh's own exit status out to the process, so a watcher
// that fell behind exits 1 and a refused one exits as ssh did.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("ssh exited with status %d", int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

// attach is `bench attach <key>`: it gets a watcher certificate the way
// remote-watch (on the host, through the socket) or remote-credential (off the
// host, through the SSH door) does, keeps it with a pinned known_hosts in a
// private temporary directory and runs stock ssh on the read-only subsystem.
// Watchers have no input path: the host discards what ssh sends.
func attach(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := flag.NewFlagSet("attach", flag.ContinueOnError)
	f.SetOutput(stderr)
	identity := f.String("identity", "", "your private key file (required); its public key is listed or named in --public-key")
	socket := f.String("socket", "", "on the host: benchd Unix socket")
	principal := f.String("principal", "", "with --socket: who watches")
	public := f.String("public-key", "", "with --socket: public key file (default: --identity plus .pub)")
	remote := f.String("remote", "", "off the host: the SSH door at HOST:PORT")
	knownHosts := f.String("known-hosts", "", "with --remote: known_hosts file naming the door's host key")
	tokenFile := f.String("id-token-file", "", "with --remote: file (chmod 600) or - for stdin holding an OIDC ID token")
	oidc := f.Bool("oidc", false, "with --remote: shorthand for --id-token-file -")
	if err := f.Parse(args); err != nil {
		return err
	}
	usage := errors.New("usage: bench attach (--socket PATH --principal P | --remote HOST:PORT --known-hosts FILE [--oidc|--id-token-file FILE]) --identity FILE key (watch-only)")
	if f.NArg() != 1 || *identity == "" || (*socket == "") == (*remote == "") {
		return usage
	}
	if *oidc && *tokenFile == "" {
		*tokenFile = "-"
	}
	if err := checkPrivateKey(*identity); err != nil {
		return err
	}
	if *socket != "" && (*principal == "" || *knownHosts != "" || *tokenFile != "") {
		return usage
	}
	if *remote != "" && (*principal != "" || *public != "") {
		return usage
	}
	dir, err := os.MkdirTemp("", "bench-attach-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	cert := filepath.Join(dir, "cert.pub")
	var user, address, hostKey string
	if *socket != "" {
		if *public == "" {
			*public = *identity + ".pub"
		}
		key, err := readPublicKey(*public)
		if err != nil {
			return err
		}
		c, err := client.WatcherCertificate(ctx, *socket, remoteproto.WatchRequest{Key: f.Arg(0), Principal: *principal, PublicKey: key})
		if errors.Is(err, remoteproto.ErrInvalid) {
			return errors.New("invalid remote watch request: check the key, the principal and the public key")
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(cert, []byte(c.Certificate+"\n"), 0o600); err != nil {
			return err
		}
		user, address, hostKey = c.User, c.Address, c.HostKey
	} else {
		var out strings.Builder
		if err := doorCredential(ctx, doorRequest{*remote, *identity, *knownHosts, "read", cert, f.Arg(0), *tokenFile}, cliStdin, &out, stderr); err != nil {
			return err
		}
		var c remoteproto.KeyCredential
		if err := json.Unmarshal([]byte(out.String()), &c); err != nil {
			return errors.New("the SSH door's reply was not a credential")
		}
		user, address, hostKey = c.User, c.Address, c.HostKey
		if c.PublicAddress != "" {
			address = c.PublicAddress
		}
	}
	host, port, err := doorAddress(address)
	if err != nil || strings.HasPrefix(user, "-") || strings.ContainsAny(user+host, " \t\r\n@") || user == "" {
		return errors.New("the host's credential did not name a usable address or user")
	}
	fields := strings.Fields(hostKey)
	if len(fields) < 2 || strings.ContainsAny(hostKey, "\r\n") {
		return errors.New("the host's credential did not carry a host key")
	}
	known := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(known, []byte("["+host+"]:"+port+" "+fields[0]+" "+fields[1]+"\n"), 0o600); err != nil {
		return err
	}
	// Only the pinned key is trusted; the watcher's key and certificate are
	// offered, agent keys are not, and no existing connection is shared.
	// IdentityFile lines and the rest of the user's ssh config (ProxyJump and
	// so on) still apply. ssh gets no standard input: attach sends nothing.
	cmd := exec.CommandContext(ctx, "ssh", "-s", "-o", "UserKnownHostsFile="+known, "-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "StrictHostKeyChecking=yes", "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-i", *identity, "-o", "CertificateFile="+cert, "-p", port, user+"@"+host, attachSubsystem)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, stdout, stderr
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil // Ctrl-C (or a hangup) is the normal way out, whatever ssh exited with
	case errors.As(err, &ee) && ee.ExitCode() > 0:
		return exitStatus(ee.ExitCode())
	case err != nil:
		return fmt.Errorf("cannot run ssh: %w", err)
	}
	return nil
}
