// Package activation reads the root-owned switches that turn on benchd's
// default-off v2 paths. Only the fixed installed file can set them: no request,
// environment variable or command-line flag reaches this package.
package activation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// FixedPath is the only activation document benchd reads.
	FixedPath = "/etc/superbench/activation.json"
	Version   = "superbench.activation.v1"
	MaxSize   = 4 << 10
	// DefaultReclaimIdleHours is the idle grace of a Fresh bench when
	// fresh_payload is on and fresh_reclaim_idle_hours is omitted.
	DefaultReclaimIdleHours = 24
	// MaxReclaimIdleHours bounds the grace at one year; 0 disables the sweep.
	MaxReclaimIdleHours = 8760
)

var ErrActivation = errors.New("invalid activation file")

// The fixed-file refusals, in the order ReadFixed checks them (owner last, so
// a test file the test user owns shows every other refusal). Each wraps
// ErrActivation.
var (
	ErrFixedSymlink = fmt.Errorf("%w: a symlink", ErrActivation)
	ErrFixedType    = fmt.Errorf("%w: not a regular file", ErrActivation)
	ErrFixedLinks   = fmt.Errorf("%w: not exactly one link", ErrActivation)
	ErrFixedMode    = fmt.Errorf("%w: group or world writable", ErrActivation)
	ErrFixedSize    = fmt.Errorf("%w: empty or too large", ErrActivation)
	ErrFixedOwner   = fmt.Errorf("%w: not root-owned", ErrActivation)
)

// Switches are all false unless the installed file sets them explicitly.
type Switches struct {
	FreshPayload            bool // bench.Store Fresh payload layout
	FiniteIO                bool // finite-I/O profile on v2 run and receipt lookup
	ReceiptLookup           bool // POST /v2/receipts/lookup
	Cancellation            bool // v2 cancel requests and the operation reconciler
	RegistrationObservation bool // POST /v2/registrations/observe
	// ReclaimIdleHours is fresh_reclaim_idle_hours, set only when the file names
	// it (ReclaimIdleSet). It is a setting of fresh_payload, not a path of its own.
	ReclaimIdleHours uint32
	ReclaimIdleSet   bool
	// RemoteAccess starts the fleet-facing remote bench listener; it needs
	// fresh_payload and RemoteFleetAddress.
	RemoteAccess bool
	// RemoteFleetAddress is remote_fleet_address, the one fleet listener
	// address. Zero (invalid) unless the file names it.
	RemoteFleetAddress netip.AddrPort
	// RemoteWatchers turns on read-only watchers and watch grants; it needs
	// remote_access.
	RemoteWatchers bool
	// RemoteKeys turns on the operator key list and the credential user; it
	// needs remote_access.
	RemoteKeys bool
	// RemoteOIDC turns on token verification against the policy file's
	// issuers; it needs remote_access.
	RemoteOIDC bool
	// RemotePublic starts the public SSH listener; it needs remote_access and
	// RemotePublicAddress.
	RemotePublic bool
	// RemotePublicAddress is remote_public_address, the one public listener
	// address. Zero (invalid) unless the file names it.
	RemotePublicAddress netip.AddrPort
	// WebRelay builds the web handler for relay keys alone, with no web
	// address and no socket relay uid; it needs remote_access, remote_watchers,
	// remote_keys and remote_oidc. It may be on with or without Web.
	WebRelay bool
	// Web turns on the web reader's read path; it needs remote_access,
	// remote_watchers, a way to sign in (remote_keys or remote_oidc) and
	// WebAddress. Zero WebAddress (invalid) unless the file names it.
	Web        bool
	WebAddress netip.AddrPort
	// WebTLSCert and WebTLSKey are absolute paths, both set or both empty.
	WebTLSCert, WebTLSKey string
	// WebPublicURL is web_public_url, the origin browsers use: https://<host>
	// or https://<host>:<port> (":443" dropped), or empty.
	WebPublicURL string
	// WebACME has bench-web obtain its certificate for WebPublicURL's host
	// itself (TLS-ALPN-01 on port 443); WebACMEEmail is the ACME contact.
	WebACME      bool
	WebACMEEmail string
}

// Any reports whether at least one default-off path is enabled. The idle
// grace is not a path: Check refuses it without fresh_payload.
func (s Switches) Any() bool {
	return s.FreshPayload || s.FiniteIO || s.ReceiptLookup || s.Cancellation || s.RegistrationObservation || s.RemoteAccess || s.RemoteWatchers || s.RemoteKeys || s.RemoteOIDC || s.RemotePublic || s.Web || s.WebRelay
}

// ReclaimIdle is the effective idle grace of a released Fresh bench before the
// daemon reclaims it: 0 (off) unless fresh_payload is on, then the file's
// fresh_reclaim_idle_hours, or 24 hours when it is omitted. 0 hours disables it.
func (s Switches) ReclaimIdle() time.Duration {
	if !s.FreshPayload {
		return 0
	}
	hours := uint32(DefaultReclaimIdleHours)
	if s.ReclaimIdleSet {
		hours = s.ReclaimIdleHours
	}
	return time.Duration(hours) * time.Hour
}

func (s Switches) String() string {
	return fmt.Sprintf("fresh_payload=%t finite_io=%t receipt_lookup=%t cancellation=%t registration_observation=%t fresh_reclaim_idle=%s remote_access=%t remote_fleet_address=%s remote_watchers=%t remote_keys=%t remote_oidc=%t remote_access_public=%t remote_public_address=%s web_relay=%t web=%t web_address=%s web_tls_cert=%s web_tls_key=%s web_public_url=%s web_acme=%t web_acme_email=%s",
		s.FreshPayload, s.FiniteIO, s.ReceiptLookup, s.Cancellation, s.RegistrationObservation, s.ReclaimIdle(),
		s.RemoteAccess, fleetAddressText(s.RemoteFleetAddress), s.RemoteWatchers, s.RemoteKeys, s.RemoteOIDC,
		s.RemotePublic, fleetAddressText(s.RemotePublicAddress), s.WebRelay, s.Web, fleetAddressText(s.WebAddress),
		dash(s.WebTLSCert), dash(s.WebTLSKey), dash(s.WebPublicURL), s.WebACME, dash(s.WebACMEEmail))
}

// validIdleHours is the accepted range of fresh_reclaim_idle_hours: 0 turns the
// sweep off, otherwise at least one hour and at most a year.
func validIdleHours(hours uint32) bool { return hours <= MaxReclaimIdleHours }

func (s *Switches) field(name string) *bool {
	switch name {
	case "fresh_payload":
		return &s.FreshPayload
	case "finite_io":
		return &s.FiniteIO
	case "receipt_lookup":
		return &s.ReceiptLookup
	case "cancellation":
		return &s.Cancellation
	case "registration_observation":
		return &s.RegistrationObservation
	case "remote_access":
		return &s.RemoteAccess
	case "remote_watchers":
		return &s.RemoteWatchers
	case "remote_keys":
		return &s.RemoteKeys
	case "remote_oidc":
		return &s.RemoteOIDC
	case "remote_access_public":
		return &s.RemotePublic
	case "web":
		return &s.Web
	case "web_relay":
		return &s.WebRelay
	case "web_acme":
		return &s.WebACME
	}
	return nil
}

// Check refuses a combination that would strand durable state, before benchd
// opens its socket (the dependency table in docs/pilot-installation.md):
//   - fresh_payload needs cancellation: only the cancellation path claims the
//     operation scope Fresh materialization requires. Without it every v2 create
//     or recover would leave a durable materializing record behind.
//   - fresh_payload needs the installed payload policy and service identity,
//     which identity resolves, for the same reason.
//   - fresh_payload needs the indexed quota operation journal, which storage
//     checks: the payload helper's bootstrap refuses any other storage policy,
//     so every Fresh create would strand a materializing workspace.
//   - remote_access needs fresh_payload and remote_fleet_address, and the
//     address is meaningless without remote_access.
//   - remote_watchers, remote_keys and remote_oidc need remote_access: all use
//     its listener and CA.
//   - remote_access_public needs remote_access and remote_public_address, the
//     address is meaningless without it, and it must differ from the fleet
//     address.
//   - web needs remote_access, remote_watchers, remote_keys or remote_oidc and
//     web_address; web_address needs web and is never a wildcard; an address
//     off loopback needs web_public_url and either web_tls_cert and
//     web_tls_key or web_acme; a public one (neither loopback nor private)
//     also needs remote_access_public. web_acme needs web_public_url, no TLS
//     files and web_address off loopback on port 443.
//   - web_relay needs remote_access, remote_watchers, remote_keys and
//     remote_oidc; it needs no web_address and may be on with or without web.
//   - finite_io and registration_observation act only on Fresh payload trees,
//     so they need fresh_payload. So does fresh_reclaim_idle_hours, which only
//     Fresh benches use, and it must be 0 or 1 to 8760 hours.
//
// receipt_lookup and cancellation have no prerequisite.
func (s Switches) Check(identity, storage func() error) error {
	if err := s.checkWeb(); err != nil {
		return err
	}
	switch {
	case s.RemoteOIDC && !s.RemoteAccess:
		return refuse("remote_oidc requires remote_access")
	case s.RemoteKeys && !s.RemoteAccess:
		return refuse("remote_keys requires remote_access")
	case s.RemoteWatchers && !s.RemoteAccess:
		return refuse("remote_watchers requires remote_access")
	case s.RemoteAccess && !s.FreshPayload:
		return refuse("remote_access requires fresh_payload")
	case s.RemoteAccess && !s.RemoteFleetAddress.IsValid():
		return refuse("remote_access requires remote_fleet_address")
	case !s.RemoteAccess && s.RemoteFleetAddress.IsValid():
		return refuse("remote_fleet_address requires remote_access")
	case s.RemotePublic && !s.RemoteAccess:
		return refuse("remote_access_public requires remote_access")
	case s.RemotePublic && !s.RemotePublicAddress.IsValid():
		return refuse("remote_access_public requires remote_public_address")
	case s.RemotePublicAddress.IsValid() && !s.RemotePublic:
		return refuse("remote_public_address requires remote_access_public")
	case s.RemotePublicAddress.IsValid() && s.RemotePublicAddress.Addr().Unmap() == s.RemoteFleetAddress.Addr().Unmap() && s.RemotePublicAddress.Port() == s.RemoteFleetAddress.Port():
		return refuse("remote_public_address must differ from remote_fleet_address")
	case s.FiniteIO && !s.FreshPayload:
		return refuse("finite_io requires fresh_payload")
	case s.RegistrationObservation && !s.FreshPayload:
		return refuse("registration_observation requires fresh_payload")
	case s.ReclaimIdleSet && !s.FreshPayload:
		return refuse("fresh_reclaim_idle_hours requires fresh_payload")
	case !validIdleHours(s.ReclaimIdleHours):
		return refuse("fresh_reclaim_idle_hours must be 0 (off) or 1 to 8760")
	case s.FreshPayload && !s.Cancellation:
		return refuse("fresh_payload requires cancellation")
	case !s.FreshPayload:
		return nil
	case identity == nil:
		return refuse("fresh_payload requires the installed service identity")
	case storage == nil:
		return refuse("fresh_payload requires the indexed quota operation journal")
	}
	if err := identity(); err != nil {
		return refuse("fresh_payload requires the installed payload policy and service identity: " + err.Error())
	}
	if err := storage(); err != nil {
		return refuse("fresh_payload requires the indexed quota operation journal: " + err.Error())
	}
	return nil
}

func refuse(why string) error { return fmt.Errorf("%w: %s", ErrActivation, why) }

// Parse accepts one JSON object with the exact version and any subset of the
// boolean switches, each a JSON boolean, and fresh_reclaim_idle_hours, a JSON
// integer from 0 to 8760 written without a fraction or exponent. An omitted
// switch is false. Unknown, duplicate or mistyped keys, null, nesting and
// trailing data are refused.
func Parse(raw []byte) (Switches, error) {
	var s Switches
	if len(raw) == 0 || len(raw) > MaxSize || !utf8.Valid(raw) {
		return s, refuse("size or encoding")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return Switches{}, refuse("not a JSON object")
	}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return Switches{}, refuse("malformed key")
		}
		if seen[key] {
			return Switches{}, refuse("duplicate key " + key)
		}
		seen[key] = true
		value, err := dec.Token()
		if err != nil {
			return Switches{}, refuse("malformed value for " + key)
		}
		if key == "version" {
			if value != Version {
				return Switches{}, refuse("version must be " + Version)
			}
			continue
		}
		if key == "fresh_reclaim_idle_hours" {
			hours, ok := idleHours(value)
			if !ok {
				return Switches{}, refuse("fresh_reclaim_idle_hours must be a whole number of hours, 0 (off) or 1 to 8760")
			}
			s.ReclaimIdleHours, s.ReclaimIdleSet = hours, true
			continue
		}
		if key == "web_address" {
			text, ok := value.(string)
			addr, err := netip.ParseAddrPort(text)
			if !ok || err != nil || addr.Port() == 0 || addr.Addr().Zone() != "" {
				return Switches{}, refuse("web_address must be an ip:port string with a nonzero port and no zone")
			}
			s.WebAddress = addr
			continue
		}
		if key == "web_public_url" || key == "web_acme_email" {
			text, ok := value.(string)
			if key == "web_public_url" {
				if s.WebPublicURL, ok = publicURL(text, ok); !ok {
					return Switches{}, refuse("web_public_url must be https://<hostname>")
				}
			} else if s.WebACMEEmail = text; !ok || !plainEmail(text) {
				return Switches{}, refuse("web_acme_email must be a plain address of at most 254 bytes")
			}
			continue
		}
		if key == "web_tls_cert" || key == "web_tls_key" {
			text, ok := value.(string)
			if !ok || !absolutePath(text) {
				return Switches{}, refuse(key + " must be an absolute path")
			}
			if key == "web_tls_cert" {
				s.WebTLSCert = text
			} else {
				s.WebTLSKey = text
			}
			continue
		}
		if key == "remote_fleet_address" || key == "remote_public_address" {
			addr, ok := listenAddress(value)
			if !ok {
				return Switches{}, refuse(key + " must be an ip:port string with a nonzero port, no zone and a specific address")
			}
			if key == "remote_fleet_address" {
				s.RemoteFleetAddress = addr
			} else {
				s.RemotePublicAddress = addr
			}
			continue
		}
		target := s.field(key)
		if target == nil {
			return Switches{}, refuse("unknown key " + key)
		}
		flag, ok := value.(bool)
		if !ok {
			return Switches{}, refuse(key + " must be true or false")
		}
		*target = flag
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return Switches{}, refuse("unterminated object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return Switches{}, refuse("trailing data")
	}
	if !seen["version"] {
		return Switches{}, refuse("version is required")
	}
	return s, nil
}

// idleHours accepts only a JSON number that is a plain decimal integer in
// range: ParseUint refuses a sign, fraction or exponent, and the decoder a
// leading zero.
func idleHours(value json.Token) (uint32, bool) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	hours, err := strconv.ParseUint(string(n), 10, 32)
	if err != nil || !validIdleHours(uint32(hours)) {
		return 0, false
	}
	return uint32(hours), true
}

// listenAddress accepts only a JSON string that is a literal ip:port: not a host
// name, no zone, port above 0 and not the unspecified address.
func listenAddress(value json.Token) (netip.AddrPort, bool) {
	text, ok := value.(string)
	if !ok {
		return netip.AddrPort{}, false
	}
	addr, err := netip.ParseAddrPort(text)
	if err != nil || addr.Port() == 0 || addr.Addr().Unmap().IsUnspecified() || addr.Addr().Zone() != "" {
		return netip.AddrPort{}, false
	}
	return addr, true
}

// fleetAddressText prints "-" for an unset address instead of netip's
// "invalid AddrPort".
func fleetAddressText(a netip.AddrPort) string {
	if !a.IsValid() {
		return "-"
	}
	return a.String()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// absolutePath accepts a printable ASCII path that starts with "/" and holds
// no "." or ".." element, no empty element and no trailing slash.
func absolutePath(p string) bool {
	if len(p) < 2 || len(p) > 1024 || p[0] != '/' || p[len(p)-1] == '/' {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] > 0x7e {
			return false
		}
	}
	for _, el := range strings.Split(p[1:], "/") {
		if el == "" || el == "." || el == ".." {
			return false
		}
	}
	return true
}
