package webproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Every case of the pinned web-stream fixture: requests parse or refuse,
// replies parse or refuse, and every accepted reply re-encodes to the same
// document. The max-size data case is generated here (the fixture no longer
// carries it): 262144 raw bytes fit, one more does not, whatever maxLength
// would admit.
func TestStreamCodecMatchesContract(t *testing.T) {
	var fixture map[string]json.RawMessage
	readTestdata(t, "web-stream.json", &fixture)
	parsers := map[string]func([]byte) error{
		"request":  func(raw []byte) error { _, err := ParseStreamRequest(raw); return err },
		"response": func(raw []byte) error { _, err := ParseStreamReply(raw, 200); return err },
	}
	if len(fixture) != len(parsers)+2 {
		t.Fatal("web stream fixture sets changed", len(fixture))
	}
	for label, parse := range parsers {
		var cases sessionCases
		if err := json.Unmarshal(fixture[label], &cases); err != nil || len(cases.Valid) == 0 || len(cases.Invalid) == 0 {
			t.Fatal("no cases for", label, err)
		}
		for name, body := range cases.Valid {
			if code, ok := strings.CutPrefix(name, "refusal "); ok && label == "response" {
				// A listed refusal parses as that refusal under its status
				// and re-encodes to the same document.
				var refusal *APIError
				if _, err := ParseStreamReply(body, StreamStatus(code)); !errors.As(err, &refusal) || refusal.Code != code {
					t.Fatalf("%s: %v", name, err)
				}
				again, _, err := EncodeStreamRefusal(code)
				if err != nil || !sameJSON(t, again, body) {
					t.Fatalf("%s does not re-encode: %v %s", name, err, again)
				}
				continue
			}
			if err := parse(body); err != nil {
				t.Fatalf("%s/%s refused: %v", label, name, err)
			}
			if label == "response" {
				s, _ := ParseStreamReply(body, 200)
				again, err := EncodeStream(s)
				if err != nil || !sameJSON(t, again, body) {
					t.Fatalf("%s does not re-encode: %v %s", name, err, again)
				}
			}
		}
		for _, c := range cases.Invalid {
			if err := parse(c.Body); err == nil || errors.As(err, new(*APIError)) {
				t.Fatalf("%s/%s accepted (%s): %v", label, c.Name, c.Why, err)
			}
		}
	}

	full := Stream{Cursor: MaxStreamData, Data: bytes.Repeat([]byte{0xff}, MaxStreamData), Principals: []string{}}
	raw, err := EncodeStream(full)
	if err != nil || len(raw) > MaxReply {
		t.Fatal("256 KiB of data", err, len(raw))
	}
	if got, err := ParseStreamReply(raw, 200); err != nil || !bytes.Equal(got.Data, full.Data) {
		t.Fatal("256 KiB round trip", err)
	}
	full.Data, full.Cursor = append(full.Data, 0), MaxStreamData+1
	if _, err := EncodeStream(full); err == nil {
		t.Fatal("encoded one byte over 256 KiB")
	}
	// 262147 raw bytes: base64 with padding only at the end, so only the raw
	// limit refuses it.
	over := strings.Replace(string(raw), `"data":"`, `"data":"////`, 1)
	if _, err := ParseStreamReply([]byte(over), 200); err == nil {
		t.Fatal("parsed data over 256 KiB")
	}

	// The byte count is the data: cursor - start == len(data), whatever the
	// schema alone would admit.
	for _, off := range []string{`"cursor":17,"start":0`, `"cursor":18,"start":0`, `"cursor":16,"start":0`, `"cursor":17,"start":1`} {
		body := `{"version":"superbench.web-stream.v1",` + off + `,"gap":false,"data":"JCBtYWtlIHRlc3QNCm9rDQo=","live":true,"watchers":{"count":0,"principals":[]}}`
		_, err := ParseStreamReply([]byte(body), 200)
		if (off == `"cursor":17,"start":0`) != (err == nil) {
			t.Fatal(off, err)
		}
	}

	// A refusal: listed codes only, with their status.
	for code, status := range map[string]int{CodeForbidden: 403, CodeNotFound: 404, CodeInvalidRequest: 400, CodeUnavailable: 503, CodeBusy: 503} {
		raw, got, err := EncodeStreamRefusal(code)
		if err != nil || got != status {
			t.Fatal(code, got, err)
		}
		var refusal *APIError
		if _, err := ParseStreamReply(raw, status); !errors.As(err, &refusal) || refusal.Code != code {
			t.Fatal(code, string(raw), err)
		}
		if _, err := ParseStreamReply(raw, 200); err == nil || errors.As(err, new(*APIError)) {
			t.Fatal("a refusal under 200 is off contract", code, err)
		}
	}
	if _, _, err := EncodeStreamRefusal(CodeStaleSnapshot); err == nil {
		t.Fatal("stale_snapshot is not a stream refusal")
	}
	ok, _ := EncodeStream(Stream{})
	if _, err := ParseStreamReply(ok, 503); err == nil {
		t.Fatal("a reply under 503 is off contract")
	}
}

func TestStreamRequestFields(t *testing.T) {
	r, err := ParseStreamRequest([]byte(`{"version":"superbench.web-stream.v1","key":"alpha","bench_id":"` + strings.Repeat("a", 32) + `","cursor":18,"wait_ms":8000}`))
	if err != nil || r.Key != "alpha" || r.Cursor != 18 || r.WaitMS != MaxWaitMS {
		t.Fatal(r, err)
	}
	if _, err := ParseStreamRequest([]byte(`{"version":"superbench.web-stream.v1","key":"alpha","bench_id":"` + strings.Repeat("a", 32) + `","cursor":0,"wait_ms":8001}`)); !errors.Is(err, ErrInvalid) {
		t.Fatal("8001 accepted", err)
	}
}
