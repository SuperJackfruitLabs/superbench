package payloadwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadcache"
	"regexp"
	"strings"
	"unicode/utf8"
)

const Version = "superbench.payload.v1"

// MaxRequest bounds the new private helper envelope, including JSON escaping.
// It does not enlarge command, setup, wire or kernel execution limits.
const MaxRequest = 16 << 20

// MaxPayloadInput bounds decoded opaque stdin. Its base64 encoding also counts
// against MaxRequest; the limit is fixed here, never selected by a payload.
const MaxPayloadInput = 1 << 20

// ExecReached is written by the helper to stdout immediately before exec, and
// ExecFailed if exec returns, only for a ReportExec request. Refusals by the
// helper or sudo write neither; a payload cannot write before ExecReached.
const ExecReached = "\x00superbench.exec-reached.v1\n"
const ExecFailed = "\x00superbench.exec-failed.v1\n"

var ErrRequest = errors.New("invalid managed payload launch request")
var logical = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
var identity = regexp.MustCompile(`^[a-f0-9]{32}$`)
var hostIdentity = regexp.MustCompile(`^[a-f0-9]{64}$`)
var bootIdentity = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

type Scope struct {
	ID, HostID, BootID string
}

// Request carries command input, never a caller-selected UID, privileged path,
// executable policy, cgroup root, lease token or state database location.
type Request struct {
	Version, Key, LayoutID, Member, PolicyDigest, Kind string
	Root                                               bool
	Scope                                              Scope
	Arguments                                          []string
	// Input is optional private transport data, not an execution authority.
	// Omission preserves the existing payload EOF and Git streaming encodings.
	Input []byte `json:",omitempty"`
	// ReportExec asks for ExecReached on stdout; finite runs only. Omission
	// preserves every existing encoding and the payload's exact stdout.
	ReportExec bool `json:",omitempty"`
	// Caches selects the payload's package caches as typed modes, never as a
	// path or raw environment; the helper derives the variables itself from
	// the registered home it verified. Payload only. Omission preserves every
	// existing encoding and the payload's exact environment.
	Caches *payloadcache.Modes `json:",omitempty"`
}

func (r Request) Validate() error {
	if len(r.Input) > MaxPayloadInput || (len(r.Input) != 0 || r.ReportExec || r.Caches != nil) && r.Kind != "payload" {
		return ErrRequest
	}
	if r.Caches != nil && r.Caches.Validate() != nil {
		return ErrRequest
	}
	if r.Version != Version || !hostIdentity.MatchString(r.PolicyDigest) || r.Kind != "payload" && r.Kind != "git" || r.Root && (r.Member != "" || r.Kind != "payload") || !logical.MatchString(r.Key) || !identity.MatchString(r.LayoutID) || r.Member != "" && !logical.MatchString(r.Member) || !identity.MatchString(r.Scope.ID) || !hostIdentity.MatchString(r.Scope.HostID) || !bootIdentity.MatchString(r.Scope.BootID) || len(r.Arguments) == 0 || r.Arguments[0] == "" {
		return ErrRequest
	}
	for _, argument := range r.Arguments {
		if !utf8.ValidString(argument) || strings.ContainsRune(argument, 0) {
			return ErrRequest
		}
	}
	if r.Kind == "git" && gitpolicy.Validate(r.Arguments) != nil {
		return ErrRequest
	}
	return nil
}

// CacheEnvironment appends to a payload's environment the cache variables
// derived from its typed modes and the runtime home the helper verified. A
// request without modes leaves the environment unchanged. Nothing is created.
// GoProxy is the shared store's Go proxy chain when the helper verified the
// store, or empty; it applies only when the modes keep Go shared.
func (r Request) CacheEnvironment(environment []string, home, goProxy string) ([]string, error) {
	if r.Caches == nil {
		return environment, nil
	}
	caches, err := payloadcache.Environment(home, *r.Caches, goProxy)
	if err != nil || r.Kind != "payload" {
		return nil, errors.Join(ErrRequest, err)
	}
	return append(environment, caches...), nil
}

func (r Request) Bytes() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(r)
	if err != nil || len(raw) > MaxRequest {
		return nil, ErrRequest
	}
	return raw, nil
}

func ParseRequest(raw []byte) (Request, error) {
	var r Request
	if len(raw) > MaxRequest || !utf8.Valid(raw) || json.Unmarshal(raw, &r) != nil {
		return Request{}, ErrRequest
	}
	canonical, err := r.Bytes()
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, raw) != nil || !bytes.Equal(compact.Bytes(), canonical) {
		return Request{}, ErrRequest
	}
	return r, nil
}
