// Package remoteproto is the wire contract for benchd's /v2/remote/* socket
// routes: strict request parsing and the reply envelope. It has no authority.
// The contract is proposed; it is pinned in treaty before a hub depends on it.
package remoteproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

const (
	Version = "superbench.remote.v1"
	MaxBody = 16 << 10

	OperationCredential   = "writer_certificate"
	OperationStatus       = "remote_status"
	OperationGrantAdd     = "grant_add"
	OperationGrantRemove  = "grant_remove"
	OperationGrantList    = "grant_list"
	OperationWatcher      = "watcher_certificate"
	OperationPolicyShow   = "policy_show"
	OperationPolicyReload = "policy_reload"
	// OperationKeyCredential is the SSH door's reply to a listed key,
	// OperationOIDCCredential its reply to an OIDC token on stdin, which is at
	// most MaxDoorToken bytes.
	OperationKeyCredential  = "key_credential"
	OperationOIDCCredential = "oidc_credential"
	MaxDoorToken            = 8 << 10
	// DoorUser is the SSH door's user for listed keys; MaxDoorCommand bounds
	// its one exec command.
	DoorUser       = "credential"
	MaxDoorCommand = 512
	// MaxGrantList bounds the grants one grant_list reply carries.
	MaxGrantList = 200
	maxPublicKey = 8 << 10
	maxScope     = 256
)

// CertificateAlgorithms are the OpenSSH certificate types a reply's
// certificate line may start with: one for each client key type remoteca
// accepts (ssh-ed25519 and ecdsa-sha2-nistp256). remoteca's tests pin this
// list to what it issues.
var CertificateAlgorithms = []string{"ssh-ed25519-cert-v01@openssh.com", "ecdsa-sha2-nistp256-cert-v01@openssh.com"}

// IsCertificateLine reports whether line starts with one of CertificateAlgorithms
// followed by a space.
func IsCertificateLine(line string) bool {
	algorithm, _, found := strings.Cut(line, " ")
	return found && slices.Contains(CertificateAlgorithms, algorithm)
}

var (
	ErrInvalid  = errors.New("invalid remote request")
	ErrResponse = errors.New("invalid remote response")

	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
	tokenPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// CredentialRequest asks for a writer certificate for PublicKey on the lease
// LeaseToken owns. String never shows the token.
type CredentialRequest struct {
	Version    string `json:"version"`
	Operation  string `json:"operation"`
	Key        string `json:"key"`
	LeaseToken string `json:"lease_token"`
	PublicKey  string `json:"public_key"`
}

func (r CredentialRequest) String() string {
	return "writer_certificate request for " + r.Key
}

// Credential is a signed writer certificate and what a client needs to use it.
type Credential struct {
	Certificate        string `json:"certificate"`
	User               string `json:"user"`
	Address            string `json:"address"`
	PublicAddress      string `json:"public_address,omitempty"` // the public listener's, only while it serves
	HostKey            string `json:"host_key"`
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	LeaseID            string `json:"lease_id"`
	Generation         uint64 `json:"generation"`
	ValidBefore        string `json:"valid_before"`
	// WorkingDirectory is the absolute path every session starts in.
	WorkingDirectory string `json:"working_directory"`
}

// StatusRequest lists remote executions and audit rows for Key, or for every
// key when Key is empty.
type StatusRequest struct {
	Version   string `json:"version"`
	Operation string `json:"operation"`
	Key       string `json:"key,omitempty"`
}

type RemoteExecution struct {
	Key         string `json:"key"`
	BenchID     string `json:"bench_id"`
	Holder      string `json:"holder"`
	LeaseID     string `json:"lease_id"`
	ExecutionID string `json:"execution_id"`
	Generation  uint64 `json:"generation"`
}

// Certificate is one issued-certificate audit row. Serials are random 63-bit
// values, so they travel as decimal strings.
type Certificate struct {
	Serial      uint64 `json:"serial,string"`
	Key         string `json:"key"`
	BenchID     string `json:"bench_id"`
	LeaseID     string `json:"lease_id"`
	Generation  uint64 `json:"generation"`
	ExecutionID string `json:"execution_id"`
	Holder      string `json:"holder"`
	Fingerprint string `json:"fingerprint"`
	IssuedAt    string `json:"issued_at"`
	ValidBefore string `json:"valid_before"`
}

// Session is one session audit row; EndedAt and EndReason are empty while open.
// Access is "write" or "read", always set; a watcher's row names the grant
// and principal it ran under, which are "" for a writer.
type Session struct {
	ID          int64  `json:"id"`
	Serial      uint64 `json:"serial,string"`
	Key         string `json:"key"`
	BenchID     string `json:"bench_id"`
	Fingerprint string `json:"fingerprint"`
	Source      string `json:"source"`
	Kind        string `json:"kind"`
	Access      string `json:"access"`
	GrantID     string `json:"grant_id"`
	Principal   string `json:"principal"`
	CommandName string `json:"command_name"`
	StartedAt   string `json:"started_at"`
	EndedAt     string `json:"ended_at"`
	BytesIn     uint64 `json:"bytes_in"`
	BytesOut    uint64 `json:"bytes_out"`
	EndReason   string `json:"end_reason"`
}

type Status struct {
	Address            string            `json:"address"`
	PublicAddress      string            `json:"public_address,omitempty"` // the public listener's, only while it serves
	HostKeyFingerprint string            `json:"host_key_fingerprint"`
	Remote             []RemoteExecution `json:"remote"`
	Certificates       []Certificate     `json:"certificates"`
	Sessions           []Session         `json:"sessions"`
	// Features lists what this host supports, sorted. It is "labels", plus
	// "keys" when remote_keys is on, "oidc" when remote_oidc is on, "public"
	// while the public listener serves and "watchers" when remote_watchers is
	// on, and "web" while web is on.
	Features []string `json:"features"`
	// Workspace is set only when the request named a key.
	Workspace *WorkspaceLabels `json:"workspace,omitempty"`
	// WebSessions lists the open web sessions while web or web_relay is on.
	WebSessions []WebSession `json:"web_sessions,omitempty"`
	// RelayConnections lists the open relay connections while web_relay is on.
	RelayConnections []RelayConnection `json:"relay_connections,omitempty"`
}

// RelayConnection is one open relay connection: the relay's name, its key's
// fingerprint, the source address, when it started and the channels it has
// opened so far. Never the key or a channel's content.
type RelayConnection struct {
	Relay       string `json:"relay"`
	Fingerprint string `json:"fingerprint"`
	Source      string `json:"source"`
	StartedAt   string `json:"started_at"`
	Channels    int64  `json:"channels"`
}

// WebSession is one open web session: who, how they signed in (oidc or key),
// the source the relay reported, the path that opened it ("socket" or
// "relay:<name>") and when. Never its handle or a token.
type WebSession struct {
	Principal string `json:"principal"`
	Method    string `json:"method"`
	Source    string `json:"source"`
	Via       string `json:"via"`
	StartedAt string `json:"started_at"`
}

// WorkspaceLabels is a workspace's immutable labels and the uid that set them.
type WorkspaceLabels struct {
	Key      string            `json:"key"`
	BenchID  string            `json:"bench_id"`
	Labels   map[string]string `json:"labels"`
	LabelsBy uint32            `json:"labels_by"`
}

// APIError is a refused request. Messages are static and never echo a token.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

type Response struct {
	Version   string          `json:"version"`
	Operation string          `json:"operation"`
	OK        bool            `json:"ok"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *APIError       `json:"error,omitempty"`
}

// fields reads one flat JSON object of string values: no duplicate, unknown
// or missing name, nothing after it, at most MaxBody bytes.
func fields(raw []byte, required, optional []string) (map[string]string, bool) {
	if len(raw) > MaxBody {
		return nil, false
	}
	allowed := map[string]bool{}
	for _, name := range append(append([]string(nil), required...), optional...) {
		allowed[name] = true
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]string{}
	for d.More() {
		t, err := d.Token()
		name, ok := t.(string)
		if _, seen := out[name]; err != nil || !ok || seen || !allowed[name] {
			return nil, false
		}
		t, err = d.Token()
		value, ok := t.(string)
		if err != nil || !ok {
			return nil, false
		}
		out[name] = value
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	for _, name := range required {
		if _, ok := out[name]; !ok {
			return nil, false
		}
	}
	return out, true
}

func printable(s string) bool {
	return s != "" && len(s) <= maxPublicKey && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// ParseCredentialRequest accepts exactly the five string fields, the version,
// the writer_certificate operation, a workspace key and a 32-hex lease token.
// The public key is only bounded here; remoteca decides whether it is accepted.
func ParseCredentialRequest(raw []byte) (CredentialRequest, error) {
	f, ok := fields(raw, []string{"version", "operation", "key", "lease_token", "public_key"}, nil)
	if !ok || f["version"] != Version || f["operation"] != OperationCredential || !keyPattern.MatchString(f["key"]) ||
		!tokenPattern.MatchString(f["lease_token"]) || !printable(f["public_key"]) {
		return CredentialRequest{}, ErrInvalid
	}
	return CredentialRequest{Version: Version, Operation: OperationCredential, Key: f["key"], LeaseToken: f["lease_token"], PublicKey: f["public_key"]}, nil
}

// ParseStatusRequest accepts the version, the remote_status operation and an
// optional workspace key.
func ParseStatusRequest(raw []byte) (StatusRequest, error) {
	f, ok := fields(raw, []string{"version", "operation"}, []string{"key"})
	key, keyed := f["key"]
	if !ok || f["version"] != Version || f["operation"] != OperationStatus || keyed && !keyPattern.MatchString(key) {
		return StatusRequest{}, ErrInvalid
	}
	return StatusRequest{Version: Version, Operation: OperationStatus, Key: key}, nil
}

// GrantRequest adds, removes or lists watch grants. Only the fields its
// operation names are set: grant_add a principal, exactly one of Scope and
// Key, and an optional ExpiresAt; grant_remove a GrantID; grant_list an
// optional Principal and Key. Times are RFC 3339 UTC to whole seconds.
type GrantRequest struct {
	Version   string `json:"version"`
	Operation string `json:"operation"`
	Principal string `json:"principal,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Key       string `json:"key,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	GrantID   string `json:"grant_id,omitempty"`
}

// Grant is one watch grant. Empty times are ""; every time is RFC 3339 UTC
// to whole seconds.
type Grant struct {
	GrantID   string `json:"grant_id"`
	Principal string `json:"principal"`
	Scope     string `json:"scope"`
	Mode      string `json:"mode"`
	CreatedBy string `json:"created_by"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
	RemovedAt string `json:"removed_at"`
}

// GrantList is grant_list's result: active grants, newest first, at most
// MaxGrantList.
type GrantList struct {
	Grants []Grant `json:"grants"`
}

// PolicyRequest shows the remote policy benchd serves, or reloads it from its
// file. Operators only.
type PolicyRequest struct {
	Version   string `json:"version"`
	Operation string `json:"operation"`
}

// ParsePolicyRequest accepts exactly the version and policy_show or
// policy_reload.
func ParsePolicyRequest(raw []byte) (PolicyRequest, error) {
	f, ok := fields(raw, []string{"version", "operation"}, nil)
	if !ok || f["version"] != Version || f["operation"] != OperationPolicyShow && f["operation"] != OperationPolicyReload {
		return PolicyRequest{}, ErrInvalid
	}
	return PolicyRequest{Version: Version, Operation: f["operation"]}, nil
}

// PolicySummary is the remote policy in force. A key is named by its
// fingerprint, never its public key line; each key grant carries the ID its
// certificates name. An issuer shows no key material. No slice is null.
type PolicySummary struct {
	KeysEnabled     bool                `json:"keys_enabled"`
	WatchersEnabled bool                `json:"watchers_enabled"`
	OIDCEnabled     bool                `json:"oidc_enabled"`
	Coordinators    []PolicyCoordinator `json:"coordinators"`
	Keys            []PolicyKey         `json:"keys"`
	Relays          []PolicyRelay       `json:"relays"`
	Issuers         []IssuerSummary     `json:"issuers"`
}

// IssuerSummary is one trusted token issuer. JWKS is its jwks_uri, or
// "inline (N keys)" for an inline set.
type IssuerSummary struct {
	Name            string        `json:"name"`
	Issuer          string        `json:"issuer"`
	Audience        string        `json:"audience"`
	JWKS            string        `json:"jwks"`
	MaxTokenSeconds uint32        `json:"max_token_seconds"`
	Rules           []RuleSummary `json:"rules"`
	Status          IssuerStatus  `json:"status"`
}

// RuleSummary is one issuer rule: the ID its grants' creator names, the
// claims it matches and the grants it gives.
type RuleSummary struct {
	ID     string            `json:"id"`
	Match  map[string]string `json:"match"`
	Grants []PolicyRuleGrant `json:"grants"`
}

type PolicyRuleGrant struct {
	Mode  string `json:"mode"`
	Scope string `json:"scope"`
}

// IssuerStatus is an issuer's key set: when it was fetched ("" when inline or
// never), its usable key count, and the class of the last failed fetch ("").
type IssuerStatus struct {
	LastFetched string `json:"last_fetched"`
	Keys        int    `json:"keys"`
	LastError   string `json:"last_error"`
}

type PolicyCoordinator struct {
	Name          string   `json:"name"`
	UID           uint32   `json:"uid"`
	Ceiling       []string `json:"ceiling"`
	MaxGrantHours uint32   `json:"max_grant_hours"`
}

type PolicyKey struct {
	Name        string           `json:"name"`
	Principal   string           `json:"principal"`
	Fingerprint string           `json:"fingerprint"`
	Grants      []PolicyKeyGrant `json:"grants"`
}

// PolicyRelay is one relay entry of the key list, in file order: its name and
// its key's fingerprint, never the key.
type PolicyRelay struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

type PolicyKeyGrant struct {
	GrantID string `json:"grant_id"`
	Mode    string `json:"mode"`
	Scope   string `json:"scope"`
}

// WatchRequest asks for a read-only watcher certificate for PublicKey on Key's
// bench, under a grant that covers Principal.
type WatchRequest struct {
	Version   string `json:"version"`
	Operation string `json:"operation"`
	Key       string `json:"key"`
	Principal string `json:"principal"`
	PublicKey string `json:"public_key"`
}

// WatchCredential is a signed watcher certificate and what a client needs to
// use it. It names the grant, never a lease. GrantExpiresAt is "" for a grant
// that never expires.
type WatchCredential struct {
	Certificate        string `json:"certificate"`
	User               string `json:"user"`
	Address            string `json:"address"`
	PublicAddress      string `json:"public_address,omitempty"` // the public listener's, only while it serves
	HostKey            string `json:"host_key"`
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	GrantID            string `json:"grant_id"`
	Principal          string `json:"principal"`
	ValidBefore        string `json:"valid_before"`
	WorkingDirectory   string `json:"working_directory"`
	GrantExpiresAt     string `json:"grant_expires_at"`
}

// DoorCommand is the SSH door's one exec command: Mode "read" or "write" for
// the workspace Key, asked with an OIDC token on stdin when OIDC is set, or
// WebLogin alone for a one-time web sign-in link.
type DoorCommand struct {
	OIDC, WebLogin bool
	Mode, Key      string
}

// ParseDoorCommand accepts exactly "read KEY", "write KEY", "oidc read KEY",
// "oidc write KEY" or DoorWebLogin: single ASCII spaces and a workspace key,
// nothing else, at most MaxDoorCommand bytes.
func ParseDoorCommand(s string) (DoorCommand, error) {
	if s == DoorWebLogin {
		return DoorCommand{WebLogin: true}, nil
	}
	rest, oidc := strings.CutPrefix(s, "oidc ")
	mode, key, _ := strings.Cut(rest, " ")
	if len(s) > MaxDoorCommand || mode != "read" && mode != "write" || !keyPattern.MatchString(key) {
		return DoorCommand{}, ErrInvalid
	}
	return DoorCommand{OIDC: oidc, Mode: mode, Key: key}, nil
}

// KeyCredential is the SSH door's certificate for a listed key: a watcher's
// (read) or a lease writer's (write), naming the grant and principal, never a
// lease token. Times are whole seconds; GrantExpiresAt is "" for a grant that
// never expires.
type KeyCredential struct {
	Certificate        string `json:"certificate"`
	User               string `json:"user"`
	Address            string `json:"address"`
	PublicAddress      string `json:"public_address,omitempty"` // the public listener's, only while it serves
	HostKey            string `json:"host_key"`
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	Mode               string `json:"mode"`
	Principal          string `json:"principal"`
	GrantID            string `json:"grant_id"`
	ValidBefore        string `json:"valid_before"`
	WorkingDirectory   string `json:"working_directory"`
	GrantExpiresAt     string `json:"grant_expires_at"`
}

// Stamp is t as RFC 3339 UTC to whole seconds, or "" for the zero time.
func Stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// WholeSecond reports whether s is RFC 3339 UTC to whole seconds, exactly as
// Stamp writes it.
func WholeSecond(s string) bool {
	t, err := time.Parse(time.RFC3339, s)
	return err == nil && s != "" && Stamp(t) == s
}

// scoped bounds a grant scope: "host", or "bench:" or "label:" and printable
// text. Who may add a host grant (an operator alone) is remotestate's to say.
func scoped(s string) bool {
	return s == "host" || (strings.HasPrefix(s, "bench:") || strings.HasPrefix(s, "label:")) && len(s) <= maxScope && printable(s) && !strings.Contains(s, " ")
}

// ParseGrantRequest accepts exactly the fields of one grant operation. A
// scope is only bounded here; remotegrant decides whether it is a scope.
func ParseGrantRequest(raw []byte) (GrantRequest, error) {
	f, ok := fields(raw, []string{"version", "operation"}, []string{"principal", "scope", "key", "expires_at", "grant_id"})
	if !ok || f["version"] != Version {
		return GrantRequest{}, ErrInvalid
	}
	r := GrantRequest{Version: Version, Operation: f["operation"], Principal: f["principal"], Scope: f["scope"], Key: f["key"], ExpiresAt: f["expires_at"], GrantID: f["grant_id"]}
	has := func(name string) bool { _, ok := f[name]; return ok }
	principal := !has("principal") || benchlabels.ValidPrincipal(r.Principal)
	key := !has("key") || keyPattern.MatchString(r.Key)
	switch r.Operation {
	case OperationGrantAdd:
		ok = has("principal") && principal && key && has("scope") != has("key") && !has("grant_id") &&
			(!has("scope") || scoped(r.Scope)) &&
			(!has("expires_at") || WholeSecond(r.ExpiresAt))
	case OperationGrantRemove:
		ok = len(f) == 3 && tokenPattern.MatchString(r.GrantID)
	case OperationGrantList:
		ok = principal && key && !has("scope") && !has("expires_at") && !has("grant_id")
	default:
		ok = false
	}
	if !ok {
		return GrantRequest{}, ErrInvalid
	}
	return r, nil
}

// ParseWatchRequest accepts exactly the five string fields: the version, the
// watcher_certificate operation, a workspace key, a principal and a bounded
// public key, which remoteca decides on.
func ParseWatchRequest(raw []byte) (WatchRequest, error) {
	f, ok := fields(raw, []string{"version", "operation", "key", "principal", "public_key"}, nil)
	if !ok || f["version"] != Version || f["operation"] != OperationWatcher || !keyPattern.MatchString(f["key"]) ||
		!benchlabels.ValidPrincipal(f["principal"]) || !printable(f["public_key"]) {
		return WatchRequest{}, ErrInvalid
	}
	return WatchRequest{Version: Version, Operation: OperationWatcher, Key: f["key"], Principal: f["principal"], PublicKey: f["public_key"]}, nil
}

// ParseResponse checks a reply envelope against its HTTP status and operation.
// It returns the result of a 200 reply, or the reply's *APIError.
func ParseResponse(raw []byte, status int, operation string) (json.RawMessage, error) {
	var r Response
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil || d.More() || r.Version != Version || r.Operation != operation {
		return nil, ErrResponse
	}
	if r.OK != (status == http.StatusOK) {
		return nil, ErrResponse
	}
	if r.OK {
		if r.Error != nil || len(r.Result) == 0 || string(r.Result) == "null" {
			return nil, ErrResponse
		}
		return r.Result, nil
	}
	if r.Result != nil || r.Error == nil || r.Error.Code == "" || r.Error.Message == "" {
		return nil, ErrResponse
	}
	return nil, r.Error
}

// ParseKeyCredentialReply reads the SSH door's stdout: the strict
// key_credential envelope, ok:false returned as its *APIError. The door's
// exit status carries no information the envelope does not.
func ParseKeyCredentialReply(raw []byte) (KeyCredential, error) {
	var c KeyCredential
	err := ErrResponse
	// An OIDC request is answered with the same shape under its own name.
	for _, op := range []string{OperationKeyCredential, OperationOIDCCredential} {
		result, perr := ParseResponse(raw, http.StatusOK, op)
		if perr == nil {
			return c, Decode(result, &c)
		}
		// Not a success envelope: it is either a refusal or malformed.
		if _, err = ParseResponse(raw, http.StatusServiceUnavailable, op); !errors.Is(err, ErrResponse) {
			return c, err
		}
	}
	return c, err
}

// Decode reads a result strictly into v.
func Decode(result json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(result))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.More() {
		return ErrResponse
	}
	return nil
}
