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
// writer's while the lease is held for c's principal. reply is the envelope
// for stdout; exit is 0 only with a certificate.
func (h Handler) Answer(ctx context.Context, c remotestate.Caller, publicKey, command string) (reply []byte, exit uint32) {
	const op = remoteproto.OperationKeyCredential
	refuse := func(code, message string) ([]byte, uint32) {
		body, _ := envelope(op, false, nil, code, message)
		return body, 1
	}
	cmd, err := remoteproto.ParseDoorCommand(command)
	if err != nil {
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
	var (
		out    remoteproto.KeyCredential
		issued remoteca.Issued
		claims remoteca.Claims
		fail   *failure
	)
	if cmd.Mode == "read" {
		if !h.Watchers {
			return refuse("watchers_off", "remote watchers are off")
		}
		g, err := m.WatchGrant(c, cmd.Key, c.Principal)
		if err != nil {
			return refuse(doorCode(err))
		}
		issued, fail = h.issueWatch(m, g, publicKey, fingerprint)
		claims = g.Claims
		out.WorkingDirectory, out.GrantExpiresAt = g.WorkingDirectory, remoteproto.Stamp(g.GrantExpiresAt)
	} else {
		g, err := m.KeyWriterGrant(ctx, c, cmd.Key)
		if err != nil {
			return refuse(doorCode(err))
		}
		issued, fail = h.issueWriter(m, g, publicKey, fingerprint)
		claims, out.WorkingDirectory = g.Claims, g.WorkingDirectory
	}
	if fail != nil {
		return refuse(fail.code, fail.message)
	}
	log.Printf("remote key credential: %s %s for %s (%s)", cmd.Mode, cmd.Key, c.Principal, fingerprint)
	// Built field by field: a composite literal of a type named *Credential
	// reads as a process credential switch to the architecture pin.
	out.Certificate, out.User, out.Address = issued.Line, remoteca.Principal(claims.BenchID), h.Address
	out.HostKey, out.HostKeyFingerprint = h.Authority.HostKeyLine(), h.Authority.HostFingerprint()
	out.Mode, out.Principal, out.GrantID = cmd.Mode, claims.Principal, claims.GrantID
	out.ValidBefore = remoteproto.Stamp(issued.ValidBefore)
	if body, ok := envelope(op, true, out, "", ""); ok {
		return body, 0
	}
	return refuse("unavailable", "reply not encoded")
}

// doorCode is a grant refusal's door code and static message. An unknown
// workspace is never forbidden, and anything unrecognised is unavailable.
func doorCode(err error) (code, message string) {
	switch {
	case errors.Is(err, bench.ErrNotFound):
		return "workspace_not_found", "unknown workspace"
	case errors.Is(err, remotestate.ErrForbidden):
		return "forbidden", "no grant covers this workspace for this key"
	case errors.Is(err, remotestate.ErrNotHolder):
		return "not_holder", "the workspace's lease is not held for this principal"
	case errors.Is(err, remotestate.ErrConflict):
		return "conflict", "workspace is not usable for remote access"
	default:
		return "unavailable", "remote access unavailable"
	}
}
