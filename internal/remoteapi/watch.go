package remoteapi

import (
	"errors"
	"net/http"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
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
	issued, fail := h.issueWatch(m, g, req.PublicKey, fingerprint)
	if fail != nil {
		reply(w, op, fail.status, nil, fail.code, fail.message)
		return
	}
	claims := g.Claims
	// Built field by field: a composite literal of a type named *Credential
	// reads as a process credential switch to the architecture pin.
	var out remoteproto.WatchCredential
	out.Certificate, out.User, out.Address, out.PublicAddress = issued.Line, remoteca.Principal(claims.BenchID), h.Address, h.PublicAddress
	out.HostKey, out.HostKeyFingerprint = h.Authority.HostKeyLine(), h.Authority.HostFingerprint()
	out.GrantID, out.Principal, out.ValidBefore = claims.GrantID, claims.Principal, remoteproto.Stamp(issued.ValidBefore)
	out.WorkingDirectory, out.GrantExpiresAt = g.WorkingDirectory, remoteproto.Stamp(g.GrantExpiresAt)
	reply(w, op, 200, out, "", "")
}

// failure is a certificate not given: the socket status, and the refusal's
// code and static message.
type failure struct {
	status        int
	code, message string
}

// issueWatch signs a watcher certificate for publicKey under g, records it and
// extends the live connections under the same claims. A failed record
// withholds it. The socket watch route and the door share it.
func (h Handler) issueWatch(m remotestate.Manager, g remotestate.WatchGrant, publicKey, fingerprint string) (remoteca.Issued, *failure) {
	return h.issue(m, h.Authority.IssueWatcher, g.Key, "", publicKey, fingerprint, g.Claims)
}

func (h Handler) issue(m remotestate.Manager, sign func(string, remoteca.Claims, time.Time) (remoteca.Issued, error), key, holder, publicKey, fingerprint string, c remoteca.Claims) (remoteca.Issued, *failure) {
	now := h.now()
	issued, err := sign(publicKey, c, now)
	if errors.Is(err, remoteca.ErrKey) {
		return remoteca.Issued{}, &failure{400, "invalid_request", "public key refused"}
	}
	if err != nil {
		return remoteca.Issued{}, &failure{503, "unavailable", "certificate not issued"}
	}
	record := remoteschema.CertificateRecord{Serial: issued.Serial, Key: key, BenchID: c.BenchID, LeaseID: c.LeaseID, Generation: c.Generation, ExecutionID: c.ExecutionID, Holder: holder,
		Fingerprint: fingerprint, IssuedAt: now, ValidBefore: issued.ValidBefore, Mode: c.Mode, GrantID: c.GrantID, Principal: c.Principal}
	if err := m.RecordCertificate(record); err != nil {
		return remoteca.Issued{}, &failure{503, "unavailable", "certificate not recorded"}
	}
	if h.Extend != nil {
		h.Extend(fingerprint, c, issued.ValidBefore)
	}
	return issued, nil
}
