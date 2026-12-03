package webread

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchhistory"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/history"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// Source ranks order items of equal time: history, then runs, then setup.
const (
	rankHistory = iota
	rankRun
	rankSetup
)

// entry is a timeline item with its place in the order: newest first, then
// rank, then id descending.
type entry struct {
	item webproto.TimelineItem
	rank int
	id   string
}

// before reports whether a comes before b in the timeline.
func (a entry) before(b entry) bool {
	if !a.item.At.Equal(b.item.At) {
		return a.item.At.After(b.item.At)
	}
	if a.rank != b.rank {
		return a.rank < b.rank
	}
	if a.rank == rankHistory {
		return a.item.ID > b.item.ID
	}
	return a.id > b.id
}

// position is the cursor position of e: time, rank and id.
func (e entry) position() string {
	return fmt.Sprintf("%d_%d_%s", e.item.At.UnixNano(), e.rank, e.id)
}

func parsePosition(pos string) (entry, error) {
	parts := strings.SplitN(pos, "_", 3)
	if len(parts) != 3 {
		return entry{}, ErrInvalid
	}
	nanos, err1 := strconv.ParseInt(parts[0], 10, 64)
	rank, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || rank < rankHistory || rank > rankSetup {
		return entry{}, ErrInvalid
	}
	e := entry{item: webproto.TimelineItem{At: time.Unix(0, nanos).UTC()}, rank: rank, id: parts[2]}
	if rank == rankHistory {
		id, err := strconv.ParseUint(parts[2], 10, 64)
		if err != nil {
			return entry{}, ErrInvalid
		}
		e.item.ID = id
	}
	return e, nil
}

// timeline is the bench's recorded history merged with its saved runs and
// setup receipts, newest first, in pages. The first page is fresh; a
// continuation names the bench's snapshot and a cursor made for it.
func (r Reader) timeline(s state, v Viewer, o webproto.Observation, now time.Time, p remotepolicy.Policy) (*webproto.TimelineResult, string, error) {
	b, err := r.lookup(s, v, o.Key, o.BenchID, now, p)
	if err != nil {
		return nil, "", err
	}
	snapshot := benchSnapshot(v.Principal, o.Key, o.BenchID)
	if err = sameSnapshot(o.Snapshot, snapshot); err != nil {
		return nil, "", err
	}
	var after *entry
	if o.Cursor != "" {
		pos, err := position(snapshot, o.Cursor)
		if err != nil {
			return nil, "", err
		}
		e, err := parsePosition(pos)
		if err != nil {
			return nil, "", err
		}
		after = &e
	}
	result := &webproto.TimelineResult{Key: o.Key, BenchID: o.BenchID, Coverage: "retained", Items: []webproto.TimelineItem{}, Complete: true}
	if s.db == nil {
		return result, snapshot, nil
	}
	entries, dropped, err := s.entries(b)
	if err != nil {
		return nil, "", err
	}
	result.Dropped = dropped
	start := 0
	if after != nil {
		start = len(entries)
		for i, e := range entries {
			if after.before(e) {
				start = i
				break
			}
		}
	}
	end := min(start+limit(o), len(entries))
	for _, e := range entries[start:end] {
		result.Items = append(result.Items, e.item)
	}
	if end < len(entries) {
		result.Complete, result.NextCursor = false, cursorFor(snapshot, entries[end-1].position())
	}
	return result, snapshot, nil
}

// entries reads every history row of the bench's generation, its runs since
// it was created and its members' setup receipts, in timeline order.
func (s state) entries(b *model.Bench) ([]entry, uint64, error) {
	w := b.Workspace
	var out []entry
	var dropped int64
	// born is the oldest retained event of this generation: runs before it
	// may belong to an earlier bench of the key, so they are not shown, and
	// with no retained event no run is.
	var born *time.Time
	for before := int64(0); ; {
		page, err := benchhistory.List(s.db, b.Key, before, 1000)
		if err != nil {
			return nil, 0, err
		}
		dropped = page.Dropped
		for _, e := range page.Events {
			if e.Generation != w.Generation {
				continue
			}
			if at := known(e.At); at.Known {
				born = &at.At
			}
			item, ok := historyItem(e)
			if !ok {
				continue
			}
			out = append(out, entry{item: item, rank: rankHistory, id: strconv.FormatInt(e.ID, 10)})
		}
		if page.Next == 0 {
			break
		}
		before = page.Next
	}
	runs, err := history.List(s.db, b.Key, history.MaxRecords)
	if err != nil {
		return nil, 0, err
	}
	for _, run := range runs {
		if item, ok := runItem(run); ok && born != nil && !item.At.Before(*born) {
			out = append(out, entry{item: item, rank: rankRun, id: run.ID})
		}
	}
	setups, err := s.setups(w.ID)
	if err != nil {
		return nil, 0, err
	}
	out = append(out, setups...)
	slices.SortStableFunc(out, func(a, b entry) int {
		switch {
		case a.before(b):
			return -1
		case b.before(a):
			return 1
		}
		return 0
	})
	return out, uint64(max(dropped, 0)), nil
}

// setups are the bench members' setup receipts. A receipt is written only
// when setup succeeded, so its outcome is known and its exit code 0.
func (s state) setups(id string) ([]entry, error) {
	prefix := "workspace:" + id + ":"
	// Every receipt key with the prefix sorts in [prefix, prefix with its
	// final ':' raised to ';').
	end := prefix[:len(prefix)-1] + ";"
	rows, err := s.db.Query(`SELECT bench,run_id,completed FROM setup_receipts WHERE bench>=? AND bench<?`, prefix, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var receipt, runID, completed string
		if err = rows.Scan(&receipt, &runID, &completed); err != nil {
			return nil, err
		}
		at := known(completed)
		if !at.Known {
			continue
		}
		zero := int32(0)
		item := webproto.TimelineItem{Source: "setup", At: at.At, Outcome: "known", ExitCode: &zero}
		if history.ID.MatchString(runID) {
			item.RunID = runID
		}
		out = append(out, entry{item: item, rank: rankSetup, id: strings.TrimPrefix(receipt, prefix)})
	}
	return out, rows.Err()
}

// runItem is a saved run. Its outcome is known only with an exit code that
// is not a signal's (negative) and no interruption.
func runItem(r history.Record) (webproto.TimelineItem, bool) {
	at := r.StartedAt
	if at.IsZero() {
		at = r.ObservedAt
	}
	if at.IsZero() {
		return webproto.TimelineItem{}, false
	}
	item := webproto.TimelineItem{Source: "run", At: at.UTC(), RunID: r.ID, Outcome: "unknown"}
	if !r.SealedAt.IsZero() && !r.SealedAt.Before(at) {
		finished := r.SealedAt.UTC()
		item.FinishedAt = &finished
	}
	if r.ExitCode != nil && *r.ExitCode >= 0 && *r.ExitCode <= 255 && r.Interruption == nil {
		code := int32(*r.ExitCode)
		item.Outcome, item.ExitCode = "known", &code
	}
	return item, true
}

var phases = map[string]bool{"materializing": true, "initializing": true, "prepared": true, "ready": true, "archived": true,
	"reaping": true, "reaped": true, "reclaiming": true, "reclaimed": true}

var commit = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)
var memberName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// historyItem projects one event: no lease ID, and a closed detail per kind
// (no workspace or generation IDs, no raw refusal text).
func historyItem(e benchhistory.Event) (webproto.TimelineItem, bool) {
	at := known(e.At)
	if !at.Known || e.ID < 1 {
		return webproto.TimelineItem{}, false
	}
	item := webproto.TimelineItem{Source: "history", At: at.At, ID: uint64(e.ID), Kind: e.Kind, Generation: e.Generation, Holder: clip(e.Holder, 256)}
	if e.LeaseGeneration > 0 {
		g := e.LeaseGeneration
		item.LeaseGeneration = &g
	}
	var d struct {
		Reason, From, To, Commit string
		Members                  []struct{ Name, Commit string }
	}
	_ = json.Unmarshal(e.Detail, &d)
	switch e.Kind {
	case "archive_refused":
		item.Detail = &webproto.HistoryDetail{Reason: refusalCode(d.Reason)}
		count := uint64(max(e.Count, 1))
		item.Count = &count
		if last := known(e.LastAt); last.Known && !last.At.Before(item.At) {
			item.LastAt = &last.At
		} else {
			item.LastAt = &item.At
		}
	case "phase_changed":
		// The contract's phases only; a row naming another is left out
		// rather than refusing the whole page.
		if !phases[d.From] || !phases[d.To] {
			return webproto.TimelineItem{}, false
		}
		item.Detail = &webproto.HistoryDetail{From: d.From, To: d.To}
	case "recovered":
		if commit.MatchString(d.Commit) {
			item.Detail = &webproto.HistoryDetail{Commit: d.Commit}
		}
	case "checkpoint_recorded", "checkpoint_confirmed":
		if d.Members != nil {
			members := []webproto.MemberCommit{}
			for _, m := range d.Members {
				if memberName.MatchString(m.Name) && commit.MatchString(m.Commit) {
					members = append(members, webproto.MemberCommit{Name: m.Name, Commit: m.Commit})
				}
			}
			item.Detail = &webproto.HistoryDetail{Members: members}
		} else if e.Kind == "checkpoint_confirmed" && commit.MatchString(d.Commit) {
			item.Detail = &webproto.HistoryDetail{Commit: d.Commit}
		}
	}
	return item, true
}

// refusalCode maps an archive refusal's raw reason to the contract's closed
// codes, best effort; anything it does not recognise is "other". The raw
// text (paths, Git output, URLs) never leaves this package.
func refusalCode(reason string) string {
	r := strings.ToLower(reason)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(r, w) })
	}
	switch {
	case has("unmerged", "not merged"):
		return "unmerged"
	case has("mirror", "fetch", "remote"):
		return "mirror_unavailable"
	case has("checkpoint"):
		return "checkpoint_unconfirmed"
	case has("permission denied", "no such file", "unreadable", "worktree", "checkout"):
		return "workspace_unreadable"
	}
	return "other"
}
