package webproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const pinnedRevision = "a8b6ed0af26c3d0ca5778373f3d89606f7af9c11"

// skipped names every vector the web does not serve, with why. The test
// fails if a vector of that kind is not listed, or a listed one is gone.
var skipped = map[string]string{
	"checkpoints_request":       "checkpoints: the web serves timeline; ParseObservation refuses checkpoints",
	"checkpoints_response":      "checkpoints: no Go result type",
	"retained_history":          "checkpoints: no Go result type",
	"invented_historical_time":  "checkpoints: no Go result type",
	"latest_claimed_as_history": "checkpoints: no Go result type",
}

func readTestdata(t *testing.T, name string, v any) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if v != nil {
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(name, err)
		}
	}
	return raw
}

func TestContractPins(t *testing.T) {
	var pin struct {
		Repository, Revision, Status string
		Files                        map[string]struct{ Local, SHA256 string }
	}
	readTestdata(t, "source.json", &pin)
	if pin.Repository != "https://forge.superjackfruit.com/SuperJackfruitLabs/treaty" || pin.Revision != pinnedRevision || len(pin.Files) != 10 {
		t.Fatal("web contract pin changed", pin.Revision, len(pin.Files))
	}
	for name, p := range pin.Files {
		h := sha256.Sum256(readTestdata(t, p.Local, nil))
		if hex.EncodeToString(h[:]) != p.SHA256 || !strings.HasSuffix(name, "/"+p.Local) {
			t.Fatal("contract drift", name)
		}
	}
}

type observationCase struct {
	Name    string          `json:"name"`
	Kind    string          `json:"kind"`
	Body    json.RawMessage `json:"body"`
	Request json.RawMessage `json:"request"`
	Status  int             `json:"status"`
	Reason  string          `json:"reason"`
}

func (c observationCase) checkpoints() bool {
	var ops [2]struct {
		Operation string `json:"operation"`
	}
	_ = json.Unmarshal(c.Body, &ops[0])
	_ = json.Unmarshal(c.Request, &ops[1])
	return ops[0].Operation == opCheckpoints || ops[1].Operation == opCheckpoints
}

// parseCase runs a vector through the parser of its kind; a reply is parsed
// against its parsed request and status (200 when the vector names none).
func parseCase(t *testing.T, c observationCase) (any, error) {
	t.Helper()
	if c.Kind == "request" {
		return ParseObservation(c.Body)
	}
	var req Observation
	if c.Request != nil {
		var err error
		if req, err = ParseObservation(c.Request); err != nil {
			t.Fatal("vector's request refused", err)
		}
	}
	status := c.Status
	if status == 0 {
		status = 200
	}
	return ParseReply(c.Body, status, req)
}

// sameJSON compares two documents as values.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		t.Fatal("not JSON")
	}
	return reflect.DeepEqual(x, y)
}

func TestTreatyVectors(t *testing.T) {
	var corpus struct {
		Valid, Invalid []observationCase
		Lexical        []struct{ Name, Kind, Raw string }
	}
	readTestdata(t, "observations.json", &corpus)
	if len(corpus.Valid) == 0 || len(corpus.Invalid) == 0 || len(corpus.Lexical) == 0 {
		t.Fatal("empty corpus")
	}
	seen := map[string]bool{}
	for _, c := range slices.Concat(corpus.Valid, corpus.Invalid) {
		if c.checkpoints() != (skipped[c.Name] != "") {
			t.Fatalf("%s: checkpoints vector not named in skipped, or named and not one", c.Name)
		}
		seen[c.Name] = true
	}
	for name := range skipped {
		if !seen[name] {
			t.Fatal("skipped vector gone from the corpus", name)
		}
	}
	for _, c := range corpus.Valid {
		t.Run("accepts/"+c.Name, func(t *testing.T) {
			if why := skipped[c.Name]; why != "" {
				if c.Kind == "request" {
					if _, err := ParseObservation(c.Body); !errors.Is(err, ErrUnsupported) || !errors.Is(err, ErrInvalid) {
						t.Fatal("checkpoints request not refused as unsupported", err)
					}
				}
				t.Skip(why)
			}
			got, err := parseCase(t, c)
			var refusal *APIError
			if errors.As(err, &refusal) {
				return // a well-formed refusal
			}
			if err != nil {
				t.Fatal(err)
			}
			again, err := Encode(got)
			if err != nil || !sameJSON(t, again, c.Body) {
				t.Fatalf("does not re-encode to the vector: %v\n%s", err, again)
			}
		})
	}
	for _, c := range corpus.Invalid {
		t.Run("refuses/"+c.Name, func(t *testing.T) {
			if why := skipped[c.Name]; why != "" {
				t.Skip(why)
			}
			_, err := parseCase(t, c)
			var v *Violation
			if !errors.As(err, &v) {
				t.Fatal("accepted", err)
			}
			want := ErrResponse
			if c.Kind == "request" {
				want = ErrInvalid
			}
			if !errors.Is(err, want) {
				t.Fatal("refused on the wrong side", err)
			}
			// A semantic vector is refused for its own rule; a schema one
			// for any structural or lexical rule.
			if c.Reason != "schema" && !slices.Contains(v.Reasons, c.Reason) {
				t.Fatalf("refused for %v, want %s", v.Reasons, c.Reason)
			}
		})
	}
	for _, c := range corpus.Lexical {
		t.Run("lexical/"+c.Name, func(t *testing.T) {
			limit := MaxBody
			if c.Kind == "response" {
				limit = MaxReply
			}
			if _, err := lexical([]byte(c.Raw), limit, c.Kind == "response"); err == nil {
				t.Fatal("lexically accepted")
			}
		})
	}
	sessionVectors(t)
}

type sessionCases struct {
	Valid   map[string]json.RawMessage
	Invalid []struct {
		Name, Why string
		Body      json.RawMessage
	}
}

func sessionVectors(t *testing.T) {
	var fixture map[string]json.RawMessage
	readTestdata(t, "web-sessions.json", &fixture)
	parsers := map[string]func([]byte) (any, error){
		"request": func(raw []byte) (any, error) { return ParseSessionRequest(raw) },
		"response": func(raw []byte) (any, error) {
			return ParseSessionReply(raw)
		},
		"config-response": func(raw []byte) (any, error) { return ParseSessionReply(raw) },
		"source": func(raw []byte) (any, error) {
			var s string
			if json.Unmarshal(raw, &s) != nil || !ValidSource(s) {
				return nil, ErrInvalid
			}
			return s, nil
		},
	}
	if len(fixture) != len(parsers)+2 {
		t.Fatal("web session fixture sets changed", len(fixture))
	}
	for label, parse := range parsers {
		var cases sessionCases
		if err := json.Unmarshal(fixture[label], &cases); err != nil || len(cases.Valid) == 0 || len(cases.Invalid) == 0 {
			t.Fatal("no cases for", label, err)
		}
		for name, body := range cases.Valid {
			t.Run("web/"+label+"/accepts/"+name, func(t *testing.T) {
				got, err := parse(body)
				var refusal *APIError
				if errors.As(err, &refusal) && label != "request" {
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if label == "response" || label == "config-response" {
					var e struct{ Operation string }
					_ = json.Unmarshal(body, &e)
					again, err := Encode(Envelope{SessionVersion, e.Operation, true, got, nil})
					if err != nil || !sameJSON(t, again, body) {
						t.Fatalf("does not re-encode: %v %s", err, again)
					}
				}
			})
		}
		for _, c := range cases.Invalid {
			t.Run("web/"+label+"/refuses/"+c.Name, func(t *testing.T) {
				if _, err := parse(c.Body); err == nil || errors.As(err, new(*APIError)) {
					t.Fatal("accepted:", c.Why, err)
				}
			})
		}
	}
}

func TestEncodeRefusesOverMiB(t *testing.T) {
	result := map[string]string{"pad": ""}
	envelope := Envelope{SessionVersion, OperationSession, true, result, nil}
	small, err := Encode(envelope)
	if err != nil {
		t.Fatal(err)
	}
	result["pad"] = strings.Repeat("a", MaxReply-len(small))
	if raw, err := Encode(envelope); err != nil || len(raw) != MaxReply {
		t.Fatal("a reply of exactly 1 MiB refused", err, len(raw))
	}
	result["pad"] += "a"
	if raw, err := Encode(envelope); !errors.Is(err, ErrTooLarge) || raw != nil {
		t.Fatal("a reply over 1 MiB encoded", err)
	}
}

func TestEncodeRefusesWhatTheViewerRefuses(t *testing.T) {
	for name, v := range map[string]any{
		"nil items":     Success(OpInventory, strings.Repeat("a", 64), time.Unix(0, 0), time.Unix(60, 0), &InventoryResult{Complete: true}),
		"negative exit": TimelineItem{Source: "run", RunID: strings.Repeat("9", 32), Outcome: "known", ExitCode: new(int32(-1))},
	} {
		if _, err := Encode(v); !errors.Is(err, ErrResponse) {
			t.Fatal(name, "encoded", err)
		}
	}
	ok := Success(OpInventory, strings.Repeat("a", 64), time.Unix(0, 0), time.Unix(60, 0), &InventoryResult{Items: []InventoryItem{}, Complete: true})
	raw, err := Encode(ok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseReply(raw, 200, Observation{Operation: OpInventory}); err != nil {
		t.Fatal("an encoded reply does not parse", err, string(raw))
	}
}

func TestBodyLimitsApplyBeforeDecode(t *testing.T) {
	for _, c := range []struct {
		limit int
		reply bool
	}{{MaxBody, false}, {MaxReply, true}} {
		at := append([]byte("{}"), bytes.Repeat([]byte(" "), c.limit-2)...)
		if _, err := lexical(at, c.limit, c.reply); err != nil {
			t.Fatal("limit refused", err)
		}
		if _, err := lexical(append(at, ' '), c.limit, c.reply); err == nil {
			t.Fatal("over limit accepted")
		}
	}
	if _, err := lexical([]byte{'"', 0xff, '"'}, MaxReply, true); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
	deep := strings.Repeat("[", 33) + strings.Repeat("]", 33)
	if _, err := lexical([]byte(deep), MaxBody, false); err != nil {
		t.Fatal("32 levels below the top refused", err)
	}
	if _, err := lexical([]byte("["+deep+"]"), MaxBody, false); err == nil {
		t.Fatal("33 levels accepted")
	}
}

func TestStrictNamesAreExact(t *testing.T) {
	for _, raw := range []string{
		`{"VERSION":"superbench.web-session.v1","key_login":{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAw"}}`,
		`{"version":"superbench.web-session.v1","key_login":{"Code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAw"}}`,
		`{"version":"superbench.web-session.v1","Version":"superbench.web-session.v1","key_login":{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAw"}}`,
		`{"version":"superbench.web-session.v1","key_login":{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAw","code":"x"}}`,
		`{"version":"superbench.web-session.v1","key_login":{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\ud800"}}`,
	} {
		if _, err := ParseSessionRequest([]byte(raw)); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted", raw)
		}
	}
	if _, err := ParseObservation([]byte(`{"version":"superbench.observation.v1","Operation":"host"}`)); !errors.Is(err, ErrInvalid) {
		t.Fatal("observation name matched without case")
	}
}

func TestObservationRoundTrips(t *testing.T) {
	for _, raw := range []string{
		`{"version":"superbench.observation.v1","operation":"tree","snapshot":"` + strings.Repeat("a", 64) + `","key":"k","bench_id":"` + strings.Repeat("1", 32) + `","path":""}`,
		`{"version":"superbench.observation.v1","operation":"file","snapshot":"` + strings.Repeat("a", 64) + `","key":"k","bench_id":"` + strings.Repeat("1", 32) + `","member":"a","path":"src/x","offset":0,"length":1}`,
		`{"version":"superbench.observation.v1","operation":"diff","snapshot":"` + strings.Repeat("a", 64) + `","key":"k","bench_id":"` + strings.Repeat("1", 32) + `","compare":"worktree_base","cursor":"c"}`,
		`{"version":"superbench.observation.v1","operation":"host"}`,
	} {
		o, err := ParseObservation([]byte(raw))
		if err != nil {
			t.Fatal(raw, err)
		}
		again, err := json.Marshal(o)
		if err != nil || !sameJSON(t, again, []byte(raw)) {
			t.Fatal("does not round-trip", raw, string(again))
		}
	}
}

func TestSessionReplyTimes(t *testing.T) {
	s := Session{Session: strings.Repeat("s", 43), Principal: "ada", ExpiresAt: time.Date(2026, 12, 3, 18, 0, 0, 123456789, time.FixedZone("x", 3600)), GrantsUntil: time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC)}
	raw, err := Encode(Envelope{SessionVersion, OperationSession, true, s, nil})
	if err != nil || !strings.Contains(string(raw), `"expires_at":"2026-12-03T17:00:00.123Z"`) {
		t.Fatal(err, string(raw))
	}
	got, err := ParseSessionReply(raw)
	if err != nil || !got.(*Session).ExpiresAt.Equal(s.ExpiresAt.Truncate(time.Millisecond)) {
		t.Fatal(err, got)
	}
}

// A diff file's hidden, binary and too_large are true or absent, never false.
func TestDiffFlagsAreTrueOrAbsent(t *testing.T) {
	var corpus struct{ Valid []observationCase }
	readTestdata(t, "observations.json", &corpus)
	for _, c := range corpus.Valid {
		if c.Name != "diff_worktree_base_response" {
			continue
		}
		req, err := ParseObservation(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(c.Body, &body); err != nil {
			t.Fatal(err)
		}
		file := body["result"].(map[string]any)["files"].([]any)[1].(map[string]any)
		if file["binary"] != true {
			t.Fatal("vector changed", file)
		}
		file["binary"] = false
		raw, _ := json.Marshal(body)
		if _, err := ParseReply(raw, 200, req); !errors.Is(err, ErrResponse) {
			t.Fatal("binary: false accepted", err)
		}
		return
	}
	t.Fatal("vector gone")
}

// History ids strictly descend even when rows share a time.
func TestTimelineHistoryIDsDescend(t *testing.T) {
	at := time.Date(2026, 11, 16, 0, 50, 0, 0, time.UTC)
	req := Observation{Operation: OpTimeline, Key: "k", BenchID: bench}
	for _, ids := range [][2]uint64{{7, 7}, {6, 7}} {
		items := []TimelineItem{{Source: "history", At: at, ID: ids[0], Kind: "ready", Generation: 1}, {Source: "history", At: at, ID: ids[1], Kind: "ready", Generation: 1}}
		raw, err := Encode(Success(OpTimeline, snap, at, at.Add(time.Minute), &TimelineResult{Key: "k", BenchID: bench, Coverage: "retained", Items: items, Complete: true}))
		if err != nil {
			t.Fatal(err)
		}
		var v *Violation
		if _, err := ParseReply(raw, 200, req); !errors.As(err, &v) || !slices.Contains(v.Reasons, "timeline_order") {
			t.Fatal("ids", ids, "accepted", err)
		}
	}
}

func TestEncodeObservationRefusesWhatTheContractRefuses(t *testing.T) {
	at := time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC)
	treeReq := Observation{Operation: OpTree, Snapshot: snap, Key: "k", BenchID: bench, Member: "a"}
	tree := func(entries ...TreeEntry) Observed {
		return Success(OpTree, snap, at, at.Add(time.Minute), &TreeResult{Key: "k", BenchID: bench, Member: "a", Entries: entries, Complete: true})
	}
	size := uint64(3)
	diffReq := Observation{Operation: OpDiff, Snapshot: snap, Key: "k", BenchID: bench, Compare: CompareWorktreeBase}
	files := []DiffFile{{Repository: "b", Path: ".env", Status: "modified", Hidden: true, Additions: &size}}
	timelineReq := Observation{Operation: OpTimeline, Key: "k", BenchID: bench}
	many := make([]InventoryItem, 101)
	for i := range many {
		many[i] = InventoryItem{Key: fmt.Sprintf("k%03d", i), BenchID: bench, Kind: "scalar", Phase: "ready", Availability: "unleased", MemberNames: []string{}, History: "retained",
			Host: HostRef{"h", "H"}, Storage: Storage{ByteObservation{}, ByteObservation{}, ByteObservation{}}}
	}
	invReq := Observation{Operation: OpInventory}
	for name, c := range map[string]struct {
		req Observation
		v   any
	}{
		"hidden entry with a size":   {treeReq, tree(TreeEntry{Name: ".env", Kind: "file", Hidden: true, Size: &size})},
		"hidden entry readable":      {treeReq, tree(TreeEntry{Name: ".env", Kind: "file", Hidden: true, Readable: true})},
		"ignored file":               {treeReq, tree(TreeEntry{Name: "x", Kind: "file", Ignored: true})},
		"symlink readable":           {treeReq, tree(TreeEntry{Name: "x", Kind: "symlink", Readable: true})},
		"hidden diff file counts":    {diffReq, Success(OpDiff, snap, at, at.Add(time.Minute), &DiffResult{Key: "k", BenchID: bench, Compare: CompareWorktreeBase, Files: &files, Complete: true})},
		"unknown timeline source":    {timelineReq, Success(OpTimeline, snap, at, at.Add(time.Minute), &TimelineResult{Key: "k", BenchID: bench, Coverage: "retained", Items: []TimelineItem{{Source: "watch", At: at}}, Complete: true})},
		"ok with nil result":         {treeReq, Success(OpTree, snap, at, at.Add(time.Minute), nil)},
		"bad key pattern":            {treeReq, Success(OpTree, snap, at, at.Add(time.Minute), &TreeResult{Key: "-k", BenchID: bench, Member: "a", Entries: []TreeEntry{}, Complete: true})},
		"over 100 items":             {invReq, Success(OpInventory, snap, at, at.Add(time.Minute), &InventoryResult{Items: many, Complete: true})},
		"refusal with unlisted code": {treeReq, Refused{ObservationVersion, OpTree, false, APIError{"nope", RefusedMessage}}},
		"refusal with wrong status":  {treeReq, Refuse(OpTree, CodeNotFound)},
	} {
		if raw, err := EncodeObservation(c.req, 200, c.v); err == nil {
			t.Fatalf("%s: encoded %s", name, raw)
		}
	}
	if _, err := EncodeObservation(treeReq, 200, tree(TreeEntry{Name: ".env", Kind: "file", Hidden: true}, TreeEntry{Name: "n", Kind: "directory", Ignored: true})); err != nil {
		t.Fatal("a valid tree refused", err)
	}
	if _, err := EncodeObservation(treeReq, 404, Refuse(OpTree, CodeNotFound)); err != nil {
		t.Fatal("a valid refusal refused", err)
	}
}

func TestEncodeSessionReplyChecksTheContract(t *testing.T) {
	s := Session{Session: strings.Repeat("s", 43), Principal: "ada", ExpiresAt: time.Now(), GrantsUntil: time.Now()}
	if _, err := EncodeSessionReply(Envelope{SessionVersion, OperationSession, true, s, nil}); err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]Envelope{
		"bad principal": {SessionVersion, OperationSession, true, Session{Session: s.Session, Principal: "-ada", ExpiresAt: s.ExpiresAt, GrantsUntil: s.GrantsUntil}, nil},
		"short handle":  {SessionVersion, OperationSession, true, Session{Session: "s", Principal: "ada", ExpiresAt: s.ExpiresAt, GrantsUntil: s.GrantsUntil}, nil},
		"no result":     {SessionVersion, OperationSession, true, nil, nil},
		"unknown code":  {SessionVersion, OperationSession, false, nil, &APIError{"nope", "no"}},
		"nine issuers":  {SessionVersion, OperationConfig, true, Config{Issuers: make([]ConfigIssuer, 9)}, nil},
	} {
		if _, err := EncodeSessionReply(e); err == nil {
			t.Fatal(name, "encoded")
		}
	}
}

func TestOIDCLoginNeverMarshals(t *testing.T) {
	login := &OIDCLogin{Issuer: "accounts", IDToken: "secret.token.value", Nonce: strings.Repeat("n", 16)}
	if raw, err := json.Marshal(sessionWire{SessionVersion, login, nil}); err == nil || strings.Contains(string(raw), "secret") {
		t.Fatal("an ID token was marshalled", string(raw))
	}
	if _, err := ParseSessionRequest([]byte(`{"version":"superbench.web-session.v1","oidc":{"issuer":"accounts","id_token":"secret.token.value","nonce":"nnnnnnnnnnnnnnnn"}}`)); err != nil {
		t.Fatal("decoding still works", err)
	}
}

// The structural belt: these never marshal, whatever validation follows.
func TestMarshalRefusesHiddenSizesAndUnknownSources(t *testing.T) {
	n := uint64(1)
	for name, v := range map[string]any{
		"hidden entry with a size":  TreeEntry{Name: ".env", Kind: "file", Hidden: true, Size: &n},
		"hidden entry readable":     TreeEntry{Name: ".env", Kind: "file", Hidden: true, Readable: true},
		"ignored entry with a size": TreeEntry{Name: "n", Kind: "directory", Ignored: true, Size: &n},
		"ignored file":              TreeEntry{Name: "n", Kind: "file", Ignored: true},
		"hidden file additions":     DiffFile{Repository: "b", Path: ".env", Status: "modified", Hidden: true, Additions: &n},
		"hidden file deletions":     DiffFile{Repository: "b", Path: ".env", Status: "modified", Hidden: true, Deletions: &n},
		"empty timeline source":     TimelineItem{},
		"unknown timeline source":   TimelineItem{Source: "watch"},
	} {
		if raw, err := json.Marshal(v); err == nil {
			t.Fatalf("%s: marshalled %s", name, raw)
		}
	}
}
