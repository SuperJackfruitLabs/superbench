package remotessh

import (
	"context"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

const (
	// CredentialUser is the user a listed key, or with OIDC on any plain key,
	// asks for one certificate as; it never reaches a bench. At most
	// MaxCredentialConns are open (inside MaxConnections), each for
	// CredentialTimeout from its handshake's end.
	CredentialUser     = remoteproto.DoorUser
	MaxCredentialConns = 8
	CredentialTimeout  = 30 * time.Second
	// leaveGrace is how long a client has to disconnect after its answer:
	// a stock client that finds the transport gone first exits 255.
	leaveGrace = time.Second
)

// CredentialDoor is the key list and its answer: remotestate.Manager names
// listed keys, remoteapi.Handler answers their one request. OIDC reports
// whether remote_oidc is on with an issuer configured: then an unlisted key
// authenticates too, and any key may ask AnswerOIDC with a token on stdin.
type CredentialDoor interface {
	Lookup(fingerprint string) (remotestate.Caller, bool)
	Answer(ctx context.Context, c remotestate.Caller, publicKey, command string) ([]byte, uint32)
	OIDC() bool
	AnswerOIDC(ctx context.Context, publicKey string, cmd remoteproto.DoorCommand, token []byte) ([]byte, uint32)
}

// keyIdentity is what a key's authentication proved: the caller the key
// list named (zero for an unlisted key, admitted for OIDC only), and the key
// itself (authorized_keys form, no comment).
type keyIdentity struct {
	caller                 remotestate.Caller
	fingerprint, publicKey string
}

// unlisted is a key the list does not name: admitted only for OIDC, it
// proved nothing.
func (id *keyIdentity) unlisted() bool { return id.caller == remotestate.Caller{} }

type keyIdentityKey struct{}

func (c Config) credentialWait() time.Duration {
	if c.credentialTimeout > 0 {
		return c.credentialTimeout
	}
	return CredentialTimeout
}

// listedKey authenticates the credential user: a relay's key for the relay
// path, a plain key the key list names, or with OIDC on any plain key, never
// a certificate, and never with the door off.
func (c Config) listedKey(key ssh.PublicKey) (*ssh.Permissions, error) {
	id := &keyIdentity{fingerprint: ssh.FingerprintSHA256(key), publicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))}
	if _, cert := key.(*ssh.Certificate); cert {
		return nil, errRefused
	}
	if p, ok := c.relayKey(id.fingerprint); ok {
		return p, nil
	}
	if c.Credential == nil {
		return nil, errRefused
	}
	caller, ok := c.Credential.Lookup(id.fingerprint)
	if ok {
		id.caller = caller
	} else if !c.Credential.OIDC() {
		return nil, errRefused
	}
	return &ssh.Permissions{ExtraData: map[any]any{keyIdentityKey{}: id}}, nil
}

// stillListed looks the key up again: a reload may have removed or changed
// it, or, for an unlisted key, turned OIDC off.
func (c Config) stillListed(id *keyIdentity) bool {
	switch {
	case c.Credential == nil:
		return false
	case id.caller == remotestate.Caller{}:
		return c.Credential.OIDC()
	}
	caller, ok := c.Credential.Lookup(id.fingerprint)
	return ok && caller == id.caller
}

// doorConn is one credential connection: one session channel, one exec, one
// answer, then close. It never launches, admits, audits or registers.
type doorConn struct {
	cfg Config
	sc  *ssh.ServerConn
	id  *keyIdentity
	src source
	ctx context.Context
	wg  sync.WaitGroup
	// answered is set once a reply was decided; an unlisted key's public
	// connection that ends without one is a failed authentication.
	answered atomic.Bool
}

// serveCredential serves a credential connection until it closes: once its
// answer was sent, at CredentialTimeout, or at once without a free slot. On
// the public listener, an unlisted key's connection that ends unanswered
// (no slot, channel, exec or token EOF) is a failed authentication.
func serveCredential(ctx context.Context, c Config, sc *ssh.ServerConn, id *keyIdentity, src source, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request) {
	defer sc.Close()
	if !c.Registry.credential(src, true) {
		if id.unlisted() {
			c.fail(src)
		}
		return
	}
	defer c.Registry.credential(src, false)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Cancelled before the close: a token read cut short is never answered.
	defer time.AfterFunc(c.credentialWait(), func() { cancel(); _ = sc.Close() }).Stop()
	d := &doorConn{cfg: c, sc: sc, id: id, src: src, ctx: ctx}
	d.guard(func() { ssh.DiscardRequests(reqs) })
	opened := false
	for ch := range chans {
		if ch.ChannelType() != "session" || opened {
			_ = ch.Reject(ssh.Prohibited, "one session channel only")
			continue
		}
		opened = true
		if accepted, requests, err := ch.Accept(); err == nil {
			d.guard(func() { d.requests(accepted, requests) })
		}
	}
	_ = sc.Close()
	cancel()
	d.wg.Wait()
	if !d.answered.Load() && id.unlisted() {
		c.fail(src)
	}
}

// guard runs f on its own goroutine; a panic closes the connection.
func (d *doorConn) guard(f func()) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() {
			if recovered(recover()) {
				_ = d.sc.Close()
			}
		}()
		f()
	}()
}

// requests answers the first exec of at most MaxDoorCommand bytes, on its
// own goroutine, and refuses every other request, a later exec included.
func (d *doorConn) requests(ch ssh.Channel, reqs <-chan *ssh.Request) {
	execed := false
	for req := range reqs {
		var m execMsg
		ok := !execed && req.Type == "exec" && len(req.Payload) <= 4+remoteproto.MaxDoorCommand &&
			ssh.Unmarshal(req.Payload, &m) == nil && len(m.Command) <= remoteproto.MaxDoorCommand
		if req.WantReply {
			_ = req.Reply(ok, nil)
		}
		if ok {
			execed = true
			d.guard(func() { d.answer(ch, m.Command) })
		}
	}
}

// answer asks the door, unless the key list no longer names this key as its
// caller, writes the reply to stdout, sends exit-status and closes the
// channel, then the connection once the client left or leaveGrace passed.
// With OIDC on, an oidc command's token is stdin up to EOF: at most
// MaxDoorToken bytes, one more is answered at once (too long). Anything else
// goes to Answer without reading stdin, which refuses an unlisted key. On
// the public listener a counted refusal is a failed authentication, recorded
// before the client sees it.
func (d *doorConn) answer(ch ssh.Channel, command string) {
	reply, exit := []byte(nil), uint32(1)
	cmd, err := remoteproto.ParseDoorCommand(command)
	switch {
	case !d.cfg.stillListed(d.id):
	case err == nil && cmd.OIDC && d.cfg.Credential.OIDC():
		token, _ := io.ReadAll(io.LimitReader(ch, remoteproto.MaxDoorToken+1))
		if d.ctx.Err() != nil { // CredentialTimeout passed before EOF
			_ = d.sc.Close()
			return
		}
		reply, exit = d.cfg.Credential.AnswerOIDC(d.ctx, d.id.publicKey, cmd, token)
	default:
		reply, exit = d.cfg.Credential.Answer(d.ctx, d.id.caller, d.id.publicKey, command)
	}
	d.answered.Store(true)
	if d.src.public && countedRefusal(reply, d.id.unlisted()) {
		d.cfg.fail(d.src)
	}
	_, _ = ch.Write(reply)
	_ = ch.CloseWrite()
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(exitStatusMsg{exit}))
	_ = ch.Close()
	select {
	case <-d.ctx.Done():
	case <-time.After(leaveGrace):
	}
	_ = d.sc.Close()
}
