package remotesshit

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/termmirror"
)

const attachSubsystem = "superbench-attach"

// watched is a watcher harness whose server serves attach from hub.
func watched(t *testing.T) (*Watcher, *termmirror.Hub) {
	t.Helper()
	w, hub := NewWatcher(t, nil), termmirror.New(time.Now)
	w.Cfg.Mirror = hub
	return w, hub
}

// attach opens a superbench-attach channel on c and returns it.
func attach(t *testing.T, c *ssh.Client) ssh.Channel {
	t.Helper()
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(reqs)
	if ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{attachSubsystem})); !ok || err != nil {
		t.Fatalf("attach refused: %v", err)
	}
	return ch
}

// readUntil reads r until what it read contains want.
func readUntil(t *testing.T, r io.Reader, want string) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		var b bytes.Buffer
		buf := make([]byte, 4096)
		for !strings.Contains(b.String(), want) {
			n, err := r.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		got <- b.String()
	}()
	select {
	case s := <-got:
		if !strings.Contains(s, want) {
			t.Fatalf("read %q, want %q", s, want)
		}
		return s
	case <-time.After(10 * time.Second):
		t.Fatalf("never read %q", want)
	}
	return ""
}

func waitWatchers(t *testing.T, hub *termmirror.Hub, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if count, _ := hub.Watchers(TestBench); count == n {
			return
		}
		if time.Now().After(deadline) {
			count, who := hub.Watchers(TestBench)
			t.Fatalf("%d watchers %v, want %d", count, who, n)
		}
	}
}

// TestAttachStreamsRingThenLive: the stock ssh client's "ssh -s" gets the
// ring, then live output, as one stream.
func TestAttachStreamsRingThenLive(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatalf("ssh is required in CI: %v", err)
		}
		t.Skip("ssh not installed")
	}
	w, hub := watched(t)
	hub.Touch(TestBench, "agentpod:web")
	out := hub.Writer(TestBench)
	_, _ = out.Write([]byte("ring\r\n"))

	dir := t.TempDir()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := w.Auth.IssueWatcher(string(ssh.MarshalAuthorizedKey(signer.PublicKey())), ReadClaims(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	key, cert, kh := filepath.Join(dir, "key"), filepath.Join(dir, "key-cert.pub"), filepath.Join(dir, "known_hosts")
	write(t, key, string(pem.EncodeToMemory(block)))
	write(t, cert, issued.Line+"\n")
	_, port, err := net.SplitHostPort(w.ServeTCP(t))
	if err != nil {
		t.Fatal(err)
	}
	write(t, kh, "[127.0.0.1]:"+port+" "+w.Auth.HostKeyLine()+"\n")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", "-F", "/dev/null", "-s", "-i", key, "-o", "CertificateFile="+cert, "-o", "IdentitiesOnly=yes",
		"-o", "IdentityAgent=none", "-o", "UserKnownHostsFile="+kh, "-o", "StrictHostKeyChecking=yes", "-o", "BatchMode=yes",
		"-p", port, remoteca.Principal(TestBench)+"@127.0.0.1", attachSubsystem)
	var stderr bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stderr = dir, []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}, &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	got := readUntil(t, stdout, "ring\r\n")
	waitWatchers(t, hub, 2)
	_, _ = out.Write([]byte("live\r\n"))
	if got += readUntil(t, stdout, "live\r\n"); got != "ring\r\nlive\r\n" {
		t.Fatalf("attach read %q (%s)", got, stderr.String())
	}
}

// TestAttachIgnoresInput: bytes typed into an attach channel, its EOF, and
// pty, window-change, env, signal, shell and exec requests never reach the
// bench: nothing starts, the last write stays unknown, the ring never holds
// the bytes, and the channel keeps streaming.
func TestAttachIgnoresInput(t *testing.T) {
	w, hub := watched(t)
	c, _ := w.ConnectWatcher(t)
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(reqs)
	if ok, _ := ch.SendRequest("pty-req", true, ssh.Marshal(struct {
		Term                      string
		Cols, Rows, Width, Height uint32
		Modes                     string
	}{"xterm", 80, 24, 0, 0, ""})); !ok {
		t.Fatal("pty-req before attach refused") // accepted, as on any watcher channel, and never honoured
	}
	if ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{attachSubsystem})); !ok || err != nil {
		t.Fatalf("attach refused: %v", err)
	}
	waitWatchers(t, hub, 1)
	for _, r := range []struct {
		kind    string
		payload []byte
	}{
		{"window-change", ssh.Marshal(struct{ Cols, Rows, Width, Height uint32 }{100, 30, 0, 0})},
		{"env", ssh.Marshal(struct{ Name, Value string }{"LANG", "C"})},
		{"signal", ssh.Marshal(struct{ Signal string }{"INT"})},
		{"shell", nil},
		{"exec", ssh.Marshal(struct{ Command string }{"touch typed"})},
		{"subsystem", ssh.Marshal(struct{ Name string }{"sftp"})},
	} {
		if ok, err := ch.SendRequest(r.kind, true, r.payload); ok || err != nil {
			t.Fatalf("%s on an attach channel: %v %v", r.kind, ok, err)
		}
	}
	if _, err := ch.Write([]byte("typed\r\x03\x04")); err != nil {
		t.Fatal(err)
	}
	_ = ch.CloseWrite()
	_, _ = hub.Writer(TestBench).Write([]byte("still streaming\r\n"))
	readUntil(t, ch, "still streaming\r\n")
	if n := len(w.Launches.Started()); n != 0 {
		t.Fatalf("an attach channel started %d processes", n)
	}
	if _, ok := hub.LastWrite(TestBench); ok {
		t.Fatal("attach input recorded as a last write")
	}
	if got, _ := hub.Read(context.Background(), TestBench, 0, 0, 0); bytes.Contains(got.Data, []byte("typed")) {
		t.Fatalf("ring holds attach input: %q", got.Data)
	}
}

// TestAttachRefusedOnWriterCert: a writer's connection never attaches, nor
// does a watcher's on a server with no mirror.
func TestAttachRefusedOnWriterCert(t *testing.T) {
	w, hub := watched(t)
	writer, _ := w.Connect(t)
	s, err := writer.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestSubsystem(attachSubsystem); err == nil {
		t.Fatal("a writer certificate attached")
	}
	w.Cfg.Mirror = nil
	watcher, _ := w.ConnectWatcher(t)
	if s, err = watcher.NewSession(); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestSubsystem(attachSubsystem); err == nil {
		t.Fatal("attached with no mirror")
	}
	if count, _ := hub.Watchers(TestBench); count != 0 || len(w.Log.Snapshot()) != 0 {
		t.Fatalf("refused attaches: %d watchers, audit %+v", count, w.Log.Snapshot())
	}
	w.Cfg.Mirror = hub // positive control: the same watcher certificate, with a mirror
	watcher, _ = w.ConnectWatcher(t)
	attach(t, watcher)
	waitWatchers(t, hub, 1)
}

// TestAttachAudited: an attach session is a row of kind attach naming its
// grant and principal, with the bytes it sent counted.
func TestAttachAudited(t *testing.T) {
	w, hub := watched(t)
	c, _ := w.ConnectWatcher(t)
	ch := attach(t, c)
	waitWatchers(t, hub, 1)
	_, _ = hub.Writer(TestBench).Write([]byte("hello\r\n"))
	readUntil(t, ch, "hello\r\n")
	_ = ch.Close()
	rows := w.Log.WaitReasons(t, 1, "closed", 5*time.Second)
	if r := rows[0]; r.Kind != "attach" || r.Access != "read" || r.GrantID != TestGrant || r.Principal != "agentpod:watcher" || r.CommandName != "" || r.BytesOut != 7 || r.BytesIn != 0 {
		t.Fatalf("attach row %+v", r)
	}
	waitWatchers(t, hub, 0)
}

// TestAttachCountsAgainstWatcherCap: attach sessions take the watchers'
// MaxWatchSessionsPerBench slots.
func TestAttachCountsAgainstWatcherCap(t *testing.T) {
	w, hub := watched(t)
	c, _ := w.ConnectWatcher(t)
	for range remotessh.MaxWatchSessionsPerBench {
		attach(t, c)
	}
	waitWatchers(t, hub, remotessh.MaxWatchSessionsPerBench)
	if _, _, err := c.OpenChannel("session", nil); rejection(err) != ssh.ResourceShortage {
		t.Fatalf("attach past the watcher cap: %v", err)
	}
}

// TestRevokeEndsAttach: removing the viewer's grant ends its attach session
// within 12 s, and leaves the writer's connection open.
func TestRevokeEndsAttach(t *testing.T) {
	w, hub := watched(t)
	addr := w.ServeTCP(t)
	c := w.DialTCP(t, addr, CertSigner(t, w.WatchKey, w.WatchIssued))
	writer := w.DialTCP(t, addr, CertSigner(t, w.Key, w.Issued))
	attach(t, c)
	waitWatchers(t, hub, 1)
	w.Grant.Set(remotestate.ErrRevoked)
	if !ClosedWithin(c, 12*time.Second) {
		t.Fatal("attach open 12 s after revocation")
	}
	w.Log.WaitReasons(t, 1, "revoked", time.Second)
	waitWatchers(t, hub, 0)
	if ClosedWithin(writer, 1500*time.Millisecond) {
		t.Fatal("revoking the watcher closed the writer")
	}
}

// TestAttachFellBehind: a client that stops reading is dropped without
// holding up the writer, and told so on stderr when it reads again.
func TestAttachFellBehind(t *testing.T) {
	w, hub := watched(t)
	c, _ := w.ConnectWatcher(t)
	ch := attach(t, c)
	waitWatchers(t, hub, 1)
	out, chunk := hub.Writer(TestBench), bytes.Repeat([]byte("x"), 32<<10)
	for i := 0; ; i++ {
		if count, _ := hub.Watchers(TestBench); count == 0 {
			break
		}
		if i > 1024 {
			t.Fatal("a stalled attach was never dropped")
		}
		_, _ = out.Write(chunk)
	}
	stderr := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(ch.Stderr()); stderr <- b }()
	_, _ = io.Copy(io.Discard, ch)
	if got := string(<-stderr); got != "superbench: you fell behind; attach again\r\n" {
		t.Fatalf("stderr %q", got)
	}
}

// TestAttachStalledClientClosed: a dropped client that never reads again has
// its channel closed by the server within the attach grace (5 s), and its
// audit row ends.
func TestAttachStalledClientClosed(t *testing.T) {
	w, hub := watched(t)
	c, _ := w.ConnectWatcher(t)
	attach(t, c) // never read
	waitWatchers(t, hub, 1)
	out, chunk := hub.Writer(TestBench), bytes.Repeat([]byte("x"), 32<<10)
	for i := 0; ; i++ {
		if count, _ := hub.Watchers(TestBench); count == 0 {
			break
		}
		if i > 1024 {
			t.Fatal("a stalled attach was never dropped")
		}
		_, _ = out.Write(chunk)
		time.Sleep(2 * time.Millisecond) // paced: the server fills the client's window before the Sub drops
	}
	dropped := time.Now()
	// The row ends "exit" or, when the closed channel ends the request loop
	// first, "closed": either way within the grace.
	var rows []remoteschema.SessionRecord
	for rows = w.Log.Snapshot(); len(rows) != 1 || rows[0].EndReason == ""; rows = w.Log.Snapshot() {
		if time.Since(dropped) > 8*time.Second {
			t.Fatalf("stalled attach still open 8 s after its drop: %+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if took := time.Since(dropped); took < 4*time.Second || took > 7*time.Second {
		t.Fatalf("stalled attach closed %v after its drop, want about 5 s", took)
	}
	if r := rows[0]; r.Kind != "attach" || r.EndReason != "exit" && r.EndReason != "closed" {
		t.Fatalf("row %+v", r)
	}
}
