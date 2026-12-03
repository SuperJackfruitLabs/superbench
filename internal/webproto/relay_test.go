package webproto

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
)

func frames(parts ...string) []byte {
	var b bytes.Buffer
	for _, p := range parts {
		_ = binary.Write(&b, binary.BigEndian, uint32(len(p)))
		b.WriteString(p)
	}
	return b.Bytes()
}

func TestRelayFramingRoundTrip(t *testing.T) {
	req := RelayRequest{Method: "POST", Path: "/v2/web/observe", Session: "s", Source: "192.0.2.7", Body: []byte(`{"a":1}`)}
	var b bytes.Buffer
	if err := WriteRelayRequest(&b, req); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRelayRequest(&b)
	if err != nil || !reflect.DeepEqual(got, req) {
		t.Fatal(got, err)
	}
	reply := RelayReply{Status: 404, Body: bytes.Repeat([]byte("x"), MaxReply)}
	b.Reset()
	if err := WriteRelayReply(&b, reply); err != nil {
		t.Fatal(err)
	}
	if back, err := ReadRelayReply(&b); err != nil || back.Status != 404 || !bytes.Equal(back.Body, reply.Body) {
		t.Fatal(back.Status, err)
	}
	if err := WriteRelayReply(&b, RelayReply{Status: 200, Body: make([]byte, MaxReply+1)}); err != ErrRelayFrame {
		t.Fatal("oversize reply written", err)
	}
}

// What the framing cannot carry is refused before any handler sees it.
func TestRelayFramingRefuses(t *testing.T) {
	ok := `{"method":"POST","path":"/v2/web/config","headers":{}}`
	if _, err := ReadRelayRequest(bytes.NewReader(frames(ok, ""))); err != nil {
		t.Fatal("well-formed request refused", err)
	}
	for name, raw := range map[string][]byte{
		"other header":   frames(`{"method":"POST","path":"/v2/web/config","headers":{"Authorization":"x"}}`, ""),
		"lowercase name": frames(`{"method":"POST","path":"/v2/web/config","headers":{"superbench-web-session":"x"}}`, ""),
		"unknown field":  frames(`{"method":"POST","path":"/v2/web/config","headers":{},"uid":0}`, ""),
		"duplicate key":  frames(`{"method":"POST","method":"GET","path":"/v2/web/config","headers":{}}`, ""),
		"no headers":     frames(`{"method":"POST","path":"/v2/web/config"}`, ""),
		"no method":      frames(`{"path":"/v2/web/config","headers":{}}`, ""),
		"body too large": frames(ok, strings.Repeat("x", MaxBody+1)),
		"header too big": frames(`{"method":"POST","path":"/`+strings.Repeat("x", MaxRelayHeader)+`","headers":{}}`, ""),
		"trailing byte":  append(frames(ok, ""), 'x'),
		"second request": append(frames(ok, ""), frames(ok, "")...),
		"short body":     frames(ok, "abc")[:len(frames(ok, "abc"))-1],
		"no body frame":  frames(ok),
	} {
		if _, err := ReadRelayRequest(bytes.NewReader(raw)); err != ErrRelayFrame {
			t.Error(name, err)
		}
	}
}
