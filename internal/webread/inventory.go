package webread

import (
	"database/sql"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// inventory lists the workspace benches v's grants cover, by key. Its
// snapshot names the covered set, so a continuation against a changed set is
// ErrStale rather than a silent restart. Scalar benches have no immutable
// bench ID and no grant reaches them; they are not web benches.
func (r Reader) inventory(s state, v Viewer, o webproto.Observation, now time.Time, p remotepolicy.Policy) (*webproto.InventoryResult, string, error) {
	keys := make([]string, 0, len(s.records))
	for key := range s.records {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var covered []*model.Bench
	parts := []string{v.Principal, "inventory"}
	for _, key := range keys {
		if b := s.records[key]; b != nil && b.Workspace != nil && r.covers(v, b, now, p) {
			covered = append(covered, b)
			parts = append(parts, key, b.Workspace.ID)
		}
	}
	snapshot := snapshotOf(parts...)
	if err := sameSnapshot(o.Snapshot, snapshot); err != nil {
		return nil, "", err
	}
	start := 0
	if o.Cursor != "" {
		after, err := position(snapshot, o.Cursor)
		if err != nil {
			return nil, "", err
		}
		start = sort.Search(len(covered), func(i int) bool { return covered[i].Key > after })
	}
	end := min(start+limit(o), len(covered))
	result := &webproto.InventoryResult{Items: []webproto.InventoryItem{}, Complete: end == len(covered)}
	for _, b := range covered[start:end] {
		item, err := s.item(b)
		if err != nil {
			return nil, "", err
		}
		result.Items = append(result.Items, item)
	}
	if !result.Complete {
		result.NextCursor = cursorFor(snapshot, covered[end-1].Key)
	}
	return result, snapshot, nil
}

// item is a bench's inventory entry. Needs a person is judged in a later
// release; until then it is always empty.
func (s state) item(b *model.Bench) (webproto.InventoryItem, error) {
	w := b.Workspace
	item := webproto.InventoryItem{Key: b.Key, BenchID: w.ID, Kind: "workspace", Phase: w.Phase, Availability: availability(b),
		MemberNames: []string{}, Checkpoint: checkpoint(b), PendingCheckpoint: w.Pending != nil, TransferState: transferState(w),
		History: "retained", Host: Host, Storage: storage(b), NeedsPerson: &[]webproto.Need{}}
	for _, m := range w.Members {
		item.MemberNames = append(item.MemberNames, m.Name)
	}
	slices.Sort(item.MemberNames)
	if item.Availability == "held" {
		since, err := s.heldSince(b)
		if err != nil {
			return item, err
		}
		item.Holder, item.HeldSince = holder(b.Lease), &since
	}
	return item, nil
}

// present is the now operation: the bench's present state. Last write and a
// live terminal are measured in a later release: unknown and false until then.
func (r Reader) present(s state, v Viewer, o webproto.Observation, now time.Time, p remotepolicy.Policy) (*webproto.NowResult, string, error) {
	b, err := r.lookup(s, v, o.Key, o.BenchID, now, p)
	if err != nil {
		return nil, "", err
	}
	snapshot := benchSnapshot(v.Principal, o.Key, o.BenchID)
	if err = sameSnapshot(o.Snapshot, snapshot); err != nil {
		return nil, "", err
	}
	item, err := s.item(b)
	if err != nil {
		return nil, "", err
	}
	result := &webproto.NowResult{Key: item.Key, BenchID: item.BenchID, Phase: item.Phase, Availability: item.Availability,
		Holder: item.Holder, Checkpoint: item.Checkpoint, PendingCheckpoint: item.PendingCheckpoint, NeedsPerson: []webproto.Need{}}
	if item.HeldSince != nil {
		result.HeldSince = *item.HeldSince
	}
	if r.Terminal != nil {
		if at, ok := r.Terminal.LastWrite(b.Workspace.ID); ok {
			result.LastWrite = webproto.TimeObservation{Known: true, At: at}
		}
		result.TerminalLive = r.Terminal.Live(b.Workspace.ID)
	}
	if item.Checkpoint != nil {
		at, err := s.confirmedAt(b)
		if err != nil {
			return nil, "", err
		}
		result.CheckpointConfirmedAt = &at
	}
	return result, snapshot, nil
}

// host is the host's totals, only for a viewer the caller marked host-wide
// who holds a current operator-made host grant; anyone else gets the same
// ErrNotFound as an unknown bench.
func (r Reader) host(s state, v Viewer, now time.Time, p remotepolicy.Policy) (*webproto.HostResult, string, error) {
	subject := remotegrant.Bench{}
	wide := slices.ContainsFunc(v.Grants, func(g remotegrant.Grant) bool {
		scope, err := remotegrant.ParseScope(g.Scope)
		return err == nil && scope.Host && g.Covers(subject, v.Principal, remotegrant.ModeRead, now, p)
	})
	if !v.HostWide || !wide {
		return nil, "", ErrNotFound
	}
	result := &webproto.HostResult{Host: Host}
	for _, b := range s.records {
		if b == nil || gone(b) {
			continue
		}
		result.Benches++
		if b.Lease != nil {
			result.BenchesHeld++
		}
	}
	if status, err := r.Store.HostStatus(); err == nil && status.Data.Total > 0 && status.Data.Free <= status.Data.Total {
		d := status.Data
		result.Disk = webproto.Disk{Used: available(d.Total - d.Free), Available: available(d.Free), Total: available(d.Total)}
	}
	return result, snapshotOf(v.Principal, "host"), nil
}

// gone is a bench whose allocation is over: reaped or reclaimed.
func gone(b *model.Bench) bool {
	if b.Workspace == nil {
		return b.ReapedAt != ""
	}
	return b.Workspace.Phase == "reaped" || b.Workspace.Phase == "reclaimed"
}

func available(n uint64) webproto.ByteObservation {
	return webproto.ByteObservation{Available: true, Bytes: n}
}

// availability: held while leased (a reclaiming or reclaimed workspace is
// never held), unleased only when ready with no transfer or pending
// checkpoint, blocked otherwise.
func availability(b *model.Bench) string {
	w := b.Workspace
	switch {
	case w.Phase == "reclaiming" || w.Phase == "reclaimed":
		return "blocked"
	case b.Lease != nil:
		return "held"
	case w.Phase == "ready" && transferState(w) == "" && w.Pending == nil:
		return "unleased"
	}
	return "blocked"
}

func transferState(w *model.Workspace) string {
	if t := w.Transfer; t != nil && (t.Phase == "relinquishing" || t.Phase == "transferred") {
		return t.Phase
	}
	return ""
}

// storage reports the bench's quota, which is also what the host allocated
// to it, when the record has one; usage is not measured here, so it is
// unavailable rather than zero.
func storage(b *model.Bench) webproto.Storage {
	s := webproto.Storage{}
	if b.QuotaBytes > 0 {
		s.Quota, s.Allocated = available(b.QuotaBytes), available(b.QuotaBytes)
	}
	return s
}

// holder is the lease's holder as untrusted display text; its source is not
// recorded, so it is unknown. Never the token or lease ID.
func holder(l *model.Lease) *webproto.Holder {
	name := clip(l.Holder, 128)
	if name == "" {
		name = "unknown"
	}
	display := clip(l.Holder, 256)
	if display == "" {
		display = name
	}
	return &webproto.Holder{Name: name, Source: "unknown", Display: display}
}

// clip makes s valid UTF-8 of at most n runes.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// checkpoint is the confirmed checkpoint, members ordered by name. Its
// evidence ID is the manifest digest; pending work is never shown here.
func checkpoint(b *model.Bench) *webproto.Checkpoint {
	w := b.Workspace
	c := w.Checkpoint
	if c == nil || c.Seal == "" {
		return nil
	}
	members := map[string]model.WorkspaceMember{}
	for _, m := range w.Members {
		members[m.Name] = m
	}
	out := &webproto.Checkpoint{Kind: "workspace", ID: c.Digest, Generation: c.GenerationID, Seal: c.Seal, ManifestSHA256: c.Digest,
		CheckpointRepository: w.CheckpointRepository, Members: []webproto.CheckpointMember{}}
	for _, m := range c.Members {
		out.Members = append(out.Members, webproto.CheckpointMember{Name: m.Name, Branch: members[m.Name].Branch, ObjectFormat: members[m.Name].ObjectFormat, Commit: m.Commit})
	}
	slices.SortFunc(out.Members, func(a, b webproto.CheckpointMember) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// heldSince is the time of the current lease's leased event, unknown when
// the lease predates the bench's history (or has no ID).
func (s state) heldSince(b *model.Bench) (webproto.TimeObservation, error) {
	if s.db == nil || b.Lease.ID == "" {
		return webproto.TimeObservation{}, nil
	}
	var at string
	err := s.db.QueryRow(`SELECT at FROM bench_events WHERE key=? AND generation=? AND kind='leased' AND lease_id=? ORDER BY id DESC LIMIT 1`,
		b.Key, b.Workspace.Generation, b.Lease.ID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return webproto.TimeObservation{}, nil
	}
	if err != nil {
		return webproto.TimeObservation{}, err
	}
	return known(at), nil
}

// confirmedAt is the time of the checkpoint_confirmed event of the bench's
// confirmed checkpoint generation, unknown when history does not have it.
func (s state) confirmedAt(b *model.Bench) (webproto.TimeObservation, error) {
	if s.db == nil {
		return webproto.TimeObservation{}, nil
	}
	var at string
	err := s.db.QueryRow(`SELECT at FROM bench_events WHERE key=? AND generation=? AND kind='checkpoint_confirmed' AND json_valid(detail) AND json_extract(detail,'$.generation_id')=? ORDER BY id DESC LIMIT 1`,
		b.Key, b.Workspace.Generation, b.Workspace.Checkpoint.GenerationID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return webproto.TimeObservation{}, nil
	}
	if err != nil {
		return webproto.TimeObservation{}, err
	}
	return known(at), nil
}

// known is a recorded RFC 3339 time, unknown when it does not parse.
func known(at string) webproto.TimeObservation {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return webproto.TimeObservation{}
	}
	return webproto.TimeObservation{Known: true, At: t.UTC()}
}
