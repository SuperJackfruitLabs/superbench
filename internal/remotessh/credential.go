package remotessh

import (
	"context"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

const (
	// CredentialUser is the user a listed key asks for one certificate as; it
	// never reaches a bench. At most MaxCredentialConns are open (inside
	// MaxConnections), each for CredentialTimeout from its handshake's end.
	CredentialUser     = remoteproto.DoorUser
	MaxCredentialConns = 8
	CredentialTimeout  = 30 * time.Second
	// leaveGrace is how long a client has to disconnect after its answer:
	// a stock client that finds the transport gone first exits 255.
	leaveGrace = time.Second
)

// CredentialDoor is the key list and its answer: remotestate.Manager names
// listed keys, remoteapi.Handler answers their one request.
type CredentialDoor interface {
	Lookup(fingerprint string) (remotestate.Caller, bool)
	Answer(ctx context.Context, c remotestate.Caller, publicKey, command string) ([]byte, uint32)
}

// keyIdentity is what a listed key's authentication proved: the caller the
// key list named, and the key itself (authorized_keys form, no comment).
type keyIdentity struct {
	caller                 remotestate.Caller
	fingerprint, publicKey string
}

type keyIdentityKey struct{}

func (c Config) credentialWait() time.Duration {
	if c.credentialTimeout > 0 {
		return c.credentialTimeout
	}
	return CredentialTimeout
}

// listedKey authenticates the credential user: a plain key the key list
// names, never a certificate, and never with the door off.
func (c Config) listedKey(key ssh.PublicKey) (*ssh.Permissions, error) {
	id := &keyIdentity{fingerprint: ssh.FingerprintSHA256(key), publicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))}
	if _, cert := key.(*ssh.Certificate); cert || c.Credential == nil {
		return nil, errRefused
	}
	var ok bool
	if id.caller, ok = c.Credential.Lookup(id.fingerprint); !ok {
		return nil, errRefused
	}
	return &ssh.Permissions{ExtraData: map[any]any{keyIdentityKey{}: id}}, nil
}

// stillListed looks the key up again: a reload may have removed or changed it.
func (c Config) stillListed(id *keyIdentity) bool {
	caller, ok := remotestate.Caller{}, false
	if c.Credential != nil {
		caller, ok = c.Credential.Lookup(id.fingerprint)
	}
	return ok && caller == id.caller
}

// doorConn is one credential connection: one session channel, one exec, one
// answer, then close. It never launches, admits, audits or registers.
type doorConn struct {
	cfg Config
	sc  *ssh.ServerConn
	id  *keyIdentity
	ctx context.Context
	wg  sync.WaitGroup
}

// serveCredential serves a credential connection until it closes: once its
// answer was sent, at CredentialTimeout, or at once without a free slot.
func serveCredential(ctx context.Context, c Config, sc *ssh.ServerConn, id *keyIdentity, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request) {
	defer sc.Close()
	if !c.Registry.credential(true) {
		return
	}
	defer c.Registry.credential(false)
	defer time.AfterFunc(c.credentialWait(), func() { _ = sc.Close() }).Stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d := &doorConn{cfg: c, sc: sc, id: id, ctx: ctx}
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
func (d *doorConn) answer(ch ssh.Channel, command string) {
	reply, exit := []byte(nil), uint32(1)
	if d.cfg.stillListed(d.id) {
		reply, exit = d.cfg.Credential.Answer(d.ctx, d.id.caller, d.id.publicKey, command)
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
