package webproto

import (
	"encoding/base64"
	"errors"
	"slices"
	"unicode/utf8"
)

// The terminal stream (superbench.web-stream.v1): POST /v2/web/stream is a
// long-poll by cursor over a bench's terminal mirror. A refusal is not part
// of the pinned reply schema; it is {"version","ok":false,"error"} with the
// observation refusal's codes and statuses, plus busy (503).
const (
	StreamVersion = "superbench.web-stream.v1"
	// MaxWaitMS is the longest hold a request may ask for, so a reply
	// arrives inside the relay's 10 s.
	MaxWaitMS = 8000
	// MaxStreamData is the most raw bytes one reply carries.
	MaxStreamData = 256 << 10
	// MaxStreamPrincipals is how many watcher principals a reply lists.
	MaxStreamPrincipals = 64
	// MaxPrincipalRunes is the longest principal a reply lists.
	MaxPrincipalRunes = 128
	// CodeBusy refuses a stream request while MaxStreams are in flight.
	CodeBusy = "busy"
	// StreamRefusedMessage is the one message every stream refusal carries.
	StreamRefusedMessage = "Stream unavailable"
)

// StreamRequest is one parsed stream request.
type StreamRequest struct {
	Version string `json:"version" v:"e=superbench.web-stream.v1"`
	Key     string `json:"key" v:"p=key"`
	BenchID string `json:"bench_id" v:"p=hex32"`
	Cursor  int64  `json:"cursor"`
	WaitMS  int    `json:"wait_ms" v:"n=0-8000"`
}

// ParseStreamRequest accepts exactly the request schema.
func ParseStreamRequest(raw []byte) (StreamRequest, error) {
	var r StreamRequest
	if err := strict(raw, &r, MaxBody, false); err != nil {
		return StreamRequest{}, err
	}
	return r, nil
}

// Stream is one stream reply: Data are the raw bytes from Start to Cursor.
// Count includes watchers past the Principals listed.
type Stream struct {
	Cursor, Start int64
	Gap, Live     bool
	Data          []byte
	Count         int
	Principals    []string
}

type streamWire struct {
	Version  string       `json:"version" v:"e=superbench.web-stream.v1"`
	Cursor   int64        `json:"cursor"`
	Start    int64        `json:"start"`
	Gap      bool         `json:"gap"`
	Data     string       `json:"data" v:"p=base64"`
	Live     bool         `json:"live"`
	Watchers watchersWire `json:"watchers"`
}

type watchersWire struct {
	Count      int      `json:"count"`
	Principals []string `json:"principals" v:"n=0-64"`
}

type streamRefusedWire struct {
	Version string   `json:"version" v:"e=superbench.web-stream.v1"`
	OK      bool     `json:"ok"`
	Error   APIError `json:"error"`
}

// StreamStatus is the HTTP status of a stream refusal code; 0 for another.
func StreamStatus(code string) int {
	return map[string]int{CodeInvalidRequest: 400, CodeForbidden: 403, CodeNotFound: 404, CodeUnavailable: 503, CodeBusy: 503}[code]
}

// EncodeStream encodes a stream reply and refuses it unless ParseStreamReply
// accepts the bytes: at most MaxStreamData raw bytes, at most
// MaxStreamPrincipals unique principals.
func EncodeStream(s Stream) ([]byte, error) {
	if s.Principals == nil {
		s.Principals = []string{}
	}
	raw, err := Encode(streamWire{StreamVersion, s.Cursor, s.Start, s.Gap, base64.StdEncoding.EncodeToString(s.Data), s.Live, watchersWire{s.Count, s.Principals}})
	if err != nil {
		return nil, err
	}
	if _, err := ParseStreamReply(raw, 200); err != nil {
		return nil, err
	}
	return raw, nil
}

// EncodeStreamRefusal encodes the refusal of code with its status; an
// unlisted code is refused.
func EncodeStreamRefusal(code string) ([]byte, int, error) {
	raw, err := Encode(streamRefusedWire{StreamVersion, false, APIError{code, StreamRefusedMessage}})
	if err != nil {
		return nil, 0, err
	}
	if _, err := ParseStreamReply(raw, StreamStatus(code)); !isRefusal(err) {
		return nil, 0, violation(true, "schema")
	}
	return raw, StreamStatus(code), nil
}

func isRefusal(err error) bool {
	var refusal *APIError
	return errors.As(err, &refusal)
}

// ParseStreamReply reads a stream reply sent with status: a Stream, or a
// refusal's *APIError.
func ParseStreamReply(raw []byte, status int) (Stream, error) {
	tree, err := lexical(raw, MaxReply, true)
	if err != nil {
		return Stream{}, err
	}
	if top, _ := tree.(map[string]any); top != nil {
		if _, refused := top["ok"]; refused {
			var w streamRefusedWire
			if err := strict(raw, &w, MaxReply, true); err != nil {
				return Stream{}, err
			}
			code := StreamStatus(w.Error.Code)
			if w.OK || code == 0 {
				return Stream{}, violation(true, "schema")
			}
			if code != status {
				return Stream{}, violation(true, "http_status")
			}
			return Stream{}, &w.Error
		}
	}
	var w streamWire
	if err := strict(raw, &w, MaxReply, true); err != nil {
		return Stream{}, err
	}
	data, err := base64.StdEncoding.Strict().DecodeString(w.Data)
	if err != nil || len(data) > MaxStreamData {
		return Stream{}, violation(true, "schema")
	}
	p := w.Watchers.Principals
	if w.Cursor-w.Start != int64(len(data)) || w.Watchers.Count < len(p) {
		return Stream{}, violation(true, "schema")
	}
	for i, name := range p {
		if n := utf8.RuneCountInString(name); n < 1 || n > MaxPrincipalRunes || slices.Contains(p[:i], name) {
			return Stream{}, violation(true, "schema")
		}
	}
	if status != 200 {
		return Stream{}, violation(true, "http_status")
	}
	return Stream{Cursor: w.Cursor, Start: w.Start, Gap: w.Gap, Live: w.Live, Data: data, Count: w.Watchers.Count, Principals: p}, nil
}
