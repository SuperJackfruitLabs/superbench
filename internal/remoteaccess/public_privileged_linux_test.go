//go:build linux && serviceidentityfixture

package remoteaccess

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
)

// guardPrivateNet requires the root identity fixture runner: root, the
// explicit fixture variable and a network namespace of its own, which this
// fixture may bring loopback up in and bind a second loopback address of.
func guardPrivateNet(t *testing.T) {
	t.Helper()
	if os.Getuid() != 0 || os.Geteuid() != 0 || os.Getenv("SUPERBENCH_IDENTITY_FIXTURE") != "1" {
		t.Fatal("explicit root identity fixture required")
	}
	original, err := os.Readlink("/proc/1/ns/net")
	current, currentErr := os.Readlink("/proc/self/ns/net")
	if err != nil || currentErr != nil || os.Getenv("SUPERBENCH_IDENTITY_ORIGINAL_NET") != original || !strings.HasPrefix(original, "net:[") || current == original {
		t.Fatal("fixture requires a verified private net namespace")
	}
	for _, bin := range []string{"ssh", "ip", "unshare"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("%s is required as root: %v", bin, err)
		}
	}
	if out, err := exec.Command("ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
		t.Fatalf("ip link set lo up: %v %s", err, out)
	}
}

// foreignCertificate is a certificate for c's key as user, signed by a CA
// the server never trusted: a well-formed client that fails authentication.
func foreignCertificate(t *testing.T, c client, user string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{Key: c.signer.PublicKey(), Serial: 1, CertType: ssh.UserCert, KeyId: "foreign",
		ValidPrincipals: []string{user}, ValidAfter: uint64(time.Now().Add(-time.Minute).Unix()), ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	return string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(cert)))
}

// banner is what `ssh -v` prints once it read the server's version line.
const banner = "remote software version"

// As root in a private network namespace, with stock OpenSSH from one
// loopback source (127.0.0.1) to a second loopback address (127.0.0.2):
// with remote_access_public off Serve opens one port; on, two, and one
// certificate serves on both. MaxFailures failed authentications on the
// public port block the source, so its next connection, even with a good
// certificate, closes before the banner, while a live fleet session goes on
// and new fleet writer and watcher sessions from the same source work. The
// test clock (WithLimitClock) shows the block holding just inside BlockFor
// and lifted after it, without waiting.
func TestInstalledPublicListener(t *testing.T) {
	guardPrivateNet(t)
	off := publicFixture(t, "", false, "card")
	if got := opened(t, off); !slices.Equal(got, []int{portOf(t, off.addr)}) {
		t.Fatalf("remote_access_public off: listeners %v, want only the fleet's %s", got, off.addr)
	}
	if s, body := off.status(t, "card"); slices.Contains(s.Features, "public") || s.PublicAddress != "" {
		t.Fatalf("status with remote_access_public off: %s", body)
	}
	t.Log("PUBLIC_OFF_ONE_PORT")

	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	public := "127.0.0.2:" + freePort(t)
	f := publicFixture(t, public, true, "card")
	var shift atomic.Int64
	f.access.WithLimitClock(func() time.Time { return time.Now().Add(time.Duration(shift.Load())) })
	want := []int{portOf(t, f.addr), portOf(t, public)}
	slices.Sort(want)
	if got := opened(t, f); !slices.Equal(got, want) {
		t.Fatalf("remote_access_public on: listeners %v, want %v", got, want)
	}
	if !strings.Contains(logged.String(), "remote access: public listener on "+public+", host key ") {
		t.Fatalf("log %q", logged.String())
	}
	src := []string{"-b", "127.0.0.1"} // every client connects from this one source
	c := newClient(t)
	cred, _ := f.credential(t, "card", c)
	if cred.PublicAddress != public || cred.Address != f.addr {
		t.Fatalf("credential %+v", cred)
	}
	fleet, door := f.at(t, c, cred, f.addr), f.at(t, c, cred, public)
	for _, s := range []*stock{fleet, door} {
		if out, errOut, err := s.run(t, cred.User, src, "echo ok"); err != nil || out != "ok\n" {
			t.Fatalf("%s:%s: %q %v %s", s.host, s.port, out, err, errOut)
		}
	}
	t.Logf("listeners on %s and %s; one certificate serves on both", f.addr, public)
	t.Log("PUBLIC_TWO_LISTENERS")

	l := fleet.start(t, cred.User, src, "echo started; exec sleep 60")
	if l.first != "started" {
		t.Fatalf("fleet session: first line %q", l.first)
	}
	bad := f.at(t, c, cred, public)
	bad.certificate(t, foreignCertificate(t, c, cred.User))
	verbose := append([]string{"-v"}, src...)
	for i := 1; i <= remotelimit.MaxFailures; i++ {
		_, errOut, err := bad.run(t, cred.User, verbose, "echo ran")
		if err == nil || !strings.Contains(errOut, banner) || !strings.Contains(errOut, "Permission denied") {
			t.Fatalf("failed attempt %d: %v\n%s", i, err, errOut)
		}
		if i < remotelimit.MaxFailures {
			time.Sleep(200 * time.Millisecond) // the server counts it once the client has gone
		}
	}
	blocked := "remote public: blocked 127.0.0.1/32 for 10m after 10 failed authentications"
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logged.String(), blocked); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("log %q lacks %q", logged.String(), blocked)
		}
	}
	closedBeforeBanner := func(when string) {
		t.Helper()
		_, errOut, err := door.run(t, cred.User, verbose, "echo ran")
		if err == nil || strings.Contains(errOut, banner) || strings.Contains(errOut, "Connection refused") ||
			!strings.Contains(errOut, "Connection closed") && !strings.Contains(errOut, "reset") {
			t.Fatalf("%s: a good certificate from the blocked source was not accepted then closed before the banner: %v\n%s", when, err, errOut)
		}
		// The same at TCP: the dial is accepted, then EOF or a reset before any byte.
		d := net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}}
		c, err := d.Dial("tcp", public)
		if err != nil {
			t.Fatalf("%s: dial from the blocked source: %v", when, err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if n, err := c.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("%s: read from the blocked source: %d bytes, %v", when, n, err)
		}
	}
	closedBeforeBanner("attempt 11")
	t.Logf("%s; attempt 11, with a good certificate, closed before the banner", blocked)

	if !l.running() {
		t.Fatalf("the live fleet session ended during the block: %v %s", l.err, l.stderr.String())
	}
	if out, errOut, err := fleet.run(t, cred.User, src, "echo ok"); err != nil || out != "ok\n" {
		t.Fatalf("fleet writer during the block: %q %v %s", out, err, errOut)
	}
	f.grant(t, "card")
	wc := newClient(t)
	w := f.watcher(t, "card", wc)
	if out, errOut, err := f.watching(t, wc, w).run(t, w.User, src, "echo ok"); err != nil || out != "ok\n" || w.Address != f.addr {
		t.Fatalf("fleet watcher during the block (%s): %q %v %s", w.Address, out, err, errOut)
	}
	t.Log("live fleet session kept; new fleet writer and watcher sessions from 127.0.0.1 work")
	t.Log("PUBLIC_FLEET_UNAFFECTED")

	shift.Store(int64(remotelimit.BlockFor - time.Minute))
	closedBeforeBanner("one minute before BlockFor ends")
	shift.Store(int64(remotelimit.BlockFor + time.Second))
	if out, errOut, err := door.run(t, cred.User, verbose, "echo ok"); err != nil || out != "ok\n" || !strings.Contains(errOut, banner) {
		t.Fatalf("after BlockFor: %q %v %s", out, err, errOut)
	}
	t.Log("block held one minute before BlockFor ended and lifted after it (test clock)")
	t.Log("PUBLIC_BLOCK")
}
