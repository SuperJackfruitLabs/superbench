package payloadstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"unicode/utf8"
)

// Version is the fetch frame's version; ResultVersion its reply's.
const Version = "superbench.payload-fetch.v1"
const ResultVersion = "superbench.payload-fetch-result.v1"

// MaxLockfile bounds a lockfile, MaxManifest a package.json, go.mod or go.sum
// (go.sum is a lockfile here). Base64 in the frame stays inside the helper's
// fixed request bound.
const MaxLockfile = 6 << 20
const MaxManifest = 1 << 20
const MaxRequest = 12 << 20
const MaxResult = 1024

var ErrRequest = errors.New("invalid payload store fetch request")

var hex32 = regexp.MustCompile(`^[a-f0-9]{32}$`)
var hex64 = regexp.MustCompile(`^[a-f0-9]{64}$`)
var bootIdentity = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

// Scope is the daemon's execution scope the fetch runs in, as for a payload.
type Scope struct{ ID, HostID, BootID string }

// File is one committed input, read by the daemon from its own mirror.
type File struct {
	Name string
	Data []byte
}

// Request asks the helper to fill the store for one lockfile. It names a
// manager and carries the committed files; never a path, account, command,
// registry or environment. The helper derives all of those itself.
type Request struct {
	Version, PolicyDigest string
	Scope                 Scope
	Manager               Manager
	Files                 []File
}

// names are each manager's files, in order; an optional one may be absent.
func names(m Manager) (required []string, optional string) {
	switch m {
	case Pnpm:
		return []string{"pnpm-lock.yaml"}, "package.json"
	case Npm:
		return []string{"package.json", "package-lock.json"}, ""
	case Go:
		return []string{"go.mod", "go.sum"}, ""
	}
	return nil, ""
}

func limit(name string) int {
	if name == "pnpm-lock.yaml" || name == "package-lock.json" || name == "go.sum" {
		return MaxLockfile
	}
	return MaxManifest
}

// ValidFiles checks names, order and bounds, then the manager's fixed policy.
func ValidFiles(m Manager, files []File) error {
	required, optional := names(m)
	if required == nil || len(files) != len(required) && (optional == "" || len(files) != len(required)+1) {
		return ErrRequest
	}
	want := required
	if len(files) > len(required) {
		want = append(append([]string(nil), required...), optional)
	}
	for i, f := range files {
		if f.Name != want[i] || len(f.Data) == 0 || len(f.Data) > limit(f.Name) {
			return ErrRequest
		}
	}
	return Check(m, files)
}

func (r Request) Validate() error {
	if r.Version != Version || !hex64.MatchString(r.PolicyDigest) || !hex32.MatchString(r.Scope.ID) || !hex64.MatchString(r.Scope.HostID) || !bootIdentity.MatchString(r.Scope.BootID) || !r.Manager.Valid() {
		return ErrRequest
	}
	return ValidFiles(r.Manager, r.Files)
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

// Parse accepts only the canonical encoding of a valid request.
func Parse(raw []byte) (Request, error) {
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

// Digest identifies the fetched content: the manager and every file's name
// and bytes, length-prefixed. The same lockfile has the same digest on every
// bench, so the second bench's fetch is a record lookup.
func Digest(m Manager, files []File) string {
	h := sha256.New()
	field := func(raw []byte) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(raw)))
		h.Write(size[:])
		h.Write(raw)
	}
	field([]byte(m))
	for _, f := range files {
		field([]byte(f.Name))
		field(f.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r Request) Digest() string { return Digest(r.Manager, r.Files) }

// Result is the helper's reply: the digest it filled, and whether this call
// fetched it or found it already recorded.
type Result struct {
	Version string
	Manager Manager
	Digest  string
	Fetched bool
}

func (r Result) Validate() error {
	if r.Version != ResultVersion || !r.Manager.Valid() || !hex64.MatchString(r.Digest) {
		return ErrRequest
	}
	return nil
}

func (r Result) Bytes() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(r)
	if err != nil || len(raw) > MaxResult {
		return nil, ErrRequest
	}
	return raw, nil
}

// ParseResult accepts only the canonical reply to request r.
func ParseResult(r Request, raw []byte) (Result, error) {
	var result Result
	if len(raw) > MaxResult || !utf8.Valid(raw) || json.Unmarshal(raw, &result) != nil {
		return Result{}, ErrRequest
	}
	canonical, err := result.Bytes()
	if err != nil || !bytes.Equal(raw, canonical) || result.Manager != r.Manager || result.Digest != r.Digest() {
		return Result{}, ErrRequest
	}
	return result, nil
}
