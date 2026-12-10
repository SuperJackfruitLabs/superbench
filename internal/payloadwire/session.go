package payloadwire

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitident"
)

// SessionVersion is the helper's second fixed mode: a remote session in the
// bench's private mount namespace. It names no executable, path, uid or policy;
// Mode selects one of the helper's fixed argvs; Access "read" gives the
// session a read-only bench. It is never a payload.v1 frame, and v1 frames
// (which carry no Access) refuse.
const SessionVersion = "superbench.payload-session.v2"

// MaxSessionCommand bounds an exec request's command, as the SSH server does.
const MaxSessionCommand = 64 << 10

// MaxSessionRequest bounds the encoded frame: the command after JSON escaping.
const MaxSessionRequest = 512 << 10

var sessionTerm = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

// SessionRequest: Mode is "shell", "exec" or "sftp". A non-empty Term means the
// session's one descriptor is a PTY; otherwise it receives three pipes.
// Access is required: "write" (the lease holder) or "read" (a watcher).
//
// Git is who a writer's shell or exec session commits as: the SSH client's
// own GIT_AUTHOR_* and GIT_COMMITTER_* env requests. Without it git reads the
// identity from the checkout's own config, which a bench carries from one
// holder to the next, so one agent's commits would carry another's name.
type SessionRequest struct {
	Version, Key, LayoutID, PolicyDigest string
	Scope                                Scope
	Mode, Command, Term, Access          string
	Git                                  gitident.Identity `json:",omitzero"`
}

func (r SessionRequest) Validate() error {
	if r.Version != SessionVersion || !logical.MatchString(r.Key) || !identity.MatchString(r.LayoutID) || !hostIdentity.MatchString(r.PolicyDigest) || !identity.MatchString(r.Scope.ID) || !hostIdentity.MatchString(r.Scope.HostID) || !bootIdentity.MatchString(r.Scope.BootID) {
		return ErrRequest
	}
	if r.Access != "write" && r.Access != "read" {
		return ErrRequest
	}
	switch r.Mode {
	case "exec":
		if r.Command == "" || len(r.Command) > MaxSessionCommand || !utf8.ValidString(r.Command) || strings.ContainsRune(r.Command, 0) {
			return ErrRequest
		}
	case "shell":
		if r.Command != "" {
			return ErrRequest
		}
	case "sftp":
		if r.Command != "" || r.Term != "" {
			return ErrRequest
		}
	default:
		return ErrRequest
	}
	if r.Term != "" && !sessionTerm.MatchString(r.Term) {
		return ErrRequest
	}
	// Only a writer's shell or exec commits; sftp and watchers carry none.
	if r.Git != (gitident.Identity{}) && (!r.Git.Valid() || r.Access != "write" || r.Mode == "sftp") {
		return ErrRequest
	}
	return nil
}

func (r SessionRequest) Bytes() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(r)
	if err != nil || len(raw) > MaxSessionRequest {
		return nil, ErrRequest
	}
	return raw, nil
}

// ParseSessionRequest accepts only the canonical encoding, with optional JSON
// whitespace. Unknown, duplicate, reordered or mistyped fields refuse.
func ParseSessionRequest(raw []byte) (SessionRequest, error) {
	var r SessionRequest
	if len(raw) > MaxSessionRequest || !utf8.Valid(raw) || json.Unmarshal(raw, &r) != nil {
		return SessionRequest{}, ErrRequest
	}
	canonical, err := r.Bytes()
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, raw) != nil || !bytes.Equal(compact.Bytes(), canonical) {
		return SessionRequest{}, ErrRequest
	}
	return r, nil
}
