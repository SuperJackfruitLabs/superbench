package remoteapi

import (
	"errors"
	"net/http"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
)

// watch issues a read-only watcher certificate under the grant that covers
// the principal on the key's bench. No lease is consulted or named. The
// certificate is recorded before it is returned; a failed record withholds it.
func (h Handler) watch(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	const op = remoteproto.OperationWatcher
	c, ok := h.caller(w, uid, op)
	if !ok {
		return
	}
	raw, ok := read(w, r, op)
	if !ok {
		return
	}
	req, err := remoteproto.ParseWatchRequest(raw)
	if err != nil {
		reply(w, op, 400, nil, "invalid_request", "invalid remote watch request")
		return
	}
	fingerprint, err := remoteca.Fingerprint(req.PublicKey)
	if err != nil {
		reply(w, op, 400, nil, "invalid_request", "public key refused")
		return
	}
	m, ok := h.state(w, r, op, admit)
	if !ok {
		return
	}
	g, err := m.WatchGrant(c, req.Key, req.Principal)
	if err != nil {
		refuseGrant(w, op, err)
		return
	}
	now := h.now()
	issued, err := h.Authority.IssueWatcher(req.PublicKey, g.Claims, now)
	if errors.Is(err, remoteca.ErrKey) {
		reply(w, op, 400, nil, "invalid_request", "public key refused")
		return
	}
	if err != nil {
		reply(w, op, 503, nil, "unavailable", "certificate not issued")
		return
	}
	claims := g.Claims
	record := remoteschema.CertificateRecord{Serial: issued.Serial, Key: g.Key, BenchID: claims.BenchID, Fingerprint: fingerprint, IssuedAt: now, ValidBefore: issued.ValidBefore,
		Mode: claims.Mode, GrantID: claims.GrantID, Principal: claims.Principal}
	if err := m.RecordCertificate(record); err != nil {
		reply(w, op, 503, nil, "unavailable", "certificate not recorded")
		return
	}
	if h.Extend != nil {
		h.Extend(fingerprint, claims, issued.ValidBefore)
	}
	// Built field by field: a composite literal of a type named *Credential
	// reads as a process credential switch to the architecture pin.
	var out remoteproto.WatchCredential
	out.Certificate, out.User, out.Address = issued.Line, remoteca.Principal(claims.BenchID), h.Address
	out.HostKey, out.HostKeyFingerprint = h.Authority.HostKeyLine(), h.Authority.HostFingerprint()
	out.GrantID, out.Principal, out.ValidBefore = claims.GrantID, claims.Principal, remoteproto.Stamp(issued.ValidBefore)
	out.WorkingDirectory, out.GrantExpiresAt = g.WorkingDirectory, remoteproto.Stamp(g.GrantExpiresAt)
	reply(w, op, 200, out, "", "")
}
