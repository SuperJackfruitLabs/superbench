package remoterelay

import (
	"context"
	"net/http"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// serve opens channels until the connection ends, then waits for every
// channel. A panic closes the connection.
func (x *conn) serve(chans <-chan ssh.NewChannel) {
	stop := context.AfterFunc(x.ctx, func() { x.close(endClosed) })
	defer stop()
	x.wg.Add(1)
	go x.guard(func() {
		defer x.wg.Done()
		x.keepalive()
	})
	x.guard(func() {
		for nc := range chans {
			x.open(nc)
		}
	})
	x.close(endClosed)
	x.wg.Wait()
}

// keepalive asks the peer for a reply every keepaliveEvery and closes the
// connection ("closed") once a request went keepaliveMissed intervals
// unanswered: a half-open peer frees its slots.
func (x *conn) keepalive() {
	t := time.NewTicker(keepaliveEvery)
	defer t.Stop()
	replied := make(chan struct{}, 1)
	pending, missed := false, 0
	for {
		select {
		case <-x.ctx.Done():
			return
		case <-replied:
			pending, missed = false, 0
		case <-t.C:
			if !pending {
				pending = true
				go func() {
					if _, _, err := x.sc.SendRequest("keepalive@openssh.com", true, nil); err == nil {
						replied <- struct{}{}
					}
				}()
				continue
			}
			if missed++; missed >= keepaliveMissed {
				x.close(endClosed)
				return
			}
		}
	}
}

// guard runs f and turns a panic into closing the connection.
func (x *conn) guard(f func()) {
	defer func() {
		if recover() != nil {
			x.close(endClosed)
		}
	}()
	f()
}

// open accepts a session channel while the connection has a free channel
// slot; every other channel type is refused.
func (x *conn) open(nc ssh.NewChannel) {
	if nc.ChannelType() != "session" {
		_ = nc.Reject(ssh.Prohibited, "only the "+webproto.RelaySubsystem+" subsystem")
		return
	}
	if !x.reserve() {
		_ = nc.Reject(ssh.ResourceShortage, "too many channels")
		return
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		x.release()
		return
	}
	x.accepted()
	x.wg.Add(1)
	go x.guard(func() {
		defer x.wg.Done()
		defer x.release()
		x.channel(ch, reqs)
	})
}

type subsystemMsg struct{ Name string }

// channel grants the channel's first request if it is the relay subsystem
// and refuses every other request: exec, shell, pty-req, env, agent and
// X11 forwarding, a second subsystem. The request must be read whole within
// RequestTimeout of the channel's opening, or the channel is closed. The
// handler's context ends when the channel closes (its requests end), so a
// front that gave up on a request stops it.
func (x *conn) channel(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	timer := time.AfterFunc(RequestTimeout, func() { _ = ch.Close() })
	defer timer.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(x.ctx)
	defer cancel() // before wg.Wait: the closed channel's handler stops
	first := true
	for req := range reqs {
		var m subsystemMsg
		ok := first && req.Type == "subsystem" && ssh.Unmarshal(req.Payload, &m) == nil && m.Name == webproto.RelaySubsystem
		first = false
		if req.WantReply {
			_ = req.Reply(ok, nil)
		}
		if ok {
			wg.Add(1)
			go x.guard(func() {
				defer wg.Done()
				x.answer(ctx, ch, timer)
			})
		}
	}
}

// answer reads the one request, asks the handler with the channel's
// context, writes the reply and closes the channel. A request the framing
// refuses never reaches the handler: it is answered 400.
func (x *conn) answer(ctx context.Context, ch ssh.Channel, timer *time.Timer) {
	defer ch.Close()
	req, err := webproto.ReadRelayRequest(ch)
	if !timer.Stop() {
		return // RequestTimeout passed: the channel is closing
	}
	reply := webproto.RelayReply{Status: http.StatusBadRequest}
	switch {
	case err != nil:
	case x.s.Handler == nil:
		reply.Status = http.StatusServiceUnavailable
	default:
		reply = x.s.Handler.ServeRelay(ctx, x.relay.Name, req)
	}
	if ctx.Err() != nil {
		return
	}
	if webproto.WriteRelayReply(ch, reply) == webproto.ErrRelayFrame {
		_ = webproto.WriteRelayReply(ch, webproto.RelayReply{Status: http.StatusInternalServerError})
	}
}
