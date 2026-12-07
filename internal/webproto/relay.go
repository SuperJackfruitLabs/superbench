package webproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

// The relay subsystem carries /v2/web/* requests from a workspace front over
// the SSH door, one request per channel. Each side sends one message, and a
// message is two frames: a header frame, then a body frame. A frame is a
// 4-byte big-endian length followed by that many bytes.
//
//   - request header: a JSON object, exactly {"method": "...", "path": "...",
//     "headers": {...}} (headers may be empty, and names only
//     Superbench-Web-Session and Superbench-Web-Source), at most
//     MaxRelayHeader bytes, decoded with this package's lexical rules;
//   - request body: the raw request body, at most MaxBody bytes;
//   - then the front closes its side (EOF): a byte after the body refuses the
//     request;
//   - reply header: {"status": <int>}; reply body: the raw reply body, at most
//     MaxReply bytes. The host then closes the channel.
//
// ReadRelayRequest also refuses, before any handler runs, a path other than
// /v2/web/sessions, /v2/web/observe, /v2/web/config and /v2/web/stream, a method the socket
// route does not serve on that path (POST everywhere, DELETE on sessions), a
// session header that is not a handle and a source header that is not an IP
// literal.
const (
	// RelaySubsystem is the only SSH subsystem a relay key may open.
	RelaySubsystem = "superbench-web"
	// MaxRelayHeader bounds a request or reply header frame.
	MaxRelayHeader = 4 << 10
)

// ErrRelayFrame is a relay message that breaks the framing: a frame over its
// limit, a header that does not decode, a header name outside the
// allow-list, bytes after the request, or a path, method or header value
// the relay does not carry.
var ErrRelayFrame = errors.New("webproto: malformed relay message")

// RelayRequest is one request on the relay subsystem: Session and Source are
// the Superbench-Web-Session and Superbench-Web-Source headers ("" if absent).
type RelayRequest struct {
	Method, Path    string
	Session, Source string
	Body            []byte
}

// RelayReply is the host's answer to one RelayRequest.
type RelayReply struct {
	Status int
	Body   []byte
}

// relayMethods are the methods each relayed path serves, as the socket
// route serves them.
var relayMethods = map[string][]string{
	"/v2/web/sessions": {"POST", "DELETE"},
	"/v2/web/observe":  {"POST"},
	"/v2/web/config":   {"POST"},
	"/v2/web/stream":   {"POST"},
}

type relayRequestHeader struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
}

type relayReplyHeader struct {
	Status int `json:"status"`
}

// WriteRelayRequest sends r as one request message; the caller then closes
// its write side.
func WriteRelayRequest(w io.Writer, r RelayRequest) error {
	h := relayRequestHeader{Method: r.Method, Path: r.Path, Headers: map[string]string{}}
	if r.Session != "" {
		h.Headers[HeaderSession] = r.Session
	}
	if r.Source != "" {
		h.Headers[HeaderSource] = r.Source
	}
	return writeMessage(w, h, r.Body, MaxBody)
}

// ReadRelayRequest reads one request message and then requires EOF.
func ReadRelayRequest(rd io.Reader) (RelayRequest, error) {
	var h relayRequestHeader
	body, err := readMessage(rd, &h, MaxBody)
	if err != nil {
		return RelayRequest{}, err
	}
	if _, err := io.ReadFull(rd, make([]byte, 1)); err != io.EOF {
		return RelayRequest{}, ErrRelayFrame
	}
	if !slices.Contains(relayMethods[h.Path], h.Method) || h.Headers == nil {
		return RelayRequest{}, ErrRelayFrame
	}
	r := RelayRequest{Method: h.Method, Path: h.Path, Body: body}
	for name, value := range h.Headers {
		switch name {
		case HeaderSession:
			if !ValidHandle(value) {
				return RelayRequest{}, ErrRelayFrame
			}
			r.Session = value
		case HeaderSource:
			if !ValidSource(value) {
				return RelayRequest{}, ErrRelayFrame
			}
			r.Source = value
		default:
			return RelayRequest{}, ErrRelayFrame
		}
	}
	return r, nil
}

// WriteRelayReply sends r as the reply message.
func WriteRelayReply(w io.Writer, r RelayReply) error {
	return writeMessage(w, relayReplyHeader{Status: r.Status}, r.Body, MaxReply)
}

// ReadRelayReply reads the reply message.
func ReadRelayReply(rd io.Reader) (RelayReply, error) {
	var h relayReplyHeader
	body, err := readMessage(rd, &h, MaxReply)
	if err != nil {
		return RelayReply{}, err
	}
	return RelayReply{Status: h.Status, Body: body}, nil
}

func writeMessage(w io.Writer, header any, body []byte, limit int) error {
	raw, err := json.Marshal(header)
	if err != nil || len(raw) > MaxRelayHeader || len(body) > limit {
		return ErrRelayFrame
	}
	var out bytes.Buffer
	for _, frame := range [][]byte{raw, body} {
		_ = binary.Write(&out, binary.BigEndian, uint32(len(frame)))
		out.Write(frame)
	}
	_, err = w.Write(out.Bytes())
	return err
}

// readMessage reads a header frame of at most MaxRelayHeader bytes into
// header, exact fields only, then a body frame of at most limit bytes.
func readMessage(rd io.Reader, header any, limit int) ([]byte, error) {
	raw, err := readFrame(rd, MaxRelayHeader)
	if err != nil {
		return nil, err
	}
	if _, err := lexical(raw, MaxRelayHeader, false); err != nil {
		return nil, ErrRelayFrame
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(header) != nil {
		return nil, ErrRelayFrame
	}
	return readFrame(rd, limit)
}

func readFrame(rd io.Reader, limit int) ([]byte, error) {
	var n uint32
	if err := binary.Read(rd, binary.BigEndian, &n); err != nil {
		return nil, ErrRelayFrame
	}
	if int64(n) > int64(limit) {
		return nil, ErrRelayFrame
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(rd, b); err != nil {
		return nil, ErrRelayFrame
	}
	return b, nil
}
