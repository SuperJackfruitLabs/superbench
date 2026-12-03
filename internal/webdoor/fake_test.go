package webdoor_test

import (
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// fake is a door built on x/crypto/ssh alone, for what the real door hides:
// it accepts any number of channels and every subsystem, and hands the test
// its side of the connection. While gate is set, each request waits for it
// to close.
type fake struct {
	hostKey, client key
	addr            string
	gate            chan struct{}
	entered         chan struct{}
	conns           chan *ssh.ServerConn
	active, peak    atomic.Int32
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{hostKey: newKey(t), client: newKey(t), entered: make(chan struct{}, 64), conns: make(chan *ssh.ServerConn, 8)}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	f.addr = l.Addr().String()
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if ssh.FingerprintSHA256(k) != f.client.fp {
			return nil, errors.New("unknown key")
		}
		return nil, nil
	}}
	cfg.AddHostKey(f.hostKey.signer)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(t, c, cfg)
		}
	}()
	return f
}

func (f *fake) host() webdoor.Host {
	return webdoor.Host{Name: "a", Door: f.addr, HostKey: f.hostKey.fp}
}

func (f *fake) serve(t *testing.T, c net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	t.Cleanup(func() { _ = sc.Close() })
	go ssh.DiscardRequests(reqs)
	f.conns <- sc
	for nc := range chans {
		ch, reqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range reqs {
				ok := req.Type == "subsystem"
				_ = req.Reply(ok, nil)
				if ok {
					go f.answer(ch)
				}
			}
		}()
	}
}

func (f *fake) answer(ch ssh.Channel) {
	defer ch.Close()
	req, err := webproto.ReadRelayRequest(ch)
	if err != nil {
		return
	}
	n := f.active.Add(1)
	defer f.active.Add(-1)
	for p := f.peak.Load(); n > p && !f.peak.CompareAndSwap(p, n); p = f.peak.Load() {
	}
	f.entered <- struct{}{}
	if f.gate != nil {
		<-f.gate
	}
	_ = webproto.WriteRelayReply(ch, webproto.RelayReply{Status: 200, Body: req.Body})
}
