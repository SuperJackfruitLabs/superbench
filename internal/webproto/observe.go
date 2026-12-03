package webproto

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const ObservationVersion = "superbench.observation.v1"

// Observation operations the web serves. The released contract also names
// "checkpoints"; the web does not serve it (timeline supersedes it) and
// ParseObservation refuses it with ErrUnsupported.
const (
	OpInventory = "inventory"
	OpNow       = "now"
	OpHost      = "host"
	OpTimeline  = "timeline"
	OpTree      = "tree"
	OpFile      = "file"
	OpDiff      = "diff"
	OpLog       = "log"

	opCheckpoints = "checkpoints"
)

// Diff comparisons; an absent compare means CompareWorktreeCheckpoint.
const (
	CompareWorktreeBase       = "worktree_base"
	CompareCheckpointBase     = "checkpoint_base"
	CompareWorktreeCheckpoint = "worktree_checkpoint"
)

// Observation refusal codes; their HTTP status is ObservationStatus.
const (
	CodeStaleSnapshot      = "stale_snapshot"
	CodeSnapshotExpired    = "snapshot_expired"
	CodeContentUnavailable = "content_unavailable"
)

// ErrUnsupported is wrapped, beside ErrInvalid, by the refusal of a contract
// operation the web does not serve (checkpoints).
var ErrUnsupported = errors.New("observation operation not served on the web")

// Observation is one parsed read request. Strings are "" and numbers 0 when
// absent; Path "" is the root for tree and the changes list for diff.
type Observation struct {
	Operation      string
	Snapshot       string
	Key            string
	BenchID        string
	Member         string
	Path           string
	Cursor         string
	Limit          int
	Offset         uint64
	Length         int
	RunID          string
	Compare        string
	BaseCheckpoint string
}

// requestFields lists each operation's required and optional fields beside
// version and operation.
var requestFields = map[string][2][]string{
	OpInventory: {nil, {"snapshot", "cursor", "limit"}},
	OpNow:       {{"key", "bench_id"}, {"snapshot"}},
	OpHost:      {nil, {"snapshot"}},
	OpTimeline:  {{"key", "bench_id"}, {"snapshot", "cursor", "limit"}},
	OpTree:      {{"snapshot", "key", "bench_id", "path"}, {"member", "cursor", "limit"}},
	OpFile:      {{"snapshot", "key", "bench_id", "path", "offset", "length"}, {"member"}},
	OpDiff:      {{"snapshot", "key", "bench_id"}, {"member", "path", "base_checkpoint", "cursor", "compare"}},
	OpLog:       {{"snapshot", "key", "bench_id", "run_id", "offset", "length"}, nil},
}

var stringFields = map[string]string{
	"snapshot": "hex64", "key": "key", "bench_id": "hex32", "member": "member",
	"cursor": "cursor", "run_id": "hex32", "base_checkpoint": "hex64",
}

var integerFields = map[string][2]uint64{"limit": {1, 100}, "offset": {0, maxSafe}, "length": {1, 65536}}

// ParseObservation accepts one observation request: at most MaxBody bytes,
// the contract's lexical rules, exactly its operation's fields, canonical
// paths and the snapshot, cursor and compare rules.
func ParseObservation(raw []byte) (Observation, error) {
	tree, err := lexical(raw, MaxBody, false)
	if err != nil {
		return Observation{}, err
	}
	m, _ := tree.(map[string]any)
	op, _ := m["operation"].(string)
	if op == opCheckpoints && m["version"] == ObservationVersion {
		return Observation{}, &Violation{Reasons: []string{"unsupported_operation"}, cause: ErrUnsupported}
	}
	fields, known := requestFields[op]
	if m == nil || m["version"] != ObservationVersion || !known {
		return Observation{}, violation(false, "schema")
	}
	allowed := map[string]bool{"version": true, "operation": true}
	for _, list := range fields {
		for _, name := range list {
			allowed[name] = true
		}
	}
	for _, name := range fields[0] {
		if _, ok := m[name]; !ok {
			return Observation{}, violation(false, "schema")
		}
	}
	o := Observation{Operation: op}
	str := map[string]*string{"snapshot": &o.Snapshot, "key": &o.Key, "bench_id": &o.BenchID, "member": &o.Member,
		"path": &o.Path, "cursor": &o.Cursor, "run_id": &o.RunID, "base_checkpoint": &o.BaseCheckpoint, "compare": &o.Compare}
	for name, value := range m {
		if !allowed[name] {
			return Observation{}, violation(false, "schema")
		}
		if bound, ok := integerFields[name]; ok {
			n, isNumber := value.(json.Number)
			u, err := strconv.ParseUint(string(n), 10, 64)
			if !isNumber || err != nil || u < bound[0] || u > bound[1] {
				return Observation{}, violation(false, "schema")
			}
			switch name {
			case "limit":
				o.Limit = int(u)
			case "offset":
				o.Offset = u
			default:
				o.Length = int(u)
			}
			continue
		}
		s, isString := value.(string)
		if name == "version" || name == "operation" {
			continue
		}
		if !isString {
			return Observation{}, violation(false, "schema")
		}
		if p, ok := stringFields[name]; ok && !patterns[p].MatchString(s) ||
			name == "compare" && !contains([]string{CompareWorktreeBase, CompareCheckpointBase, CompareWorktreeCheckpoint}, s) ||
			name == "path" && (utf8.RuneCountInString(s) > 1024 || op != OpTree && s == "") {
			return Observation{}, violation(false, "schema")
		}
		*str[name] = s
	}
	_, hasPath := m["path"]
	_, hasCursor := m["cursor"]
	_, hasSnapshot := m["snapshot"]
	_, hasBase := m["base_checkpoint"]
	switch {
	case op == OpDiff && (o.Compare == CompareWorktreeBase) == hasBase:
		return Observation{}, violation(false, "schema")
	case hasPath && !CanonicalPath(o.Path, op == OpTree):
		return Observation{}, violation(false, "path")
	case op == OpInventory && hasCursor != hasSnapshot:
		return Observation{}, violation(false, "inventory_cursor")
	case op == OpTimeline && hasCursor != hasSnapshot:
		return Observation{}, violation(false, "timeline_cursor")
	}
	return o, nil
}

// MarshalJSON writes exactly the request fields of o's operation.
func (o Observation) MarshalJSON() ([]byte, error) {
	m := map[string]any{"version": ObservationVersion, "operation": o.Operation}
	for name, value := range map[string]string{"snapshot": o.Snapshot, "key": o.Key, "bench_id": o.BenchID, "member": o.Member,
		"cursor": o.Cursor, "run_id": o.RunID, "base_checkpoint": o.BaseCheckpoint, "compare": o.Compare, "path": o.Path} {
		if value != "" || name == "path" && (o.Operation == OpTree || o.Operation == OpFile) {
			m[name] = value
		}
	}
	if o.Limit != 0 {
		m["limit"] = o.Limit
	}
	if o.Operation == OpFile || o.Operation == OpLog {
		m["offset"], m["length"] = o.Offset, o.Length
	}
	return json.Marshal(m)
}

var drive = regexp.MustCompile(`^[A-Za-z]:`)

// CanonicalPath reports whether p is an exact member-relative path: at most
// 1024 bytes, no backslash, control character, leading slash or drive, and
// no empty, ".", ".." or ".git" (any case) component. Only the tree root may
// be "".
func CanonicalPath(p string, root bool) bool {
	if len(p) > 1024 {
		return false
	}
	if p == "" {
		return root
	}
	if strings.ContainsAny(p, "\\") || strings.ContainsFunc(p, func(r rune) bool { return r < 32 || r == 127 }) ||
		strings.HasPrefix(p, "/") || drive.MatchString(p) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || strings.ToLower(part) == ".git" {
			return false
		}
	}
	return true
}

// Observed is a successful observation reply. Result is the operation's
// result type: *InventoryResult, *NowResult, *HostResult, *TimelineResult,
// *TreeResult, *FileResult, *DiffResult or *LogResult.
type Observed struct {
	Version    string `json:"version"`
	Operation  string `json:"operation"`
	OK         bool   `json:"ok"`
	Snapshot   string `json:"snapshot"`
	ObservedAt Time   `json:"observed_at"`
	ExpiresAt  Time   `json:"expires_at"`
	Result     any    `json:"result"`
}

// Success builds a successful observation reply.
func Success(operation, snapshot string, observedAt, expiresAt time.Time, result any) Observed {
	return Observed{ObservationVersion, operation, true, snapshot, Time{observedAt}, Time{expiresAt}, result}
}

// Refused is a refused observation. Operation is "" when the request had no
// trusted operation.
type Refused struct {
	Version   string   `json:"version"`
	Operation string   `json:"operation,omitempty"`
	OK        bool     `json:"ok"`
	Error     APIError `json:"error"`
}

// RefusedMessage is the one message every observation refusal carries.
const RefusedMessage = "Observation unavailable"

// Refuse builds a refused observation reply with the generic message.
func Refuse(operation, code string) Refused {
	return Refused{ObservationVersion, operation, false, APIError{code, RefusedMessage}}
}

// ObservationStatus is the HTTP status of an observation refusal code.
func ObservationStatus(code string) int {
	return map[string]int{CodeInvalidRequest: 400, CodeForbidden: 403, CodeNotFound: 404, CodeUnavailable: 503,
		CodeStaleSnapshot: 409, CodeContentUnavailable: 409, CodeSnapshotExpired: 410}[code]
}

type HostRef struct {
	ID    string `json:"id" v:"p=key"`
	Label string `json:"label" v:"n=1-128"`
}

// ByteObservation is a measured byte count, or unavailable: never zero for
// unknown.
type ByteObservation struct {
	Available bool
	Bytes     uint64
}

type byteWire struct {
	Status string  `json:"status" v:"e=available|unavailable"`
	Bytes  *uint64 `json:"bytes,omitempty"`
}

func (b ByteObservation) MarshalJSON() ([]byte, error) {
	if !b.Available {
		return json.Marshal(byteWire{Status: "unavailable"})
	}
	return json.Marshal(byteWire{"available", &b.Bytes})
}

func (b *ByteObservation) UnmarshalJSON(raw []byte) error {
	var w byteWire
	if err := inner(raw, &w); err != nil {
		return err
	}
	if (w.Status == "available") != (w.Bytes != nil) {
		return errSchema
	}
	*b = ByteObservation{w.Bytes != nil, 0}
	if w.Bytes != nil {
		b.Bytes = *w.Bytes
	}
	return nil
}

// TimeObservation is a recorded time, or unknown: never invented.
type TimeObservation struct {
	Known bool
	At    time.Time
}

type timeWire struct {
	Status string `json:"status" v:"e=known|unknown"`
	At     *Time  `json:"at,omitempty"`
}

func (t TimeObservation) MarshalJSON() ([]byte, error) {
	if !t.Known {
		return json.Marshal(timeWire{Status: "unknown"})
	}
	return json.Marshal(timeWire{"known", &Time{t.At}})
}

func (t *TimeObservation) UnmarshalJSON(raw []byte) error {
	var w timeWire
	if err := inner(raw, &w); err != nil {
		return err
	}
	if (w.Status == "known") != (w.At != nil) {
		return errSchema
	}
	*t = TimeObservation{Known: w.At != nil}
	if w.At != nil {
		t.At = w.At.Time
	}
	return nil
}

// Need is one reason a bench needs a person.
type Need struct {
	Reason string `json:"reason" v:"e=archive_refused|held_for_reconciliation|setup_failed|over_quota"`
	Since  *Time  `json:"since,omitempty"`
}

// Holder is the logical holder of a held bench; Display is untrusted text.
type Holder struct {
	Name    string `json:"name" v:"n=1-128"`
	Source  string `json:"source" v:"e=local|run|agent|unknown"`
	Display string `json:"display" v:"n=1-256"`
	Run     string `json:"run,omitempty" v:"n=1-128"`
	Agent   string `json:"agent,omitempty" v:"n=1-128"`
}

// Checkpoint is confirmed evidence: Kind "scalar" carries ID and Commit;
// "workspace" carries ID, Generation, Seal, ManifestSHA256,
// CheckpointRepository and Members.
type Checkpoint struct {
	Kind                 string
	ID                   string
	Commit               string
	Generation           string
	Seal                 string
	ManifestSHA256       string
	CheckpointRepository string
	Members              []CheckpointMember
}

type CheckpointMember struct {
	Name         string `json:"name" v:"p=member"`
	Branch       string `json:"branch" v:"n=1-255"`
	ObjectFormat string `json:"object_format" v:"e=sha1|sha256"`
	Commit       string `json:"commit" v:"p=commit"`
}

type scalarCheckpoint struct {
	Kind   string `json:"kind" v:"e=scalar"`
	ID     string `json:"id" v:"p=hex64"`
	Commit string `json:"commit" v:"p=commit"`
}

type workspaceCheckpoint struct {
	Kind                 string             `json:"kind" v:"e=workspace"`
	ID                   string             `json:"id" v:"p=hex64"`
	Generation           string             `json:"generation" v:"p=hex32"`
	Seal                 string             `json:"seal" v:"p=commit"`
	ManifestSHA256       string             `json:"manifest_sha256" v:"p=hex64"`
	CheckpointRepository string             `json:"checkpoint_repository" v:"p=member"`
	Members              []CheckpointMember `json:"members" v:"n=0-32"`
}

func (c Checkpoint) MarshalJSON() ([]byte, error) {
	if c.Kind == "scalar" {
		return json.Marshal(scalarCheckpoint{c.Kind, c.ID, c.Commit})
	}
	return json.Marshal(workspaceCheckpoint{c.Kind, c.ID, c.Generation, c.Seal, c.ManifestSHA256, c.CheckpointRepository, c.Members})
}

func (c *Checkpoint) UnmarshalJSON(raw []byte) error {
	var kind struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(raw, &kind) != nil {
		return errSchema
	}
	if kind.Kind == "scalar" {
		var s scalarCheckpoint
		err := inner(raw, &s)
		*c = Checkpoint{Kind: s.Kind, ID: s.ID, Commit: s.Commit}
		return err
	}
	var w workspaceCheckpoint
	err := inner(raw, &w)
	*c = Checkpoint{w.Kind, w.ID, "", w.Generation, w.Seal, w.ManifestSHA256, w.CheckpointRepository, w.Members}
	return err
}

type Storage struct {
	Used      ByteObservation `json:"used"`
	Quota     ByteObservation `json:"quota"`
	Allocated ByteObservation `json:"allocated"`
}

type InventoryItem struct {
	Key               string           `json:"key" v:"p=key"`
	BenchID           string           `json:"bench_id" v:"p=hex32"`
	Kind              string           `json:"kind" v:"e=scalar|workspace"`
	Phase             string           `json:"phase" v:"e=materializing|initializing|prepared|ready|archived|reaping|reaped|reclaiming|reclaimed"`
	Availability      string           `json:"availability" v:"e=held|unleased|blocked"`
	MemberNames       []string         `json:"member_names" v:"n=0-32 ep=member"`
	Checkpoint        *Checkpoint      `json:"checkpoint,omitempty"`
	PendingCheckpoint bool             `json:"pending_checkpoint"`
	TransferState     string           `json:"transfer_state,omitempty" v:"e=relinquishing|transferred"`
	History           string           `json:"history" v:"e=retained|latest_only|unavailable"`
	Host              HostRef          `json:"host"`
	Storage           Storage          `json:"storage"`
	Holder            *Holder          `json:"holder,omitempty"`
	HeldSince         *TimeObservation `json:"held_since,omitempty"`
	NeedsPerson       *[]Need          `json:"needs_person,omitempty" v:"n=0-8"`
}

type InventoryResult struct {
	Items      []InventoryItem `json:"items" v:"n=0-100"`
	NextCursor string          `json:"next_cursor,omitempty" v:"p=cursor"`
	Complete   bool            `json:"complete"`
}

type NowResult struct {
	Key                   string           `json:"key" v:"p=key"`
	BenchID               string           `json:"bench_id" v:"p=hex32"`
	Phase                 string           `json:"phase" v:"e=materializing|initializing|prepared|ready|archived|reaping|reaped|reclaiming|reclaimed"`
	Availability          string           `json:"availability" v:"e=held|unleased|blocked"`
	Holder                *Holder          `json:"holder,omitempty"`
	HeldSince             TimeObservation  `json:"held_since"`
	LastWrite             TimeObservation  `json:"last_write"`
	Checkpoint            *Checkpoint      `json:"checkpoint,omitempty"`
	CheckpointConfirmedAt *TimeObservation `json:"checkpoint_confirmed_at,omitempty"`
	PendingCheckpoint     bool             `json:"pending_checkpoint"`
	TerminalLive          bool             `json:"terminal_live"`
	NeedsPerson           []Need           `json:"needs_person" v:"n=0-8"`
}

type Disk struct {
	Used      ByteObservation `json:"used"`
	Available ByteObservation `json:"available"`
	Total     ByteObservation `json:"total"`
}

type HostResult struct {
	Host        HostRef `json:"host"`
	Disk        Disk    `json:"disk"`
	Benches     uint64  `json:"benches"`
	BenchesHeld uint64  `json:"benches_held"`
}

type TimelineResult struct {
	Key        string         `json:"key" v:"p=key"`
	BenchID    string         `json:"bench_id" v:"p=hex32"`
	Coverage   string         `json:"coverage" v:"e=retained|unavailable"`
	Dropped    uint64         `json:"dropped"`
	Items      []TimelineItem `json:"items" v:"n=0-100"`
	NextCursor string         `json:"next_cursor,omitempty" v:"p=cursor"`
	Complete   bool           `json:"complete"`
}

// TimelineItem is one history row (Source "history"), saved run ("run") or
// setup receipt ("setup"). Only the fields of its source are written.
type TimelineItem struct {
	Source string
	At     time.Time
	// history
	ID              uint64
	Kind            string
	Generation      uint32
	LeaseGeneration *uint64
	Holder          string
	Detail          *HistoryDetail
	Count           *uint64
	LastAt          *time.Time
	// run and setup
	RunID      string
	FinishedAt *time.Time
	Outcome    string
	ExitCode   *int32
}

// HistoryDetail is closed: Reason for archive_refused, From and To for
// phase_changed, Commit for recovered or a scalar confirmation, Members for
// the checkpoint kinds.
type HistoryDetail struct {
	Reason  string         `json:"reason,omitempty" v:"e=unmerged|checkpoint_unconfirmed|workspace_unreadable|mirror_unavailable|other"`
	From    string         `json:"from,omitempty" v:"e=materializing|initializing|prepared|ready|archived|reaping|reaped|reclaiming|reclaimed"`
	To      string         `json:"to,omitempty" v:"e=materializing|initializing|prepared|ready|archived|reaping|reaped|reclaiming|reclaimed"`
	Commit  string         `json:"commit,omitempty" v:"p=commit"`
	Members []MemberCommit `json:"members,omitempty" v:"n=0-32"`
}

type MemberCommit struct {
	Name   string `json:"name" v:"p=member"`
	Commit string `json:"commit" v:"p=commit"`
}

type historyWire struct {
	Source          string         `json:"source" v:"e=history"`
	ID              uint64         `json:"id" v:"n=1-9007199254740991"`
	At              Time           `json:"at"`
	Kind            string         `json:"kind" v:"e=history_started|created|recovered|setup_completed|ready|archived|reclaimed|reaped|phase_changed|leased|lease_renewed|stop_requested|released|checkpoint_recorded|checkpoint_confirmed|archive_refused"`
	Generation      uint32         `json:"generation"`
	LeaseGeneration *uint64        `json:"lease_generation,omitempty"`
	Holder          string         `json:"holder,omitempty" v:"n=1-256"`
	Detail          *HistoryDetail `json:"detail,omitempty"`
	Count           *uint64        `json:"count,omitempty" v:"n=1-9007199254740991"`
	LastAt          *Time          `json:"last_at,omitempty"`
}

type runWire struct {
	Source     string `json:"source" v:"e=run"`
	At         Time   `json:"at"`
	RunID      string `json:"run_id" v:"p=hex32"`
	FinishedAt *Time  `json:"finished_at,omitempty"`
	Outcome    string `json:"outcome" v:"e=known|unknown"`
	ExitCode   *int32 `json:"exit_code,omitempty"`
}

type setupWire struct {
	Source   string `json:"source" v:"e=setup"`
	At       Time   `json:"at"`
	RunID    string `json:"run_id,omitempty" v:"p=hex32"`
	Outcome  string `json:"outcome" v:"e=known|unknown"`
	ExitCode *int32 `json:"exit_code,omitempty"`
}

func wireTime(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	return &Time{*t}
}

func goTime(t *Time) *time.Time {
	if t == nil {
		return nil
	}
	return &t.Time
}

func (i TimelineItem) MarshalJSON() ([]byte, error) {
	switch i.Source {
	case "history":
		return json.Marshal(historyWire{i.Source, i.ID, Time{i.At}, i.Kind, i.Generation, i.LeaseGeneration, i.Holder, i.Detail, i.Count, wireTime(i.LastAt)})
	case "run":
		return json.Marshal(runWire{i.Source, Time{i.At}, i.RunID, wireTime(i.FinishedAt), i.Outcome, i.ExitCode})
	case "setup":
		return json.Marshal(setupWire{i.Source, Time{i.At}, i.RunID, i.Outcome, i.ExitCode})
	}
	return nil, errors.New("webproto: timeline item without a known source")
}

func (i *TimelineItem) UnmarshalJSON(raw []byte) error {
	var source struct {
		Source string `json:"source"`
	}
	if json.Unmarshal(raw, &source) != nil {
		return errSchema
	}
	switch source.Source {
	case "history":
		var w historyWire
		err := inner(raw, &w)
		*i = TimelineItem{Source: w.Source, At: w.At.Time, ID: w.ID, Kind: w.Kind, Generation: w.Generation, LeaseGeneration: w.LeaseGeneration,
			Holder: w.Holder, Detail: w.Detail, Count: w.Count, LastAt: goTime(w.LastAt)}
		return err
	case "run":
		var w runWire
		err := inner(raw, &w)
		*i = TimelineItem{Source: w.Source, At: w.At.Time, RunID: w.RunID, FinishedAt: goTime(w.FinishedAt), Outcome: w.Outcome, ExitCode: w.ExitCode}
		return err
	case "setup":
		var w setupWire
		err := inner(raw, &w)
		*i = TimelineItem{Source: w.Source, At: w.At.Time, RunID: w.RunID, Outcome: w.Outcome, ExitCode: w.ExitCode}
		return err
	}
	return errSchema
}

type TreeResult struct {
	Key        string      `json:"key" v:"p=key"`
	BenchID    string      `json:"bench_id" v:"p=hex32"`
	Member     string      `json:"member,omitempty" v:"p=member"`
	Path       string      `json:"path" v:"n=0-1024"`
	Entries    []TreeEntry `json:"entries" v:"n=0-100"`
	NextCursor string      `json:"next_cursor,omitempty" v:"p=cursor"`
	Complete   bool        `json:"complete"`
}

// TreeEntry is one directory entry. A hidden entry has no Size and is never
// readable; an ignored one is a directory with no Size.
type TreeEntry struct {
	Name     string  `json:"name" v:"n=1-255"`
	Kind     string  `json:"kind" v:"e=file|directory|symlink|unavailable"`
	Readable bool    `json:"readable"`
	Size     *uint64 `json:"size,omitempty"`
	Hidden   bool    `json:"hidden,omitempty"`
	Ignored  bool    `json:"ignored,omitempty"`
}

type treeEntry TreeEntry

// MarshalJSON refuses a hidden entry with a size or readable, and an ignored
// one that is sized or not a directory, so a producer bug surfaces.
func (e TreeEntry) MarshalJSON() ([]byte, error) {
	if e.Hidden && (e.Size != nil || e.Readable) || e.Ignored && (e.Size != nil || e.Kind != "directory") {
		return nil, errors.New("webproto: hidden or ignored tree entry carries a size or bytes")
	}
	return json.Marshal(treeEntry(e))
}

type FileResult struct {
	Key           string `json:"key" v:"p=key"`
	BenchID       string `json:"bench_id" v:"p=hex32"`
	Member        string `json:"member,omitempty" v:"p=member"`
	Path          string `json:"path" v:"n=1-1024"`
	Offset        uint64 `json:"offset"`
	DataBase64    string `json:"data_base64" v:"p=base64 n=0-87384"`
	ContentSHA256 string `json:"content_sha256" v:"p=hex64"`
	TotalBytes    uint64 `json:"total_bytes"`
	Complete      bool   `json:"complete"`
}

// DiffResult is either one file's bytes (DataBase64 and ContentSHA256, with
// Path) or the changes list (Files, without Path).
type DiffResult struct {
	Key            string      `json:"key" v:"p=key"`
	BenchID        string      `json:"bench_id" v:"p=hex32"`
	Member         string      `json:"member,omitempty" v:"p=member"`
	BaseCheckpoint string      `json:"base_checkpoint,omitempty" v:"p=hex64"`
	DataBase64     *string     `json:"data_base64,omitempty" v:"n=0-87384"`
	ContentSHA256  string      `json:"content_sha256,omitempty" v:"p=hex64"`
	NextCursor     string      `json:"next_cursor,omitempty" v:"p=cursor"`
	Complete       bool        `json:"complete"`
	Compare        string      `json:"compare,omitempty" v:"e=worktree_base|checkpoint_base|worktree_checkpoint"`
	Path           string      `json:"path,omitempty" v:"n=1-1024"`
	Truncated      bool        `json:"truncated,omitempty"`
	Files          *[]DiffFile `json:"files,omitempty" v:"n=0-100"`
}

// DiffFile is one changed path; a hidden one carries no counts.
type DiffFile struct {
	Repository string  `json:"repository" v:"p=member"`
	Path       string  `json:"path" v:"n=1-1024"`
	Status     string  `json:"status" v:"e=added|modified|deleted|renamed"`
	Hidden     Flag    `json:"hidden,omitempty"`
	Binary     Flag    `json:"binary,omitempty"`
	TooLarge   Flag    `json:"too_large,omitempty"`
	Additions  *uint64 `json:"additions,omitempty"`
	Deletions  *uint64 `json:"deletions,omitempty"`
}

type diffFile DiffFile

// MarshalJSON refuses a hidden file with counts, so a producer bug surfaces.
func (f DiffFile) MarshalJSON() ([]byte, error) {
	if f.Hidden && (f.Additions != nil || f.Deletions != nil) {
		return nil, errors.New("webproto: hidden diff file carries counts")
	}
	return json.Marshal(diffFile(f))
}

// Flag is a field that is either true or absent.
type Flag bool

func (f *Flag) UnmarshalJSON(raw []byte) error {
	if string(raw) != "true" {
		return errSchema
	}
	*f = true
	return nil
}

type LogResult struct {
	Key             string  `json:"key" v:"p=key"`
	BenchID         string  `json:"bench_id" v:"p=hex32"`
	RunID           string  `json:"run_id" v:"p=hex32"`
	Capture         string  `json:"capture" v:"e=sealed|interrupted|unsealed|collected|absent"`
	Outcome         string  `json:"outcome" v:"e=known|unknown"`
	Offset          uint64  `json:"offset"`
	DataBase64      *string `json:"data_base64,omitempty" v:"n=0-87384"`
	ContentSHA256   string  `json:"content_sha256,omitempty" v:"p=hex64"`
	ObservedBytes   uint64  `json:"observed_bytes"`
	CaptureComplete bool    `json:"capture_complete"`
	Complete        bool    `json:"complete"`
}
