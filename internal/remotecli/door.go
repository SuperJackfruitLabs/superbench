package remotecli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

const (
	maxDoorReply = 64 << 10
	doorTimeout  = time.Minute
)

type doorRequest struct{ remote, identity, knownHosts, mode, out, key string }

// doorCredential asks the SSH door for a certificate with a listed key, using
// the stock ssh client with a fixed argv. The private key is read only as far
// as its first line, to refuse a public key or a wrong file; ssh alone uses it.
func doorCredential(ctx context.Context, r doorRequest, stdout, stderr io.Writer) error {
	if r.mode == "" {
		r.mode = "read"
	}
	host, port, err := doorAddress(r.remote)
	if err != nil {
		return err
	}
	if _, err := remoteproto.ParseDoorCommand(r.mode + " " + r.key); err != nil {
		return errors.New("invalid remote credential request: --mode is read or write, and the key is a workspace key")
	}
	if r.knownHosts == "" {
		return errors.New("--known-hosts is required with --remote: ssh must check the host key")
	}
	if err := checkPrivateKey(r.identity); err != nil {
		return err
	}
	if r.out == "" {
		r.out = r.identity + "-cert.pub"
	}
	ctx, cancel := context.WithTimeout(ctx, doorTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile="+r.knownHosts, "-i", r.identity, "-p", port, "-l", remoteproto.DoorUser, host, "--", r.mode, r.key)
	cmd.Stderr = stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot run ssh: %w", err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(pipe, maxDoorReply))
	io.Copy(io.Discard, pipe)
	waitErr := cmd.Wait()
	c, err := remoteproto.ParseKeyCredentialReply(raw)
	var api *remoteproto.APIError
	switch {
	case errors.As(err, &api):
		return fmt.Errorf("remote credential refused: %s", api)
	case err != nil && waitErr != nil:
		return fmt.Errorf("ssh failed: %v", waitErr)
	case err != nil || readErr != nil:
		return errors.New("the SSH door's reply was not a credential")
	case waitErr != nil:
		return fmt.Errorf("ssh failed: %v", waitErr)
	case c.Mode != r.mode:
		return errors.New("the SSH door answered for another mode")
	}
	if err := writeCertificate(r.out, c.Certificate); err != nil {
		return err
	}
	return emit(stdout, c)
}

// doorAddress splits host:port, refusing an empty host, a host ssh would read
// as an option, and a port that is not 1-65535.
func doorAddress(remote string) (host, port string, err error) {
	host, port, err = net.SplitHostPort(remote)
	n, perr := strconv.Atoi(port)
	if err != nil || host == "" || strings.HasPrefix(host, "-") || perr != nil || n < 1 || n > 65535 {
		return "", "", errors.New("--remote must be HOST:PORT")
	}
	return host, port, nil
}

// checkPrivateKey refuses a .pub file and any file whose first line is not a
// PEM-style private key header. Nothing past that line is read.
func checkPrivateKey(path string) error {
	if path == "" || strings.HasSuffix(path, ".pub") {
		return errors.New("--identity must name the private key file, not its .pub")
	}
	file, err := os.Open(path)
	if err != nil {
		return errors.New("cannot read --identity")
	}
	defer file.Close()
	line, _ := bufio.NewReaderSize(file, 256).ReadString('\n')
	if !strings.HasPrefix(line, "-----BEGIN") {
		return errors.New("--identity is not a private key file")
	}
	return nil
}
