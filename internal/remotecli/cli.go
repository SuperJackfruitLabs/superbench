// Package remotecli is `bench workspace remote-credential`, `remote-status`,
// `remote-grant`, `remote-watch` and `remote-policy`: thin clients of
// benchd's /v2/remote/* socket routes; `bench web-login`, a client of the
// SSH door, and `bench attach`, which watches a bench's terminal through ssh. The lease token is read from --token
// or BENCH_LEASE_TOKEN, sent only in the request body and never printed.
package remotecli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/client"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

const maxPublicKeyFile = 8 << 10

func Run(ctx context.Context, op string, args []string, stdout, stderr io.Writer) error {
	if op == "web-login" {
		return webLogin(ctx, args, stdout, stderr)
	}
	if op == "attach" {
		return attach(ctx, args, stdout, stderr)
	}
	f := flag.NewFlagSet("workspace "+op, flag.ContinueOnError)
	f.SetOutput(stderr)
	socket := f.String("socket", "", "benchd Unix socket (required)")
	switch op {
	case "remote-credential":
		public := f.String("public-key", "", "file holding one ssh-ed25519 or ecdsa-sha2-nistp256 public key (required)")
		out := f.String("certificate-out", "", "write the certificate here (0644), as OpenSSH's <key>-cert.pub")
		token := f.String("token", "", "lease token; defaults to BENCH_LEASE_TOKEN")
		remote := f.String("remote", "", "ask the SSH door at HOST:PORT with a listed key, instead of the socket")
		identity := f.String("identity", "", "with --remote: the listed key's private key file")
		knownHosts := f.String("known-hosts", "", "with --remote: known_hosts file naming the host key")
		mode := f.String("mode", "", "with --remote: read (default) or write")
		tokenFile := f.String("id-token-file", "", "with --remote: file (chmod 600) or - for stdin holding an OIDC ID token")
		if err := f.Parse(args); err != nil {
			return err
		}
		if *remote != "" {
			if *socket != "" || *public != "" || *token != "" {
				return errors.New("--remote asks the SSH door: do not combine it with --socket, --public-key or --token")
			}
			if f.NArg() != 1 {
				return errors.New("usage: bench workspace remote-credential --remote HOST:PORT --identity FILE --known-hosts FILE [--mode read|write] [--id-token-file FILE|-] [--certificate-out FILE] key")
			}
			return doorCredential(ctx, doorRequest{*remote, *identity, *knownHosts, *mode, *out, f.Arg(0), *tokenFile}, cliStdin, stdout, stderr)
		}
		if *identity != "" || *knownHosts != "" || *mode != "" || *tokenFile != "" {
			return errors.New("--identity, --known-hosts, --mode and --id-token-file need --remote")
		}
		if *socket == "" || *public == "" || f.NArg() != 1 {
			return errors.New("usage: bench workspace remote-credential --socket PATH --public-key FILE [--certificate-out FILE] [--token TOKEN] key")
		}
		if *token == "" {
			*token = os.Getenv("BENCH_LEASE_TOKEN")
		}
		if *token == "" {
			return errors.New("lease token required: set BENCH_LEASE_TOKEN or pass --token")
		}
		key, err := readPublicKey(*public)
		if err != nil {
			return err
		}
		c, err := client.WriterCertificate(ctx, *socket, remoteproto.CredentialRequest{Key: f.Arg(0), LeaseToken: *token, PublicKey: key})
		if errors.Is(err, remoteproto.ErrInvalid) {
			return errors.New("invalid remote credential request: check the key, the lease token and the public key")
		}
		if err != nil {
			return err
		}
		if *out != "" {
			if err := writeCertificate(*out, c.Certificate); err != nil {
				return err
			}
		}
		return emit(stdout, c)
	case "remote-status":
		if err := f.Parse(args); err != nil {
			return err
		}
		if *socket == "" || f.NArg() > 1 {
			return errors.New("usage: bench workspace remote-status --socket PATH [key]")
		}
		s, err := client.RemoteStatus(ctx, *socket, remoteproto.StatusRequest{Key: f.Arg(0)})
		if err != nil {
			return err
		}
		return emit(stdout, s)
	case "remote-grant":
		if err := f.Parse(args); err != nil {
			return err
		}
		if *socket == "" || f.NArg() < 1 {
			return errors.New("usage: bench workspace remote-grant --socket PATH <add|remove|list> ...")
		}
		r, err := grantRequest(f.Arg(0), f.Args()[1:], stderr)
		if err != nil {
			return err
		}
		result, err := client.Grant(ctx, *socket, r)
		if errors.Is(err, remoteproto.ErrInvalid) {
			return errors.New("invalid remote grant request: check the principal, the scope or key and the grant ID")
		}
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(result, '\n'))
		return err
	case "remote-watch":
		principal := f.String("principal", "", "who watches (required)")
		public := f.String("public-key", "", "file holding one ssh-ed25519 or ecdsa-sha2-nistp256 public key (required)")
		out := f.String("certificate-out", "", "write the certificate here (0644), as OpenSSH's <key>-cert.pub")
		if err := f.Parse(args); err != nil {
			return err
		}
		if *socket == "" || *principal == "" || *public == "" || f.NArg() != 1 {
			return errors.New("usage: bench workspace remote-watch --socket PATH --principal P --public-key FILE [--certificate-out FILE] key")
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
		if *out != "" {
			if err := writeCertificate(*out, c.Certificate); err != nil {
				return err
			}
		}
		return emit(stdout, c)
	case "remote-policy":
		if err := f.Parse(args); err != nil {
			return err
		}
		verbs := map[string]string{"show": remoteproto.OperationPolicyShow, "reload": remoteproto.OperationPolicyReload}
		if *socket == "" || f.NArg() != 1 || verbs[f.Arg(0)] == "" {
			return errors.New("usage: bench workspace remote-policy --socket PATH <show|reload>")
		}
		s, err := client.Policy(ctx, *socket, remoteproto.PolicyRequest{Operation: verbs[f.Arg(0)]})
		if err != nil {
			return err
		}
		return emit(stdout, s)
	}
	return fmt.Errorf("unknown remote operation %q", op)
}

// grantRequest reads remote-grant's verb and its own flags.
func grantRequest(verb string, args []string, stderr io.Writer) (remoteproto.GrantRequest, error) {
	f := flag.NewFlagSet("workspace remote-grant "+verb, flag.ContinueOnError)
	f.SetOutput(stderr)
	var r remoteproto.GrantRequest
	switch verb {
	case "add":
		principal := f.String("principal", "", "who may watch (required)")
		scope := f.String("scope", "", "bench:<id>, label:<k>=<v> or host (every bench, operator only), instead of a key")
		expires := f.Duration("expires", 0, "grant lifetime, such as 8h; default never")
		if err := f.Parse(args); err != nil {
			return r, err
		}
		if *principal == "" || (*scope == "") == (f.NArg() == 0) || f.NArg() > 1 || *expires < 0 {
			return r, errors.New("usage: bench workspace remote-grant --socket PATH add --principal P [--expires 8h] (--scope SCOPE | KEY)")
		}
		r = remoteproto.GrantRequest{Operation: remoteproto.OperationGrantAdd, Principal: *principal, Scope: *scope, Key: f.Arg(0)}
		if *expires > 0 {
			r.ExpiresAt = remoteproto.Stamp(time.Now().Add(*expires))
		}
	case "remove":
		if err := f.Parse(args); err != nil {
			return r, err
		}
		if f.NArg() != 1 {
			return r, errors.New("usage: bench workspace remote-grant --socket PATH remove grant_id")
		}
		r = remoteproto.GrantRequest{Operation: remoteproto.OperationGrantRemove, GrantID: f.Arg(0)}
	case "list":
		principal := f.String("principal", "", "only this principal's grants")
		if err := f.Parse(args); err != nil {
			return r, err
		}
		if f.NArg() > 1 {
			return r, errors.New("usage: bench workspace remote-grant --socket PATH list [--principal P] [key]")
		}
		r = remoteproto.GrantRequest{Operation: remoteproto.OperationGrantList, Principal: *principal, Key: f.Arg(0)}
	default:
		return r, fmt.Errorf("unknown remote-grant verb %q: want add, remove or list", verb)
	}
	return r, nil
}

func readPublicKey(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxPublicKeyFile+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxPublicKeyFile {
		return "", errors.New("public key file over 8 KiB")
	}
	return strings.TrimSpace(string(raw)), nil
}

func writeCertificate(path, certificate string) error {
	if err := os.WriteFile(path, []byte(certificate+"\n"), 0644); err != nil {
		return err
	}
	return os.Chmod(path, 0644)
}

func emit(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(raw, '\n'))
	return err
}
