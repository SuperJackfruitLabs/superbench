// Package webproto is the wire contract for benchd's /v2/web/* socket routes:
// web sign-in (superbench.web-session.v1), read observations
// (superbench.observation.v1) and the terminal stream
// (superbench.web-stream.v1). It parses strictly and encodes bounded replies.
// It has no authority. The contract is proposed and pinned in treaty; see
// testdata/source.json.
package webproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

const (
	// MaxBody bounds every request body on /v2/web/*.
	MaxBody = 64 << 10
	// MaxReply bounds every encoded reply; Encode refuses a larger one.
	MaxReply = 1 << 20
	// HeaderSession carries the opaque session handle the relay sends back.
	HeaderSession = "Superbench-Web-Session"
	// HeaderSource carries the viewer's IP literal on sign-in.
	HeaderSource = "Superbench-Web-Source"

	SessionVersion = "superbench.web-session.v1"

	OperationSession    = "web_session"
	OperationSessionEnd = "web_session_end"
	OperationConfig     = "web_config"

	// maxDepth is the deepest nesting the contract's decoder reads.
	maxDepth = 32
	maxSafe  = 1<<53 - 1
)

// Error codes of the web session replies; their HTTP status is SessionStatus.
const (
	CodeInvalidRequest = "invalid_request"
	CodeInvalidToken   = "invalid_token"
	CodeForbidden      = "forbidden"
	CodeNotFound       = "not_found"
	CodeUnavailable    = "unavailable"
)

var (
	// ErrInvalid is wrapped by every refused request.
	ErrInvalid = errors.New("invalid web request")
	// ErrResponse is wrapped by every reply that breaks the contract.
	ErrResponse = errors.New("invalid web reply")
	// ErrTooLarge is returned by Encode for a reply over MaxReply.
	ErrTooLarge = errors.New("web reply over 1 MiB")
)

// Violation is bytes that break the contract. Reasons are the treaty
// conformance names ("schema" for a structural rule, "lexical" for the
// decoder's); it wraps ErrInvalid for a request and ErrResponse for a reply.
type Violation struct {
	Reasons []string
	reply   bool
	cause   error // a more specific sentinel, such as ErrUnsupported
}

func (v *Violation) side() error {
	if v.reply {
		return ErrResponse
	}
	return ErrInvalid
}

func (v *Violation) Error() string {
	return fmt.Sprintf("%v: %s", v.side(), strings.Join(v.Reasons, ", "))
}

func (v *Violation) Unwrap() []error {
	if v.cause != nil {
		return []error{v.side(), v.cause}
	}
	return []error{v.side()}
}

func violation(reply bool, reasons ...string) *Violation {
	return &Violation{Reasons: reasons, reply: reply}
}

// errSchema is a structural failure inside a decode; callers report it as a
// Violation of the right side.
var errSchema = errors.New("schema")

// APIError is a refusal carried in a reply. Messages are static.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message" v:"n=1-256"`
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

// Envelope is a web session or config reply: exactly one of Result and Error.
type Envelope struct {
	Version   string    `json:"version"`
	Operation string    `json:"operation"`
	OK        bool      `json:"ok"`
	Result    any       `json:"result,omitempty"`
	Error     *APIError `json:"error,omitempty"`
}

// Encode marshals a reply and refuses one over MaxReply, or one the contract's
// decoder would refuse (a null, a negative or unsafe integer, deep nesting),
// so a nil slice never reaches a viewer as null. It does not check the
// contract's shapes: benchd encodes observation replies with
// EncodeObservation and session and config replies with EncodeSessionReply,
// which do.
func Encode(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxReply {
		return nil, ErrTooLarge
	}
	if _, err := lexical(raw, MaxReply, true); err != nil {
		return nil, err
	}
	return raw, nil
}

// Time is an instant on the wire: RFC 3339 UTC, at most millisecond precision.
type Time struct{ time.Time }

var timePattern = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,3})?Z$`)

// Stamp is t as the contract writes it.
func Stamp(t time.Time) string {
	return t.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.999Z07:00")
}

func parseTime(s string) (time.Time, bool) {
	if !timePattern.MatchString(s) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

func (t Time) MarshalJSON() ([]byte, error) { return json.Marshal(Stamp(t.Time)) }

func (t *Time) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		return errSchema
	}
	parsed, ok := parseTime(s)
	if !ok {
		return reason("time")
	}
	t.Time = parsed
	return nil
}

// reasonError is a semantic failure found while decoding.
type reasonError string

func (r reasonError) Error() string { return string(r) }
func reason(s string) error         { return reasonError(s) }

// lexical reads raw as the contract's decoder does: at most limit bytes,
// strict UTF-8 without lone surrogate escapes, no duplicate key, null,
// fraction, exponent, sign or integer above 2^53-1, at most 32 levels deep,
// nothing after the value. It returns the generic tree.
func lexical(raw []byte, limit int, reply bool) (any, error) {
	if len(raw) > limit {
		return nil, violation(reply, "size")
	}
	if !utf8.Valid(raw) || loneSurrogate(raw) {
		return nil, violation(reply, "lexical")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	tree, ok := walk(d, 0)
	if !ok {
		return nil, violation(reply, "lexical")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, violation(reply, "lexical")
	}
	return tree, nil
}

var integerSpelling = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)

func walk(d *json.Decoder, depth int) (any, bool) {
	if depth > maxDepth {
		return nil, false
	}
	t, err := d.Token()
	if err != nil {
		return nil, false
	}
	switch t := t.(type) {
	case json.Delim:
		if t == '[' {
			out := []any{}
			for d.More() {
				v, ok := walk(d, depth+1)
				if !ok {
					return nil, false
				}
				out = append(out, v)
			}
			_, err := d.Token()
			return out, err == nil
		}
		out := map[string]any{}
		for d.More() {
			k, err := d.Token()
			name, ok := k.(string)
			if _, seen := out[name]; err != nil || !ok || seen {
				return nil, false
			}
			v, ok := walk(d, depth+1)
			if !ok {
				return nil, false
			}
			out[name] = v
		}
		_, err := d.Token()
		return out, err == nil
	case json.Number:
		n, err := strconv.ParseUint(string(t), 10, 64)
		return t, integerSpelling.MatchString(string(t)) && err == nil && n <= maxSafe
	case string, bool:
		return t, true
	}
	return nil, false // null
}

// loneSurrogate reports a \u escape inside a string that is an unpaired
// UTF-16 surrogate; encoding/json would silently replace it.
func loneSurrogate(raw []byte) bool {
	hex := func(i int) (rune, bool) {
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0, false
		}
		n, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 32)
		return rune(n), err == nil
	}
	inString := false
	for i := 0; i < len(raw); i++ {
		switch {
		case !inString:
			inString = raw[i] == '"'
		case raw[i] == '"':
			inString = false
		case raw[i] == '\\':
			r, ok := hex(i)
			if !ok {
				i++ // a one-character escape
				continue
			}
			i += 5
			if !utf16.IsSurrogate(r) {
				continue
			}
			low, ok := hex(i + 1)
			if r >= 0xdc00 || !ok || low < 0xdc00 || low > 0xdfff {
				return true
			}
			i += 6
		}
	}
	return false
}

// strict decodes one value of raw into v: lexical rules, then exact field
// names, required fields (those without omitempty) and each field's v tag.
func strict(raw []byte, v any, limit int, reply bool) error {
	tree, err := lexical(raw, limit, reply)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return asViolation(err, reply)
	}
	if err := check(tree, reflect.ValueOf(v).Elem(), ""); err != nil {
		return asViolation(err, reply)
	}
	return nil
}

// inner decodes a nested value for a custom UnmarshalJSON; its errors are
// mapped by the outermost strict call.
func inner(raw []byte, v any) error {
	err := strict(raw, v, MaxReply, true)
	var violated *Violation
	if errors.As(err, &violated) {
		return reason(violated.Reasons[0])
	}
	return err
}

func asViolation(err error, reply bool) error {
	var r reasonError
	if errors.As(err, &r) {
		return violation(reply, string(r))
	}
	return violation(reply, "schema")
}

var unmarshaler = reflect.TypeFor[json.Unmarshaler]()

// patterns are the contract's string shapes, named by v tags.
var patterns = map[string]*regexp.Regexp{
	"key":       regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`),
	"hex32":     regexp.MustCompile(`^[a-f0-9]{32}$`),
	"hex64":     regexp.MustCompile(`^[a-f0-9]{64}$`),
	"commit":    regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`),
	"member":    regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`),
	"cursor":    regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`),
	"issuer":    regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`),
	"token":     regexp.MustCompile(`^[A-Za-z0-9_.-]+$`),
	"nonce":     regexp.MustCompile(`^[A-Za-z0-9_-]+$`),
	"handle":    regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`),
	"principal": regexp.MustCompile(benchlabels.PrincipalPattern),
	// JavaScript's \s, which the schema's ^https://[^\s]+$ means.
	"https":   regexp.MustCompile(`^https://[^\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+$`),
	"visible": regexp.MustCompile(`^[\x21-\x7e]+$`),
	"base64":  regexp.MustCompile(`^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$`),
}

// check walks the generic tree beside the decoded value. Struct fields
// without omitempty are required; no other name is allowed (encoding/json
// matches names without case). Rules, space separated: p=NAME (pattern),
// e=A|B (enum), n=MIN-MAX (string length in characters, integer range or
// array length), ep=NAME (pattern of each array element). A type with its
// own UnmarshalJSON checks itself.
func check(tree any, v reflect.Value, rules string) error {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if reflect.PointerTo(v.Type()).Implements(unmarshaler) {
		return nil
	}
	rule := map[string]string{}
	for _, r := range strings.Fields(rules) {
		name, value, _ := strings.Cut(r, "=")
		rule[name] = value
	}
	lo, hi, bounded := bounds(rule["n"])
	switch v.Kind() {
	case reflect.Struct:
		m, ok := tree.(map[string]any)
		if !ok {
			return errSchema
		}
		seen := 0
		for i := range v.NumField() {
			f := v.Type().Field(i)
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			sub, has := m[name]
			if !has {
				if opts != "omitempty" {
					return errSchema
				}
				continue
			}
			seen++
			if err := check(sub, v.Field(i), f.Tag.Get("v")); err != nil {
				return err
			}
		}
		if seen != len(m) {
			return errSchema
		}
	case reflect.Slice:
		items, _ := tree.([]any)
		if bounded && (int64(len(items)) < lo || int64(len(items)) > hi) {
			return errSchema
		}
		each := ""
		if p, ok := rule["ep"]; ok {
			each = "p=" + p
		}
		for i := range items {
			if err := check(items[i], v.Index(i), each); err != nil {
				return err
			}
		}
	case reflect.String:
		s := v.String()
		n := int64(utf8.RuneCountInString(s))
		if p, ok := rule["p"]; ok && !patterns[p].MatchString(s) ||
			bounded && (n < lo || n > hi) {
			return errSchema
		}
		if e, ok := rule["e"]; ok && !contains(strings.Split(e, "|"), s) {
			return errSchema
		}
	case reflect.Int, reflect.Int32, reflect.Int64:
		if bounded && (v.Int() < lo || v.Int() > hi) {
			return errSchema
		}
	case reflect.Uint, reflect.Uint32, reflect.Uint64:
		if bounded && (v.Uint() < uint64(lo) || v.Uint() > uint64(hi)) {
			return errSchema
		}
	}
	return nil
}

func bounds(s string) (int64, int64, bool) {
	a, b, ok := strings.Cut(s, "-")
	lo, err1 := strconv.ParseInt(a, 10, 64)
	hi, err2 := strconv.ParseInt(b, 10, 64)
	return lo, hi, ok && err1 == nil && err2 == nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// SessionRequest is a sign-in: exactly one of OIDC and KeyLogin is set.
type SessionRequest struct {
	OIDC     *OIDCLogin
	KeyLogin *KeyLogin
}

// OIDCLogin names a configured issuer, the ID token the browser flow returned
// and the nonce the relay sent. String never shows the token.
type OIDCLogin struct {
	Issuer  string `json:"issuer" v:"p=issuer"`
	IDToken string `json:"id_token" v:"p=token n=1-16384"`
	Nonce   string `json:"nonce" v:"p=nonce n=16-128"`
}

func (o OIDCLogin) String() string { return "oidc sign-in with " + o.Issuer }

// errTokenMarshal: an ID token is read, never written.
var errTokenMarshal = errors.New("webproto: an OIDC sign-in is never marshalled")

// MarshalJSON refuses, so an ID token can never be marshalled by accident.
func (OIDCLogin) MarshalJSON() ([]byte, error) { return nil, errTokenMarshal }

// KeyLogin is a one-time code from the listed-key web login.
type KeyLogin struct {
	Code string `json:"code" v:"p=handle"`
}

func (KeyLogin) String() string { return "key sign-in" }

type sessionWire struct {
	Version  string     `json:"version" v:"e=superbench.web-session.v1"`
	OIDC     *OIDCLogin `json:"oidc,omitempty"`
	KeyLogin *KeyLogin  `json:"key_login,omitempty"`
}

// ParseSessionRequest accepts exactly the version and one way to sign in.
func ParseSessionRequest(raw []byte) (SessionRequest, error) {
	var w sessionWire
	if err := strict(raw, &w, MaxBody, false); err != nil {
		return SessionRequest{}, err
	}
	if (w.OIDC == nil) == (w.KeyLogin == nil) {
		return SessionRequest{}, violation(false, "schema")
	}
	return SessionRequest{OIDC: w.OIDC, KeyLogin: w.KeyLogin}, nil
}

var sourcePattern = regexp.MustCompile(`^(?:[0-9]{1,3}(?:\.[0-9]{1,3}){3}|[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f.]*)$`)

// ValidSource reports whether s is a Superbench-Web-Source value: an IPv4 or
// IPv6 literal without brackets, port or zone, at most 45 characters.
func ValidSource(s string) bool {
	_, err := netip.ParseAddr(s)
	return len(s) >= 2 && len(s) <= 45 && sourcePattern.MatchString(s) && err == nil
}

// ValidHandle reports whether s has the shape of a session handle.
func ValidHandle(s string) bool { return patterns["handle"].MatchString(s) }

// Session is a session opened or renewed. Times travel as Stamp writes them.
type Session struct {
	Session, Principal     string
	ExpiresAt, GrantsUntil time.Time
}

type sessionReplyWire struct {
	Session     string `json:"session" v:"p=handle"`
	Principal   string `json:"principal" v:"p=principal"`
	ExpiresAt   Time   `json:"expires_at"`
	GrantsUntil Time   `json:"grants_until"`
}

func (s Session) MarshalJSON() ([]byte, error) {
	return json.Marshal(sessionReplyWire{s.Session, s.Principal, Time{s.ExpiresAt}, Time{s.GrantsUntil}})
}

func (s *Session) UnmarshalJSON(b []byte) error {
	var w sessionReplyWire
	if err := inner(b, &w); err != nil {
		return err
	}
	*s = Session{w.Session, w.Principal, w.ExpiresAt.Time, w.GrantsUntil.Time}
	return nil
}

// Config is web_config's result: the issuers a viewer may sign in with.
type Config struct {
	Issuers []ConfigIssuer `json:"issuers" v:"n=0-8"`
}

// ConfigIssuer carries public values only.
type ConfigIssuer struct {
	Name                  string `json:"name" v:"p=issuer"`
	Issuer                string `json:"issuer" v:"p=https n=9-2048"`
	AuthorizationEndpoint string `json:"authorization_endpoint" v:"p=https n=9-2048"`
	TokenEndpoint         string `json:"token_endpoint" v:"p=https n=9-2048"`
	ClientID              string `json:"client_id" v:"p=visible n=1-256"`
}

// SessionStatus is the HTTP status of a web session refusal code.
func SessionStatus(code string) int {
	return map[string]int{CodeInvalidRequest: 400, CodeInvalidToken: 401, CodeForbidden: 403, CodeNotFound: 404, CodeUnavailable: 503}[code]
}

type sessionEnvelope struct {
	Version   string          `json:"version" v:"e=superbench.web-session.v1"`
	Operation string          `json:"operation" v:"e=web_session|web_session_end|web_config"`
	OK        bool            `json:"ok"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *APIError       `json:"error,omitempty"`
}

type emptyResult struct{}

// EncodeSessionReply encodes a web session or config reply and refuses it
// unless ParseSessionReply accepts the bytes (a refusal with a listed code
// counts as accepted).
func EncodeSessionReply(e Envelope) ([]byte, error) {
	raw, err := Encode(e)
	if err != nil {
		return nil, err
	}
	var refusal *APIError
	if _, err := ParseSessionReply(raw); err != nil && !errors.As(err, &refusal) {
		return nil, err
	}
	return raw, nil
}

// ParseSessionReply reads a web_session, web_session_end or web_config reply.
// It returns *Session, *Config or an empty struct for an ended session, or a
// refusal's *APIError.
func ParseSessionReply(raw []byte) (any, error) {
	var e sessionEnvelope
	if err := strict(raw, &e, MaxReply, true); err != nil {
		return nil, err
	}
	if !e.OK {
		if e.Result != nil || e.Error == nil || SessionStatus(e.Error.Code) == 0 {
			return nil, violation(true, "schema")
		}
		return nil, e.Error
	}
	if e.Error != nil || e.Result == nil {
		return nil, violation(true, "schema")
	}
	var result any
	switch e.Operation {
	case OperationSession:
		result = &Session{}
	case OperationConfig:
		result = &Config{}
	default:
		result = &emptyResult{}
	}
	if err := strict(e.Result, result, MaxReply, true); err != nil {
		return nil, err
	}
	return result, nil
}
