package webproto

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// maxTTL is the longest a snapshot may live past its observation.
const maxTTL = 5 * time.Minute

type observedWire struct {
	Version    string          `json:"version" v:"e=superbench.observation.v1"`
	Operation  string          `json:"operation" v:"e=inventory|now|host|timeline|tree|file|diff|log"`
	OK         bool            `json:"ok"`
	Snapshot   string          `json:"snapshot" v:"p=hex64"`
	ObservedAt string          `json:"observed_at" v:"n=1-40"`
	ExpiresAt  string          `json:"expires_at" v:"n=1-40"`
	Result     json.RawMessage `json:"result"`
}

type refusedWire struct {
	Version   string   `json:"version" v:"e=superbench.observation.v1"`
	Operation string   `json:"operation,omitempty" v:"e=inventory|checkpoints|tree|file|diff|log|now|host|timeline"`
	OK        bool     `json:"ok"`
	Error     APIError `json:"error"`
}

func newResult(operation string) any {
	return map[string]any{OpInventory: &InventoryResult{}, OpNow: &NowResult{}, OpHost: &HostResult{}, OpTimeline: &TimelineResult{},
		OpTree: &TreeResult{}, OpFile: &FileResult{}, OpDiff: &DiffResult{}, OpLog: &LogResult{}}[operation]
}

// ParseReply checks an observation reply against the request it answers and
// its HTTP status, as the contract's conformance adapter does. It returns a
// success with its typed Result, a well-formed refusal as its *APIError, or a
// *Violation naming every rule the reply breaks. benchd's tests use it to
// hold produced replies to the contract.
func ParseReply(raw []byte, status int, req Observation) (Observed, error) {
	tree, err := lexical(raw, MaxReply, true)
	if err != nil {
		return Observed{}, err
	}
	top, _ := tree.(map[string]any)
	if ok, _ := top["ok"].(bool); !ok {
		var w refusedWire
		if err := strict(raw, &w, MaxReply, true); err != nil {
			return Observed{}, err
		}
		code := ObservationStatus(w.Error.Code)
		var reasons []string
		if code == 0 {
			return Observed{}, violation(true, "schema")
		}
		if code != status {
			reasons = append(reasons, "http_status")
		}
		if w.Operation != "" && w.Operation != req.Operation {
			reasons = append(reasons, "operation")
		}
		if reasons != nil {
			return Observed{}, violation(true, reasons...)
		}
		return Observed{}, &w.Error
	}
	var w observedWire
	if err := strict(raw, &w, MaxReply, true); err != nil {
		return Observed{}, err
	}
	result := newResult(w.Operation)
	if err := strict(w.Result, result, MaxReply, true); err != nil {
		return Observed{}, err
	}
	e := &errs{}
	e.add(status != 200, "http_status")
	e.add(w.Operation != req.Operation, "operation")
	e.add(req.Snapshot != "" && w.Snapshot != req.Snapshot, "snapshot")
	at, ok1 := parseTime(w.ObservedAt)
	until, ok2 := parseTime(w.ExpiresAt)
	e.add(!ok1 || !ok2 || until.Before(at) || until.Sub(at) > maxTTL, "snapshot_time")
	resultErrors(e, result, req)
	if e.list != nil {
		return Observed{}, violation(true, e.list...)
	}
	return Observed{ObservationVersion, w.Operation, true, w.Snapshot, Time{at}, Time{until}, result}, nil
}

// EncodeObservation encodes an observation reply (Observed or Refused) and
// refuses it unless ParseReply accepts the bytes for req and status: the
// contract's shapes, bounds and semantic rules. benchd encodes every
// observation reply with it. A refusal with a listed code counts as accepted.
func EncodeObservation(req Observation, status int, v any) ([]byte, error) {
	raw, err := Encode(v)
	if err != nil {
		return nil, err
	}
	var refusal *APIError
	if _, err := ParseReply(raw, status, req); err != nil && !errors.As(err, &refusal) {
		return nil, err
	}
	return raw, nil
}

type errs struct{ list []string }

func (e *errs) add(failed bool, reason string) {
	if failed && !slices.Contains(e.list, reason) {
		e.list = append(e.list, reason)
	}
}

// echo: a field the request named comes back unchanged.
func (e *errs) echo(asked, answered string) { e.add(asked != "" && answered != asked, "identity") }

func (e *errs) bench(req Observation, key, benchID string) {
	e.echo(req.Key, key)
	e.echo(req.BenchID, benchID)
}

func (e *errs) page(complete bool, next string) { e.add(complete != (next == ""), "page_complete") }

func resultErrors(e *errs, result any, req Observation) {
	switch r := result.(type) {
	case *InventoryResult:
		e.page(r.Complete, r.NextCursor)
		for i, item := range r.Items {
			e.add(i > 0 && r.Items[i-1].Key >= item.Key, "inventory_order")
			inventoryErrors(e, item)
		}
	case *NowResult:
		e.bench(req, r.Key, r.BenchID)
		e.add(r.HeldSince.Known && r.Availability != "held", "held_since")
		e.add((r.Availability == "held") != (r.Holder != nil), "holder_state")
		e.add(r.CheckpointConfirmedAt != nil && r.CheckpointConfirmedAt.Known && r.Checkpoint == nil, "checkpoint_time")
		checkpointErrors(e, r.Checkpoint)
	case *HostResult:
		e.add(r.BenchesHeld > r.Benches, "host_counts")
	case *TimelineResult:
		e.bench(req, r.Key, r.BenchID)
		e.page(r.Complete, r.NextCursor)
		timelineErrors(e, r)
	case *TreeResult:
		e.bench(req, r.Key, r.BenchID)
		e.page(r.Complete, r.NextCursor)
		e.add(r.Member != req.Member || r.Path != req.Path, "identity")
		for _, entry := range r.Entries {
			e.add(!CanonicalPath(entry.Name, false) || strings.Contains(entry.Name, "/"), "path")
			e.add(entry.Kind == "symlink" && entry.Readable, "symlink")
			e.add(entry.Hidden && (entry.Size != nil || entry.Readable), "hidden")
			e.add(entry.Ignored && (entry.Kind != "directory" || entry.Size != nil), "ignored")
		}
	case *FileResult:
		e.bench(req, r.Key, r.BenchID)
		e.add(r.Member != req.Member || r.Path != req.Path || r.Offset != req.Offset, "identity")
		contentErrors(e, &r.DataBase64, r.ContentSHA256, req, r.Offset, r.TotalBytes, r.Complete, true)
	case *DiffResult:
		diffErrors(e, r, req)
	case *LogResult:
		e.bench(req, r.Key, r.BenchID)
		e.echo(req.RunID, r.RunID)
		e.add(r.Offset != req.Offset, "identity")
		contentErrors(e, r.DataBase64, r.ContentSHA256, req, r.Offset, r.ObservedBytes, r.Complete, true)
		e.add(r.Capture != "sealed" && r.CaptureComplete, "log_completeness")
		e.add((r.Capture == "absent" || r.Capture == "collected") && (r.DataBase64 != nil || r.ContentSHA256 != ""), "log_unavailable")
		e.add((r.Capture == "sealed" || r.Capture == "interrupted" || r.Capture == "unsealed") && (r.DataBase64 == nil || r.ContentSHA256 == ""), "log_unavailable")
		e.add((r.DataBase64 != nil) != (r.ContentSHA256 != ""), "content_digest")
		e.add(r.Capture != "sealed" && r.Capture != "collected" && r.Outcome != "unknown", "log_outcome")
	}
}

// blockedPhases are never unleased.
var blockedPhases = []string{"materializing", "initializing", "prepared", "archived", "reaping", "reaped", "reclaiming", "reclaimed"}

func inventoryErrors(e *errs, b InventoryItem) {
	names := b.MemberNames
	for i := 1; i < len(names); i++ {
		e.add(names[i-1] >= names[i], "member_names")
	}
	e.add((b.Kind == "scalar") != (len(names) == 0), "member_names")
	e.add((b.TransferState != "" || slices.Contains(blockedPhases, b.Phase) || b.PendingCheckpoint) && b.Availability == "unleased", "availability")
	e.add((b.Phase == "reclaiming" || b.Phase == "reclaimed") && b.Availability == "held", "availability")
	e.add(b.Availability == "held" && b.Holder == nil || b.Availability == "unleased" && b.Holder != nil, "holder_state")
	if h := b.Holder; h != nil {
		e.add(h.Source == "run" && h.Run == "" || h.Source == "agent" && h.Agent == "", "holder_identity")
	}
	e.add(b.HeldSince != nil && b.HeldSince.Known && b.Availability != "held", "held_since")
	if cp := b.Checkpoint; cp != nil {
		e.add(cp.Kind != b.Kind, "checkpoint_kind")
		checkpointErrors(e, cp)
		if b.Kind == "workspace" {
			var members []string
			for _, m := range cp.Members {
				members = append(members, m.Name)
			}
			e.add(!slices.Equal(members, names), "member_names")
		}
	}
}

func commitWidth(format string) int {
	if format == "sha256" {
		return 64
	}
	return 40
}

// checkpointErrors: a workspace checkpoint's members are ordered, include the
// checkpoint repository, and every commit and the seal match their format.
func checkpointErrors(e *errs, cp *Checkpoint) {
	if cp == nil || cp.Kind != "workspace" {
		return
	}
	coordinator := -1
	for i, m := range cp.Members {
		e.add(i > 0 && cp.Members[i-1].Name >= m.Name, "checkpoint_vector")
		e.add(len(m.Commit) != commitWidth(m.ObjectFormat), "object_format")
		if m.Name == cp.CheckpointRepository {
			coordinator = i
		}
	}
	e.add(len(cp.Members) == 0 || coordinator < 0, "checkpoint_vector")
	format := ""
	if coordinator >= 0 {
		format = cp.Members[coordinator].ObjectFormat
	}
	e.add(len(cp.Seal) != commitWidth(format), "seal_format")
}

// detailFields are the detail fields each history kind may carry; the first
// detailRequired of them are required.
var (
	detailFields   = map[string][]string{"archive_refused": {"reason"}, "phase_changed": {"from", "to"}, "recovered": {"commit"}, "checkpoint_recorded": {"members"}, "checkpoint_confirmed": {"members", "commit"}}
	detailRequired = map[string]int{"archive_refused": 1, "phase_changed": 2}
)

func timelineErrors(e *errs, r *TimelineResult) {
	e.add(r.Coverage == "unavailable" && len(r.Items) != 0, "history_coverage")
	var previous *time.Time
	lastID := uint64(0)
	for _, item := range r.Items {
		e.add(previous != nil && item.At.After(*previous), "timeline_order")
		at := item.At
		previous = &at
		if item.Source != "history" {
			e.add((item.Outcome == "known") != (item.ExitCode != nil), "timeline_outcome")
			e.add(item.FinishedAt != nil && item.FinishedAt.Before(item.At), "time")
			continue
		}
		// Newest first: history ids strictly descend, so none repeats.
		e.add(lastID != 0 && item.ID >= lastID, "timeline_order")
		lastID = item.ID
		folded := item.Count != nil || item.LastAt != nil
		e.add(folded && (item.Kind != "archive_refused" || item.Count == nil || item.LastAt == nil || item.LastAt.Before(item.At)), "timeline_fold")
		var present []string
		if d := item.Detail; d != nil {
			for name, has := range map[string]bool{"reason": d.Reason != "", "from": d.From != "", "to": d.To != "", "commit": d.Commit != "", "members": d.Members != nil} {
				if has {
					present = append(present, name)
				}
			}
		}
		allowed := detailFields[item.Kind]
		for _, name := range present {
			e.add(!slices.Contains(allowed, name), "timeline_detail")
		}
		for _, name := range allowed[:detailRequired[item.Kind]] {
			e.add(!slices.Contains(present, name), "timeline_detail")
		}
	}
}

func diffErrors(e *errs, r *DiffResult, req Observation) {
	e.bench(req, r.Key, r.BenchID)
	e.echo(req.Path, r.Path)
	e.echo(req.BaseCheckpoint, r.BaseCheckpoint)
	e.echo(req.Compare, r.Compare)
	e.add(r.Member != req.Member, "identity")
	e.page(r.Complete, r.NextCursor)
	// The schema's two rules: compare decides base_checkpoint, and a reply is
	// either one file's bytes or the changes list.
	bytesMode := r.DataBase64 != nil && r.ContentSHA256 != "" && r.Files == nil
	listMode := r.Files != nil && r.DataBase64 == nil && r.ContentSHA256 == ""
	e.add((r.Compare == CompareWorktreeBase) == (r.BaseCheckpoint != "") || !bytesMode && !listMode, "schema")
	list := r.Files != nil
	e.add(list != (req.Path == ""), "diff_list")
	// A cut list says so on its first page, a cut file on its last.
	e.add(r.Truncated && (list && req.Cursor != "" || !list && !r.Complete), "diff_truncated")
	if list {
		for _, f := range *r.Files {
			e.add(!CanonicalPath(f.Path, false), "path")
			e.add(bool(f.Hidden) && (f.Additions != nil || f.Deletions != nil), "hidden")
		}
	}
	contentErrors(e, r.DataBase64, r.ContentSHA256, req, 0, 0, false, false)
}

// contentErrors: data is canonical base64 of at most 64 KiB (and the length
// asked), digested by sha; for a file or log, offset plus the chunk stays
// within total and complete says whether it reached it.
func contentErrors(e *errs, data *string, sha string, req Observation, offset, total uint64, complete, ranged bool) {
	if data == nil {
		return
	}
	chunk, err := base64.StdEncoding.Strict().DecodeString(*data)
	limit := 65536
	if req.Length != 0 {
		limit = min(limit, req.Length)
	}
	e.add(err != nil || base64.StdEncoding.EncodeToString(chunk) != *data || len(chunk) > limit, "content_size")
	sum := sha256.Sum256(chunk)
	e.add(hex.EncodeToString(sum[:]) != sha, "content_digest")
	if ranged {
		end := offset + uint64(len(chunk))
		e.add(end > total || end > maxSafe, "content_range")
		e.add(complete != (end == total), "content_complete")
	}
}
