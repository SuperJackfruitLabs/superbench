package remoteca

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

const (
	ExtensionName      = "superbench-lease@superbench.dev"
	WatchExtensionName = "superbench-watch@superbench.dev"
	WriterValidity     = 30 * time.Minute
	WatcherValidity    = 15 * time.Minute
	ClockSkew          = time.Minute // ValidAfter = now - ClockSkew
	permitPTY          = "permit-pty"
	maxSigned          = 1<<63 - 1 // Serials and generations fit SQLite's signed INTEGER.
	modeRead           = "read"
	modeWrite          = "write"
)

var (
	userPattern = regexp.MustCompile(`^b-[a-f0-9]{32}$`)
	hex32       = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// Claims are what a certificate binds. Mode "write" carries the lease's
// opaque ID, generation and execution, never its token, and for a key-list
// writer also its write grant's ID and principal; Mode "read" carries
// the watch grant's ID and principal and no lease field.
type Claims struct {
	BenchID, Mode, LeaseID string
	Generation             uint64
	ExecutionID            string
	GrantID, Principal     string
}

// Principal is the single SSH user and principal for a bench.
func Principal(benchID string) string { return "b-" + benchID }

// Issued is a signed certificate in authorized_keys form, with the
// client key's fingerprint.
type Issued struct {
	Line                    string
	Serial                  uint64
	Fingerprint             string
	ValidAfter, ValidBefore time.Time
}

// IssueWriter signs a 30-minute writer certificate for the client key. Its
// claims name a lease; Mode is "write" or empty. A socket writer sets no
// grant field; a key-list writer sets both its write grant and principal.
func (a *Authority) IssueWriter(authorizedKey string, c Claims, now time.Time) (Issued, error) {
	keyed := hex32.MatchString(c.GrantID) && benchlabels.ValidPrincipal(c.Principal)
	if c.Mode != "" && c.Mode != modeWrite || !keyed && (c.GrantID != "" || c.Principal != "") || !hex32.MatchString(c.LeaseID) || !hex32.MatchString(c.ExecutionID) || c.Generation < 1 || c.Generation > maxSigned {
		return Issued{}, fmt.Errorf("%w: invalid claims", ErrCertificate)
	}
	return a.issue(authorizedKey, c.BenchID, c.LeaseID, WriterValidity, ExtensionName, formatExtension(c), now)
}

// IssueWatcher signs a 15-minute read certificate bound to one watch grant
// and principal. Its claims carry Mode "read" and no lease field. Whether the
// grant covers the bench is the caller's check; Verify refuses read
// certificates unless AllowWatchers(true).
func (a *Authority) IssueWatcher(authorizedKey string, c Claims, now time.Time) (Issued, error) {
	if c.Mode != modeRead || c.LeaseID != "" || c.ExecutionID != "" || c.Generation != 0 || !hex32.MatchString(c.GrantID) || !benchlabels.ValidPrincipal(c.Principal) {
		return Issued{}, fmt.Errorf("%w: invalid claims", ErrCertificate)
	}
	return a.issue(authorizedKey, c.BenchID, c.GrantID, WatcherValidity, WatchExtensionName, formatWatch(c), now)
}

// AllowWatchers turns acceptance of read certificates on or off. It is set
// once at start; the default refuses them.
func (a *Authority) AllowWatchers(on bool) { a.watchers.Store(on) }

func (a *Authority) issue(authorizedKey, benchID, keyID string, validity time.Duration, extension, value string, now time.Time) (Issued, error) {
	key, err := parseClientKey(authorizedKey)
	if err != nil {
		return Issued{}, err
	}
	if m := key.Marshal(); bytes.Equal(m, a.ca.PublicKey().Marshal()) || bytes.Equal(m, a.host.PublicKey().Marshal()) {
		return Issued{}, fmt.Errorf("%w: client key is one of benchd's own keys", ErrKey)
	}
	if !hex32.MatchString(benchID) {
		return Issued{}, fmt.Errorf("%w: invalid claims", ErrCertificate)
	}
	after, before := now.Add(-ClockSkew), now.Add(validity)
	if after.Unix() <= 0 {
		return Issued{}, fmt.Errorf("%w: clock before the epoch", ErrCertificate)
	}
	serial, err := randomSerial()
	if err != nil {
		return Issued{}, err
	}
	cert := &ssh.Certificate{
		Key:             key,
		Serial:          serial,
		CertType:        ssh.UserCert,
		KeyId:           keyID,
		ValidPrincipals: []string{Principal(benchID)},
		ValidAfter:      uint64(after.Unix()),
		ValidBefore:     uint64(before.Unix()),
		Permissions: ssh.Permissions{
			CriticalOptions: map[string]string{},
			Extensions:      map[string]string{permitPTY: "", extension: value},
		},
	}
	if err := cert.SignCert(rand.Reader, a.ca); err != nil {
		return Issued{}, err
	}
	// Never hand out what Verify would refuse.
	if _, _, err := a.Verify(Principal(benchID), cert, now); err != nil {
		return Issued{}, err
	}
	return Issued{
		Line:        strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert))),
		Serial:      serial,
		Fingerprint: ssh.FingerprintSHA256(key),
		ValidAfter:  time.Unix(int64(cert.ValidAfter), 0),
		ValidBefore: time.Unix(int64(cert.ValidBefore), 0),
	}, nil
}

// Verify accepts only a user certificate signed by this CA, for exactly the
// one principal user, inside its window, with no critical options and no
// extension but permit-pty and exactly one of the lease and watch extensions.
// A lease extension must be well formed with its lease ID as the key ID and a
// window of at most 31 minutes; a watch extension, only while watchers are
// allowed, must be well formed with its grant ID as the key ID and a window of
// at most 16 minutes. Lease and grant state are the caller's check.
func (a *Authority) Verify(user string, key ssh.PublicKey, now time.Time) (Claims, *ssh.Certificate, error) {
	refuse := func(why string) (Claims, *ssh.Certificate, error) {
		return Claims{}, nil, fmt.Errorf("%w: %s", ErrCertificate, why)
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok || cert == nil {
		return refuse("not a certificate")
	}
	if cert.CertType != ssh.UserCert || cert.SignatureKey == nil || !bytes.Equal(cert.SignatureKey.Marshal(), a.ca.PublicKey().Marshal()) {
		return refuse("not a user certificate from this CA")
	}
	if !userPattern.MatchString(user) || len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != user {
		return refuse("principal does not name this bench")
	}
	if len(cert.CriticalOptions) != 0 {
		return refuse("critical options present")
	}
	for name, value := range cert.Extensions {
		if name != permitPTY && name != ExtensionName && name != WatchExtensionName || name == permitPTY && value != "" {
			return refuse("unexpected extension")
		}
	}
	lease, write := cert.Extensions[ExtensionName]
	watch, read := cert.Extensions[WatchExtensionName]
	if write == read {
		return refuse("not exactly one of the lease and watch extensions")
	}
	validity := WriterValidity
	if read {
		if !a.watchers.Load() {
			return refuse("watchers are off")
		}
		validity = WatcherValidity
	}
	checker := ssh.CertChecker{Clock: func() time.Time { return now }}
	if err := checker.CheckCert(user, cert); err != nil {
		return refuse("signature or validity window")
	}
	if cert.ValidBefore == ssh.CertTimeInfinity || cert.ValidBefore <= cert.ValidAfter || cert.ValidBefore-cert.ValidAfter > uint64((validity+ClockSkew)/time.Second) {
		return refuse("validity window too long")
	}
	if t := cert.Key.Type(); t != ssh.KeyAlgoED25519 && t != ssh.KeyAlgoECDSA256 {
		return refuse("certified key type")
	}
	var c Claims
	if read {
		if c, ok = parseWatch(watch); !ok || cert.KeyId != c.GrantID {
			return refuse("watch extension")
		}
	} else if c, ok = parseExtension(lease); !ok || cert.KeyId != c.LeaseID {
		return refuse("lease extension")
	}
	c.BenchID = user[2:]
	return c, cert, nil
}

func formatExtension(c Claims) string {
	v := "v1 write " + c.LeaseID + " " + strconv.FormatUint(c.Generation, 10) + " " + c.ExecutionID
	if c.GrantID != "" {
		v += " " + c.GrantID + " " + c.Principal
	}
	return v
}

// parseExtension reads exactly "v1 write <lease> <generation> <execution>",
// a socket writer's, or that with " <grant id> <principal>", a key-list
// writer's.
func parseExtension(v string) (Claims, bool) {
	f := strings.Split(v, " ")
	if len(f) != 5 && len(f) != 7 || f[0] != "v1" || f[1] != "write" || !hex32.MatchString(f[2]) || !hex32.MatchString(f[4]) {
		return Claims{}, false
	}
	g, err := strconv.ParseUint(f[3], 10, 64)
	if err != nil || g < 1 || g > maxSigned || strconv.FormatUint(g, 10) != f[3] {
		return Claims{}, false
	}
	c := Claims{Mode: modeWrite, LeaseID: f[2], Generation: g, ExecutionID: f[4]}
	if len(f) == 7 {
		if !hex32.MatchString(f[5]) || !benchlabels.ValidPrincipal(f[6]) {
			return Claims{}, false
		}
		c.GrantID, c.Principal = f[5], f[6]
	}
	return c, true
}

func formatWatch(c Claims) string { return "v1 read " + c.GrantID + " " + c.Principal }

// parseWatch reads exactly "v1 read <grant> <principal>".
func parseWatch(v string) (Claims, bool) {
	f := strings.Split(v, " ")
	if len(f) != 4 || f[0] != "v1" || f[1] != modeRead || !hex32.MatchString(f[2]) || !benchlabels.ValidPrincipal(f[3]) {
		return Claims{}, false
	}
	return Claims{Mode: modeRead, GrantID: f[2], Principal: f[3]}, true
}

func randomSerial() (uint64, error) {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		if s := binary.BigEndian.Uint64(b[:]) & maxSigned; s != 0 {
			return s, nil
		}
	}
}
