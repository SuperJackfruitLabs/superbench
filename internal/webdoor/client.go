package webdoor

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// doorUser is the door's user for listed keys (remoteproto.DoorUser); a
// relay key authenticates as it.
const doorUser = "credential"

var subsystem = ssh.Marshal(struct{ Name string }{webproto.RelaySubsystem})

// dialHost connects and authenticates to h's door within the connect
// timeout. The host key must have h's pinned fingerprint: any other key ends
// the handshake before the client authenticates, so the host is never sent
// the relay key's signature or a request. The client answers the host's
// keepalive requests (ssh.Client replies to every global request) and
// refuses every channel the host opens.
func dialHost(h Host, signer ssh.Signer) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", h.Door)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrUnreachable, h.Name, err)
	}
	_ = conn.SetDeadline(time.Now().Add(connectTimeout))
	var mismatch atomic.Bool
	cfg := &ssh.ClientConfig{
		User: doorUser,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if subtle.ConstantTimeCompare([]byte(ssh.FingerprintSHA256(key)), []byte(h.HostKey)) != 1 {
				mismatch.Store(true)
				return ErrHostKey
			}
			return nil
		},
		Timeout: connectTimeout,
	}
	sc, chans, reqs, err := ssh.NewClientConn(conn, h.Door, cfg)
	if err != nil {
		_ = conn.Close()
		if mismatch.Load() {
			log.Printf("webdoor: host %s: host key does not match the pinned key; refused", h.Name)
			return nil, fmt.Errorf("%w: %s", ErrHostKey, h.Name)
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrUnreachable, h.Name, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(sc, chans, reqs), nil
}

// exchange sends msg on a channel of its own and reads the reply, within
// ctx. A request that ctx ends closes its channel (the host's handler stops)
// and probes the connection: a host that does not answer the probe in the
// connect timeout loses the connection, so the next request dials again.
func (h *host) exchange(ctx context.Context, c *ssh.Client, msg []byte) (webproto.RelayReply, error) {
	type result struct {
		reply webproto.RelayReply
		err   error
	}
	done := make(chan result, 1)
	go func() {
		r, err := roundTrip(ctx, c, msg)
		done <- result{r, err}
	}()
	select {
	case r := <-done:
		return r.reply, r.err
	case <-ctx.Done():
		go probe(c)
		return webproto.RelayReply{}, fmt.Errorf("%w: %s: no reply in time", ErrUnreachable, h.Name)
	}
}

// errGone is a connection that ended under a request: the request was not
// sent, and may be retried on a new connection.
var errGone = fmt.Errorf("%w: connection closed", ErrUnreachable)

func roundTrip(ctx context.Context, c *ssh.Client, msg []byte) (webproto.RelayReply, error) {
	ch, reqs, err := openChannel(ctx, c)
	var refused *ssh.OpenChannelError
	if err != nil && !errors.As(err, &refused) {
		return webproto.RelayReply{}, errGone
	}
	if err != nil {
		return webproto.RelayReply{}, fmt.Errorf("%w: channel refused: %v", ErrUnreachable, err)
	}
	go ssh.DiscardRequests(reqs)
	defer ch.Close()
	stop := context.AfterFunc(ctx, func() { _ = ch.Close() })
	defer stop()
	if ok, err := ch.SendRequest("subsystem", true, subsystem); err != nil || !ok {
		return webproto.RelayReply{}, fmt.Errorf("%w: subsystem refused", ErrUnreachable)
	}
	if _, err := ch.Write(msg); err != nil {
		return webproto.RelayReply{}, fmt.Errorf("%w: request not sent", ErrUnreachable)
	}
	if err := ch.CloseWrite(); err != nil {
		return webproto.RelayReply{}, fmt.Errorf("%w: request not sent", ErrUnreachable)
	}
	reply, err := webproto.ReadRelayReply(ch)
	if err != nil {
		return webproto.RelayReply{}, fmt.Errorf("%w: no reply", ErrUnreachable)
	}
	return reply, nil
}

// openChannel opens a session channel. A host that refuses it for want of
// a channel slot is asked again until ctx ends: the client's slot frees as
// it closes a channel, the host's a moment later.
func openChannel(ctx context.Context, c *ssh.Client) (ssh.Channel, <-chan *ssh.Request, error) {
	wait := 10 * time.Millisecond
	for {
		ch, reqs, err := c.OpenChannel("session", nil)
		var refused *ssh.OpenChannelError
		if err == nil || !errors.As(err, &refused) || refused.Reason != ssh.ResourceShortage {
			return ch, reqs, err
		}
		select {
		case <-ctx.Done():
			return nil, nil, err
		case <-time.After(wait):
		}
		wait = min(2*wait, 200*time.Millisecond)
	}
}

// probe closes c unless the host answers a keepalive within the connect
// timeout.
func probe(c *ssh.Client) {
	t := time.AfterFunc(connectTimeout, func() { _ = c.Close() })
	if _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); err != nil {
		_ = c.Close()
	}
	t.Stop()
}
