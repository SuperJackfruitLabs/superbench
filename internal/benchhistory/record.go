package benchhistory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

// Bench is the part of a bench record that events are derived from. Lease
// keeps only ID, Generation, Holder and StopRequested; the token never enters
// a snapshot. Legacy benches have no Phase, WorkspaceID or Generation.
type Bench struct {
	Phase, WorkspaceID   string
	Generation           uint32
	Recovered            bool
	RecoveredFrom        model.WorkspaceRecovery
	Lease                *model.Lease
	Pending, Checkpoint  *model.WorkspaceCheckpoint
	LegacyCheckpoint     string
	ArchivedAt, ReapedAt string
}

// Snapshot holds every bench by key as it was before a change.
type Snapshot map[string]Bench

// Take copies what Record compares, so later changes to records do not reach it.
func Take(records map[string]*model.Bench) Snapshot {
	s := make(Snapshot, len(records))
	for k, b := range records {
		if b != nil {
			s[k] = take(b)
		}
	}
	return s
}

func take(b *model.Bench) Bench {
	var s Bench
	if l := b.Lease; l != nil {
		s.Lease = &model.Lease{ID: l.ID, Generation: l.Generation, Holder: l.Holder, StopRequested: l.StopRequested}
	}
	w := b.Workspace
	if w == nil {
		s.LegacyCheckpoint, s.ArchivedAt, s.ReapedAt = b.Checkpoint, b.ArchivedAt, b.ReapedAt
		return s
	}
	s.Phase, s.WorkspaceID, s.Generation = w.Phase, w.ID, w.Generation
	if w.RecoveredFrom != nil {
		s.Recovered, s.RecoveredFrom = true, *w.RecoveredFrom
	}
	s.Pending, s.Checkpoint = copyCheckpoint(w.Pending), copyCheckpoint(w.Checkpoint)
	return s
}

func copyCheckpoint(c *model.WorkspaceCheckpoint) *model.WorkspaceCheckpoint {
	if c == nil {
		return nil
	}
	out := *c
	out.Members = slices.Clone(c.Members)
	return &out
}

// Detail shapes, one per kind; never a map of arbitrary record fields.
type createdDetail struct {
	WorkspaceID string `json:"workspace_id"`
	Generation  uint32 `json:"generation"`
	Previous    string `json:"previous"`
}
type recoveredDetail struct {
	WorkspaceID string `json:"workspace_id"`
	Generation  uint32 `json:"generation"`
	FromBenchID string `json:"from_bench_id"`
	Commit      string `json:"commit"`
}
type phaseDetail struct {
	From string `json:"from"`
	To   string `json:"to"`
}
type memberDetail struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}
type checkpointDetail struct {
	GenerationID string         `json:"generation_id"`
	Members      []memberDetail `json:"members"`
}
type commitDetail struct {
	Commit string `json:"commit"`
}
type refusalDetail struct {
	Reason string `json:"reason"`
}

// phaseKinds names the phases that have their own kind.
var phaseKinds = map[string]string{"prepared": "setup_completed", "ready": "ready", "archived": "archived", "reclaimed": "reclaimed", "reaped": "reaped"}

type event struct {
	kind   string
	lease  *model.Lease
	detail any
}

// Record inserts, in the caller's transaction, the events that turn before
// into after, key by key in sorted order, then applies the per-bench cap.
// A key whose records did not change records nothing.
func Record(tx *sql.Tx, before Snapshot, after map[string]*model.Bench, now string) error {
	keys := make([]string, 0, len(after))
	for k, b := range after {
		if b != nil {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		b := after[key]
		events := derive(before, key, b)
		if len(events) == 0 {
			continue
		}
		generation := uint32(0)
		if b.Workspace != nil {
			generation = b.Workspace.Generation
		}
		for _, e := range events {
			if err := insert(tx, key, generation, now, e); err != nil {
				return err
			}
		}
		if err := trim(tx, key); err != nil {
			return err
		}
	}
	return nil
}

func derive(before Snapshot, key string, b *model.Bench) []event {
	next := take(b)
	prev, ok := before[key]
	var out []event
	if !ok || prev.WorkspaceID != next.WorkspaceID || prev.Generation != next.Generation {
		// A new bench, or a new generation of the key: compare with nothing.
		if next.Recovered {
			out = append(out, event{kind: "recovered", detail: recoveredDetail{next.WorkspaceID, next.Generation, next.RecoveredFrom.BenchID, next.RecoveredFrom.Commit}})
		} else {
			previous := ""
			if b.Workspace != nil {
				previous = b.Workspace.Previous
			}
			out = append(out, event{kind: "created", detail: createdDetail{next.WorkspaceID, next.Generation, previous}})
		}
		prev = Bench{}
	} else {
		out = append(out, phases(prev, next)...)
	}
	out = append(out, leases(prev.Lease, next.Lease)...)
	return append(out, checkpoints(prev, next)...)
}

func phases(prev, next Bench) []event {
	var out []event
	if prev.Phase != next.Phase {
		if kind, ok := phaseKinds[next.Phase]; ok {
			out = append(out, event{kind: kind})
		} else {
			out = append(out, event{kind: "phase_changed", detail: phaseDetail{prev.Phase, next.Phase}})
		}
	}
	if prev.ArchivedAt == "" && next.ArchivedAt != "" {
		out = append(out, event{kind: "archived"})
	}
	if prev.ReapedAt == "" && next.ReapedAt != "" {
		out = append(out, event{kind: "reaped"})
	}
	return out
}

func leases(prev, next *model.Lease) []event {
	switch {
	case prev == nil && next == nil:
		return nil
	case prev == nil:
		return []event{{kind: "leased", lease: next}}
	case next == nil:
		return []event{{kind: "released", lease: prev}}
	case prev.ID != next.ID:
		return []event{{kind: "released", lease: prev}, {kind: "leased", lease: next}}
	}
	var out []event
	if next.Generation > prev.Generation {
		out = append(out, event{kind: "lease_renewed", lease: next})
	}
	if !prev.StopRequested && next.StopRequested {
		out = append(out, event{kind: "stop_requested", lease: next})
	}
	return out
}

func checkpoints(prev, next Bench) []event {
	var out []event
	if p := next.Pending; p != nil && (prev.Pending == nil || prev.Pending.GenerationID != p.GenerationID) {
		out = append(out, event{kind: "checkpoint_recorded", detail: checkpoint(p)})
	}
	if c := next.Checkpoint; c != nil && (prev.Checkpoint == nil || prev.Checkpoint.GenerationID != c.GenerationID || prev.Checkpoint.Seal != c.Seal) {
		out = append(out, event{kind: "checkpoint_confirmed", detail: checkpoint(c)})
	}
	if next.LegacyCheckpoint != "" && next.LegacyCheckpoint != prev.LegacyCheckpoint {
		out = append(out, event{kind: "checkpoint_confirmed", detail: commitDetail{next.LegacyCheckpoint}})
	}
	return out
}

func checkpoint(c *model.WorkspaceCheckpoint) checkpointDetail {
	d := checkpointDetail{GenerationID: c.GenerationID, Members: make([]memberDetail, 0, len(c.Members))}
	for _, m := range c.Members {
		d.Members = append(d.Members, memberDetail{m.Name, m.Commit})
	}
	return d
}

func insert(tx *sql.Tx, key string, generation uint32, now string, e event) error {
	detail := []byte("{}")
	if e.detail != nil {
		var err error
		if detail, err = json.Marshal(e.detail); err != nil {
			return err
		}
	}
	var id, holder string
	var leaseGeneration uint64
	if e.lease != nil {
		id, leaseGeneration, holder = e.lease.ID, e.lease.Generation, e.lease.Holder
	}
	_, err := tx.Exec(`INSERT INTO bench_events(key,generation,at,kind,lease_id,lease_generation,holder,detail) VALUES(?,?,?,?,?,?,?,?)`, key, generation, now, e.kind, id, leaseGeneration, holder, string(detail))
	return err
}

// trim deletes key's oldest rows beyond MaxEventsPerBench and counts them.
func trim(tx *sql.Tx, key string) error {
	var n int64
	if err := tx.QueryRow(`SELECT count(*) FROM bench_events WHERE key=?`, key).Scan(&n); err != nil {
		return err
	}
	excess := n - MaxEventsPerBench
	if excess <= 0 {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM bench_events WHERE id IN (SELECT id FROM bench_events WHERE key=? ORDER BY id LIMIT ?)`, key, excess); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO bench_event_trims(key,dropped) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET dropped=dropped+excluded.dropped`, key, excess)
	return err
}

// RecordRefusal records that archiving key was refused for reason, cut to
// MaxReasonBytes of valid UTF-8. It folds into the bench's latest event when
// that is a refusal of the same generation for the same reason.
func RecordRefusal(tx *sql.Tx, key string, generation uint32, reason, now string) error {
	detail, err := json.Marshal(refusalDetail{boundReason(reason)})
	if err != nil {
		return err
	}
	var id int64
	var kind, last string
	var lastGeneration uint32
	err = tx.QueryRow(`SELECT id,kind,generation,detail FROM bench_events WHERE key=? ORDER BY id DESC LIMIT 1`, key).Scan(&id, &kind, &lastGeneration, &last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && kind == "archive_refused" && lastGeneration == generation && last == string(detail) {
		_, err = tx.Exec(`UPDATE bench_events SET count=count+1,last_at=? WHERE id=?`, now, id)
		return err
	}
	if _, err = tx.Exec(`INSERT INTO bench_events(key,generation,at,kind,detail,count,last_at) VALUES(?,?,?,'archive_refused',?,1,?)`, key, generation, now, string(detail), now); err != nil {
		return err
	}
	return trim(tx, key)
}

// boundReason replaces invalid UTF-8 and cuts at a rune boundary.
func boundReason(reason string) string {
	reason = strings.ToValidUTF8(reason, "�")
	if len(reason) <= MaxReasonBytes {
		return reason
	}
	cut := MaxReasonBytes
	for cut > 0 && !utf8.RuneStart(reason[cut]) {
		cut--
	}
	return reason[:cut]
}
