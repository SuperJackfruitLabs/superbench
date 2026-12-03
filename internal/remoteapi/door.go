package remoteapi

import (
	"context"
	"errors"
	"log"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// Answer serves the SSH door's one request: c is the listed key the
// connection authenticated as, publicKey the key it authenticated with, and
// command its exec command. It certifies publicKey only, and only while the
// key list still names it as c: read is a watcher certificate, write a lease
// writer's while the lease is held for c's principal, web-login a one-time web
// sign-in link. reply is the envelope for stdout; exit is 0 only with a
// certificate or a link.
func (h Handler) Answer(ctx context.Context, c remotestate.Caller, publicKey, command string) (reply []byte, exit uint32) {
	cmd, err := remoteproto.ParseDoorCommand(command)
	op := remoteproto.OperationKeyCredential
	if cmd.WebLogin {
		op = remoteproto.OperationWebLogin
	}
	refuse := func(code, message string) ([]byte, uint32) {
		body, _ := envelope(op, false, nil, code, message)
		return body, 1
	}
	if err != nil || cmd.OIDC {
		return refuse("invalid_request", "invalid credential command")
	}
	if h.Authority == nil || h.State == nil {
		return refuse("unavailable", "remote access unavailable")
	}
	m, err := h.State()
	if err != nil {
		return refuse("unavailable", "remote access unavailable")
	}
	fingerprint, err := remoteca.Fingerprint(publicKey)
	if listed, ok := m.Lookup(fingerprint); err != nil || !ok || c.Key == "" || listed != c {
		return refuse("forbidden", "key not listed")
	}
	if cmd.WebLogin {
		return h.webLogin(m, c)
	}
	out, fail := h.certify(m, cmd, publicKey, fingerprint,
		func() (remotestate.WatchGrant, error) { return m.WatchGrant(c, cmd.Key, c.Principal) },
		func() (remotestate.Grant, error) { return m.KeyWriterGrant(ctx, c, cmd.Key) })
	if fail != nil {
		return refuse(fail.code, fail.message)
	}
	log.Printf("remote key credential: %s %s for %s (%s)", cmd.Mode, cmd.Key, c.Principal, fingerprint)
	return doorReply(op, out)
}

// certify is the door's issuance once its caller is settled: read is a
// watcher certificate under watch's grant while watchers are on, write a lease
// writer's under writer's. A grant refusal is its doorCode.
func (h Handler) certify(m remotestate.Manager, cmd remoteproto.DoorCommand, publicKey, fingerprint string,
	watch func() (remotestate.WatchGrant, error), writer func() (remotestate.Grant, error)) (remoteproto.KeyCredential, *failure) {
	var (
		out    remoteproto.KeyCredential
		issued remoteca.Issued
		claims remoteca.Claims
		fail   *failure
	)
	if cmd.Mode == "read" {
		if !h.Watchers {
			return out, &failure{code: "watchers_off", message: "remote watchers are off"}
		}
		g, err := watch()
		if err != nil {
			return out, doorCode(err)
		}
		issued, fail = h.issueWatch(m, g, publicKey, fingerprint)
		claims = g.Claims
		out.WorkingDirectory, out.GrantExpiresAt = g.WorkingDirectory, remoteproto.Stamp(g.GrantExpiresAt)
	} else {
		g, err := writer()
		if err != nil {
			return out, doorCode(err)
		}
		issued, fail = h.issueWriter(m, g, publicKey, fingerprint)
		claims, out.WorkingDirectory, out.GrantExpiresAt = g.Claims, g.WorkingDirectory, remoteproto.Stamp(g.GrantExpiresAt)
	}
	if fail != nil {
		return out, fail
	}
	// Built field by field: a composite literal of a type named *Credential
	// reads as a process credential switch to the architecture pin.
	out.Certificate, out.User, out.Address, out.PublicAddress = issued.Line, remoteca.Principal(claims.BenchID), h.Address, h.PublicAddress
	out.HostKey, out.HostKeyFingerprint = h.Authority.HostKeyLine(), h.Authority.HostFingerprint()
	out.Mode, out.Principal, out.GrantID = cmd.Mode, claims.Principal, claims.GrantID
	out.ValidBefore = remoteproto.Stamp(issued.ValidBefore)
	return out, nil
}

// doorReply is a certificate's success envelope with exit 0, or unavailable
// with exit 1 when it does not encode.
func doorReply(op string, out remoteproto.KeyCredential) ([]byte, uint32) {
	body, ok := envelope(op, true, out, "", "")
	if !ok {
		return body, 1
	}
	return body, 0
}

// doorCode is a grant refusal's door code and static message. An unknown
// workspace is never forbidden, and anything unrecognised is unavailable.
func doorCode(err error) *failure {
	switch {
	case errors.Is(err, bench.ErrNotFound):
		return &failure{code: "workspace_not_found", message: "unknown workspace"}
	case errors.Is(err, remotestate.ErrForbidden):
		return &failure{code: "forbidden", message: "no grant covers this workspace for this key"}
	case errors.Is(err, remotestate.ErrNotHolder):
		return &failure{code: "not_holder", message: "the workspace's lease is not held for this principal"}
	case errors.Is(err, remotestate.ErrConflict):
		return &failure{code: "conflict", message: "workspace is not usable for remote access"}
	default:
		return &failure{code: "unavailable", message: "remote access unavailable"}
	}
}
