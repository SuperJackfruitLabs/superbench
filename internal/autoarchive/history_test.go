package autoarchive

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchhistory"
)

// blockedFixture returns a merged bench whose checkout holds unsaved work, so
// every sweep refuses to archive it.
func blockedFixture(t *testing.T, unsaved ...string) (fixture, string) {
	t.Helper()
	f := newFixture(t, "branch-merged")
	b := f.checkpoint(t, f.create(t, "task"), true)
	f.merge(t, b, false)
	for _, name := range unsaved {
		write(t, filepath.Join(b.Path, name), "unsaved")
	}
	return f, b.Key
}

func refusals(t *testing.T, f fixture, key string) []benchhistory.Event {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.store.State, "bench.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	page, err := benchhistory.List(db, key, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []benchhistory.Event
	for _, e := range page.Events {
		if e.Kind == "archive_refused" {
			out = append(out, e)
		}
	}
	return out
}

func reasonOf(t *testing.T, e benchhistory.Event) string {
	t.Helper()
	var d struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(e.Detail, &d); err != nil {
		t.Fatal(err)
	}
	return d.Reason
}

func TestBlockedArchiveRecordsRefusal(t *testing.T) {
	f, key := blockedFixture(t, "unsaved-file")
	m := &Manager{Store: f.store}
	var result Result
	for i := 0; i < 3; i++ {
		result = tick(t, m, "blocked")
	}
	got := refusals(t, f, key)
	if len(got) != 1 || got[0].Count != 3 || got[0].Generation != 0 {
		t.Fatalf("refusals = %+v", got)
	}
	if result.Error == "" || reasonOf(t, got[0]) != result.Error {
		t.Fatalf("reason %q, want %q", reasonOf(t, got[0]), result.Error)
	}
}

func TestRefusalReasonBounded(t *testing.T) {
	var names []string
	for i := 0; i < 12; i++ {
		// Two-byte runes, so byte 512 can fall inside one.
		names = append(names, strings.Repeat("é", 100)+string(rune('a'+i)))
	}
	f, key := blockedFixture(t, names...)
	m := &Manager{Store: f.store}
	result := tick(t, m, "blocked")
	if len(result.Error) <= benchhistory.MaxReasonBytes {
		t.Skipf("fixture error is only %d bytes: %q", len(result.Error), result.Error)
	}
	tick(t, m, "blocked")
	got := refusals(t, f, key)
	if len(got) != 1 || got[0].Count != 2 {
		t.Fatalf("identical bounded refusals did not fold: %+v", got)
	}
	reason := reasonOf(t, got[0])
	if len(reason) > benchhistory.MaxReasonBytes || !utf8.ValidString(reason) || !strings.HasPrefix(result.Error, reason) {
		t.Fatalf("stored reason %d bytes, valid=%v", len(reason), utf8.ValidString(reason))
	}
}

// The state schema cannot change under a sweep (reads refuse it), so the
// recording is made to fail by removing the log table.
func TestRecordFailureDoesNotHideResult(t *testing.T) {
	f, key := blockedFixture(t, "unsaved-file")
	db, err := sql.Open("sqlite", filepath.Join(f.store.State, "bench.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE bench_events"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	r, err := (&Manager{Store: f.store}).Tick(context.Background(), 100)
	if len(r.Results) != 1 || r.Results[0].Key != key || r.Results[0].Status != "blocked" {
		t.Fatalf("report = %+v", r)
	}
	if err == nil || !strings.Contains(err.Error(), "record archive refusal") {
		t.Fatalf("err = %v", err)
	}
}
