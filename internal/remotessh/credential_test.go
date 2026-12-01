package remotessh

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

var alice = remotestate.Caller{Key: "alice-laptop", Principal: "alice"}

// Door is a fake key list: it lists keys by fingerprint and records each
// Answer ("key|public key|command"), which waits on gate when one is set, and
// each AnswerOIDC ("oidc|public key|mode key|token").
type Door struct {
	mu      sync.Mutex
	oidc    bool
	listed  map[string]remotestate.Caller
	lookups int
	asked   []string
	gate    chan struct{}
	reply   []byte
	exit    uint32
}

func (d *Door) Lookup(fingerprint string) (remotestate.Caller, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lookups++
	c, ok := d.listed[fingerprint]
	return c, ok
}

func (d *Door) Answer(_ context.Context, c remotestate.Caller, publicKey, command string) ([]byte, uint32) {
	d.mu.Lock()
	d.asked = append(d.asked, c.Key+"|"+publicKey+"|"+command)
	gate, reply, exit := d.gate, d.reply, d.exit
	d.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return reply, exit
}

func (d *Door) OIDC() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.oidc }

func (d *Door) AnswerOIDC(_ context.Context, publicKey string, cmd remoteproto.DoorCommand, token []byte) ([]byte, uint32) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, "oidc|"+publicKey+"|"+cmd.Mode+" "+cmd.Key+"|"+string(token))
	return d.reply, d.exit
}

func (d *Door) list(key ssh.Signer) {
	d.mu.Lock()
	d.listed[ssh.FingerprintSHA256(key.PublicKey())] = alice
	d.mu.Unlock()
}

func (d *Door) counts() (int, []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lookups, append([]string(nil), d.asked...)
}

// NewCredential is a harness whose door lists the harness key as alice.
func NewCredential(t testing.TB) (*Harness, *Door) {
	t.Helper()
	h := NewHarness(t, nil)
	d := &Door{listed: map[string]remotestate.Caller{}, reply: []byte(`{"ok":true}` + "\n")}
	d.list(h.Key)
	h.Cfg.Credential = d
	return h, d
}

func (h *Harness) ConnectCredential(t *testing.T) (*ssh.Client, <-chan struct{}) {
	t.Helper()
	c, done, err := h.DialPipe(t, CredentialUser, ssh.PublicKeys(h.Key))
	if err != nil {
		t.Fatal(err)
	}
	return c, done
}

// refusedAuth requires every offer to fail authentication, and nothing to
// reach an answer or a session. It returns the door's lookup count.
func (h *Harness) refusedAuth(t *testing.T, d *Door, user string, offers ...[]ssh.Signer) int {
	t.Helper()
	for i, signers := range offers {
		if _, _, err := h.DialPipe(t, user, ssh.PublicKeys(signers...)); err == nil {
			t.Fatalf("offer %d authenticated %s", i, user)
		}
	}
	h.nothingLaunched(t, d, 0)
	n, _ := d.counts()
	return n
}

// nothingLaunched requires answers Answer calls, and no launch, lease
// check, session row or registered connection.
func (h *Harness) nothingLaunched(t *testing.T, d *Door, answers int) {
	t.Helper()
	_, asked := d.counts()
	if n, a, rows, reg := len(h.Launches.Started()), h.Lease.Count(), len(h.Log.Snapshot()), h.Reg.Len(); n+a+rows+reg != 0 || len(asked) != answers {
		t.Fatalf("launches %d, admits %d, session rows %d, registered %d, answers %q", n, a, rows, reg, asked)
	}
}

func TestCredentialUserRefusedWhenOff(t *testing.T) {
	h, d := NewCredential(t)
	h.Cfg.Credential = nil
	if n := h.refusedAuth(t, d, CredentialUser, []ssh.Signer{h.Key}); n != 0 {
		t.Fatalf("%d lookups with the door off", n)
	}
}

func TestCredentialUnlistedKeyRefused(t *testing.T) {
	h, d := NewCredential(t)
	h.refusedAuth(t, d, CredentialUser, []ssh.Signer{NewKey(t)})
}

// Review Focus 1: OpenSSH offers a certificate beside the key first.
func TestCredentialRefusesCertificateOffer(t *testing.T) {
	h, d := NewCredential(t)
	cert := CertSigner(t, h.Key, h.Issued)
	d.list(cert) // refused even were a certificate's own fingerprint listed
	// Refused offers count toward maxKeyOffers: past them, even the listed key is refused.
	many := []ssh.Signer{}
	for range maxKeyOffers {
		many = append(many, cert)
	}
	h.refusedAuth(t, d, CredentialUser, []ssh.Signer{cert}, append(many, h.Key))
	c, _, err := h.DialPipe(t, CredentialUser, ssh.PublicKeys(cert, h.Key))
	if err != nil {
		t.Fatal("the listed key after a refused certificate:", err)
	}
	_ = c.Close()
}

func TestPlainKeyStillRefusedForBenchUser(t *testing.T) {
	h, d := NewCredential(t)
	if n := h.refusedAuth(t, d, remoteca.Principal(TestBench), []ssh.Signer{h.Key}); n != 0 {
		t.Fatalf("the key list was consulted for a bench user (%d lookups)", n)
	}
}

// Review Focus 2: nothing but one exec of at most 512 bytes is answered.
func TestCredentialUserNeverLaunches(t *testing.T) { credentialNeverLaunches(t, false) }

// M5 Review Focus 5: an unlisted key with OIDC on gets no more; its read
// goes to Answer as no caller (refused there), with stdin never read.
func TestUnlistedKeyOnlyOIDC(t *testing.T) { credentialNeverLaunches(t, true) }

func credentialNeverLaunches(t *testing.T, unlisted bool) {
	h, d := NewCredential(t)
	if unlisted {
		d.oidc = true
		clear(d.listed)
	}
	d.gate = make(chan struct{})
	c, done := h.ConnectCredential(t)
	var once sync.Once
	release := func() { once.Do(func() { close(d.gate) }) }
	t.Cleanup(release) // before the pipe's cleanup, which waits for the answer
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	forward := ssh.Marshal(struct {
		Addr string
		Port uint32
	}{"127.0.0.1", 0})
	if ok, _, err := c.SendRequest("tcpip-forward", true, forward); ok || err != nil {
		t.Fatalf("tcpip-forward: %v %v", ok, err)
	}
	if _, err := c.Dial("tcp", "127.0.0.1:9"); err == nil {
		t.Fatal("direct-tcpip accepted")
	}
	if _, _, err := c.OpenChannel("session", nil); err == nil {
		t.Fatal("a second session channel accepted")
	}
	for kind, payload := range map[string][]byte{
		"pty-req": ssh.Marshal(ptyRequestMsg{Term: "xterm", Cols: 80, Rows: 24}), "shell": nil,
		"subsystem": ssh.Marshal(subsystemMsg{"sftp"}), "env": ssh.Marshal(struct{ K, V string }{"A", "B"}),
		"x11-req": nil, "auth-agent-req@openssh.com": nil, "exec": ssh.Marshal(execMsg{"read " + strings.Repeat("k", 508)}),
	} {
		if ok, err := s.SendRequest(kind, true, payload); ok || err != nil {
			t.Errorf("%s: %v %v", kind, ok, err)
		}
	}
	for i, want := range []bool{true, false} { // a second exec is refused
		if ok, err := s.SendRequest("exec", true, ssh.Marshal(execMsg{"read card"})); ok != want || err != nil {
			t.Fatalf("exec %d: %v %v", i, ok, err)
		}
	}
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection stayed open after its answer")
	}
	if _, asked := d.counts(); len(asked) != 1 || !strings.HasSuffix(asked[0], "|read card") || strings.HasPrefix(asked[0], "|") != unlisted {
		t.Fatalf("answers %q", asked)
	}
	h.nothingLaunched(t, d, 1)
}

func TestCredentialConnectionTimesOut(t *testing.T) {
	if (Config{}).credentialWait() != CredentialTimeout || CredentialTimeout != 30*time.Second {
		t.Fatalf("default credential timeout %v", (Config{}).credentialWait())
	}
	h, d := NewCredential(t)
	h.Cfg.credentialTimeout = 300 * time.Millisecond
	if c, _ := h.ConnectCredential(t); !ClosedWithin(c, 3*time.Second) {
		t.Fatal("an idle credential connection outlived its timeout")
	}
	h.nothingLaunched(t, d, 0)
}

// waitCredentials waits until n credential slots are taken.
func (h *Harness) waitCredentials(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		h.Reg.mu.Lock()
		taken := h.Reg.creds
		h.Reg.mu.Unlock()
		if taken == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d credential slots taken, want %d", taken, n)
		}
	}
}

func TestCredentialSlotsBounded(t *testing.T) {
	h, _ := NewCredential(t)
	var open []*ssh.Client
	for range MaxCredentialConns {
		c, _ := h.ConnectCredential(t)
		open = append(open, c)
	}
	h.waitCredentials(t, MaxCredentialConns)
	if c, _, err := h.DialPipe(t, CredentialUser, ssh.PublicKeys(h.Key)); err == nil && !ClosedWithin(c, 2*time.Second) {
		t.Fatal("a ninth credential connection stayed open")
	}
	for i, c := range open {
		if ClosedWithin(c, 10*time.Millisecond) {
			t.Fatalf("credential connection %d closed", i)
		}
	}
	h.Connect(t) // a writer is still admitted
	_ = open[0].Close()
	h.waitCredentials(t, MaxCredentialConns-1)
	if c, _ := h.ConnectCredential(t); ClosedWithin(c, 100*time.Millisecond) {
		t.Fatal("a freed slot was not reused")
	}
}

// exec runs command on a new credential connection, after before: its
// stdout and exit status. The connection must close after the answer.
func (h *Harness) exec(t *testing.T, before func(), command string) ([]byte, int) {
	t.Helper()
	c, _ := h.ConnectCredential(t)
	before()
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Output(command)
	var status *ssh.ExitError
	if err != nil && !errors.As(err, &status) {
		t.Fatal(err)
	}
	if !ClosedWithin(c, 5*time.Second) {
		t.Fatal("the connection stayed open after its answer")
	}
	if status != nil {
		return out, status.ExitStatus()
	}
	return out, 0
}

// An unlisted key is looked at again too: OIDC may have gone off.
func TestCredentialRelookupBeforeAnswer(t *testing.T) {
	for _, command := range []string{"read card", "oidc read card"} {
		h, d := NewCredential(t)
		if d.oidc = command != "read card"; d.oidc {
			clear(d.listed)
		}
		out, exit := h.exec(t, func() { d.mu.Lock(); clear(d.listed); d.oidc = false; d.mu.Unlock() }, command)
		if exit != 1 || len(out) != 0 {
			t.Fatalf("%s: unlisted after authentication: %q exit %d", command, out, exit)
		}
		h.nothingLaunched(t, d, 0)
	}
}

func TestCredentialExecAnswers(t *testing.T) {
	for _, want := range []uint32{0, 1} {
		h, d := NewCredential(t)
		d.reply, d.exit = []byte(`{"ok":false,"code":"forbidden"}`+"\n"), want
		out, exit := h.exec(t, func() {}, "write card")
		public := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(h.Key.PublicKey())))
		if _, asked := d.counts(); exit != int(want) || !bytes.Equal(out, d.reply) || len(asked) != 1 || asked[0] != alice.Key+"|"+public+"|write card" {
			t.Fatalf("exit %d (want %d): %q, answers %q", exit, want, out, asked)
		}
		h.nothingLaunched(t, d, 1)
	}
}

// Review Focus 5: the token is stdin to EOF, at most MaxDoorToken bytes; one
// more is answered at once; stdin never closed is closed at the timeout.
func TestOIDCStdinBounds(t *testing.T) {
	h, d := NewCredential(t)
	d.oidc, h.Cfg.credentialTimeout = true, 2*time.Second
	clear(d.listed)
	public := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(h.Key.PublicKey())))
	for i, n := range []int{remoteproto.MaxDoorToken, remoteproto.MaxDoorToken + 1, 7} {
		c, _ := h.ConnectCredential(t)
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		in, _ := s.StdinPipe()
		var out bytes.Buffer
		s.Stdout = &out
		if err := s.Start("oidc read card"); err != nil {
			t.Fatal(err)
		}
		token := strings.Repeat("t", n)
		if _, err := in.Write([]byte(token)); err != nil || n == remoteproto.MaxDoorToken && in.Close() != nil {
			t.Fatal(err)
		}
		_ = s.Wait()
		_, asked := d.counts()
		if i == 2 { // no EOF and no more than MaxDoorToken: never answered
			if !ClosedWithin(c, 4*time.Second) || len(asked) != 2 || out.Len() != 0 {
				t.Fatalf("an unfinished token: answers %d, out %q", len(asked), out.Bytes())
			}
			continue
		}
		if !bytes.Equal(out.Bytes(), d.reply) || len(asked) != i+1 || asked[i] != "oidc|"+public+"|read card|"+token {
			t.Fatalf("token of %d bytes: out %q, %d answers", n, out.Bytes(), len(asked))
		}
	}
	h.nothingLaunched(t, d, 2)
}
