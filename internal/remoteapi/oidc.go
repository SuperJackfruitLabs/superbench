package remoteapi

import (
	"bytes"
	"context"
	"errors"
	"log"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// AnswerOIDC serves the SSH door's oidc command: publicKey is the key the
// connection authenticated with, listed or not, cmd the parsed "oidc read|write
// KEY" and token the exec's stdin. It certifies publicKey only, for the
// principal the verified token names, under the grants its claims earn, as
// Answer does for a listed key. The token is in no reply and no log line; a
// refusal logs only the policy's name for the issuer the token's iss matched
// ("-" when none did) and a class.
func (h Handler) AnswerOIDC(ctx context.Context, publicKey string, cmd remoteproto.DoorCommand, token []byte) (reply []byte, exit uint32) {
	const op = remoteproto.OperationOIDCCredential
	issuer, class := "-", ""
	refuse := func(code, message string) ([]byte, uint32) {
		if class == "" {
			class = code
		}
		log.Printf("remote oidc refused: %s %s", issuer, class)
		body, _ := envelope(op, false, nil, code, message)
		return body, 1
	}
	if !cmd.OIDC {
		return refuse("invalid_request", "invalid credential command")
	}
	if !h.OIDCOn || h.OIDC == nil {
		return refuse("oidc_off", "remote OIDC is off")
	}
	if h.Authority == nil || h.State == nil {
		return refuse("unavailable", "remote access unavailable")
	}
	m, err := h.State()
	if err != nil || m.Policy == nil {
		return refuse("unavailable", "remote access unavailable")
	}
	p := m.Policy.Load()
	if len(p.Issuers) == 0 {
		return refuse("oidc_off", "no token issuer is configured")
	}
	fingerprint, err := remoteca.Fingerprint(publicKey)
	if len(token) > remoteproto.MaxDoorToken || err != nil {
		return refuse("invalid_request", "invalid credential request")
	}
	if cmd.Mode == "read" && !h.Watchers { // before Verify, which spends the token
		return refuse("watchers_off", "remote watchers are off")
	}
	// The Manager's clock, read before it judges each grant's expiry against
	// its own now plus the mode's validity.
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	id, err := h.OIDC.Verify(ctx, p, bytes.TrimRight(token, " \t\n\v\f\r"))
	var r remoteoidc.Refusal
	var often remoteoidc.TooOften
	if errors.As(err, &r) {
		issuer, class = named(r.Issuer), r.Class
		return refuse("invalid_token", "token not accepted")
	} else if errors.As(err, &often) {
		issuer, class = named(often.Issuer), "rate"
		return refuse("unavailable", "asking too often; try again later")
	} else if err != nil {
		return refuse("unavailable", "remote access unavailable")
	}
	issuer = id.Issuer
	identity := remotestate.OIDCIdentity{Issuer: id.Issuer, Principal: id.Principal, Grants: issuerGrants(id, cmd.Mode, now)}
	out, fail := h.certify(m, cmd, publicKey, fingerprint,
		func() (remotestate.WatchGrant, error) { return m.OIDCWatchGrant(identity, cmd.Key) },
		func() (remotestate.Grant, error) { return m.OIDCWriterGrant(ctx, identity, cmd.Key) })
	if fail != nil && fail.code == "forbidden" {
		return refuse(fail.code, "no grant covers this workspace for this principal")
	} else if fail != nil {
		return refuse(fail.code, fail.message)
	}
	log.Printf("remote oidc credential: %s %s for %s (%s)", cmd.Mode, cmd.Key, id.Principal, fingerprint)
	return doorReply(op, out)
}

// issuerGrants is what id earns for a request of mode: each matching rule
// grant of that mode, for id's principal, ending when a certificate of that
// mode issued at now ends (Ruling 7). Grants of the other mode are not cached.
func issuerGrants(id remoteoidc.Identity, mode string, now time.Time) []remotegrant.Grant {
	validity := remoteca.WatcherValidity
	if mode == remotegrant.ModeWrite {
		validity = remoteca.WriterValidity
	}
	var out []remotegrant.Grant
	for _, g := range id.Grants {
		if g.Mode == mode {
			out = append(out, remotegrant.IssuerGrant(g.CreatedBy, id.Principal, g.Mode, g.Scope, now.Add(validity)))
		}
	}
	return out
}

// named is an issuer name for the log, "-" for none.
func named(issuer string) string {
	if issuer == "" {
		return "-"
	}
	return issuer
}
