package webread

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/history"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/reap"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

var checkpointID = strings.Repeat("d", 64)

// contentBench records the ready workspace bench "card": one member "api"
// checked out at root/api, its base commit source and a confirmed
// checkpoint at commit checkpoint.
func (f *fixture) contentBench(root, source, checkpoint string) model.Bench {
	f.t.Helper()
	b := model.Bench{Key: "card", Path: root, Workspace: &model.Workspace{ID: benchID("c"), CheckpointRepository: "api", Phase: "ready",
		Members: []model.WorkspaceMember{{Name: "api", Repository: "/srv/api.git", Branch: "bench/card", Base: "main", Path: filepath.Join(root, "api"), Source: source, ObjectFormat: "sha1"}},
		Checkpoint: &model.WorkspaceCheckpoint{GenerationID: strings.Repeat("e", 32), Seal: strings.Repeat("5", 40), Digest: checkpointID,
			Members: []model.WorkspaceCommit{{Name: "api", Commit: checkpoint}}}}}
	raw, err := json.Marshal(b)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec("INSERT INTO benches(key,record) VALUES(?,?)", "card", string(raw))
	return b
}

func contentViewer() Viewer {
	v := viewer("bench:" + benchID("c"))
	v.Session = "session-1"
	return v
}

func (f *fixture) contentReader(run Runner, patterns ...string) Reader {
	r := f.reader()
	policy := remotepolicy.Policy{}
	if patterns != nil {
		policy.Web.SecretPatterns = patterns
	}
	r.Content = PayloadContent{Store: bench.Store{State: f.state}, Run: run, Policy: func() remotepolicy.Policy { return policy }}
	return r
}

// ask is a content observation of card, in its current snapshot.
func ask(op, member, path string) webproto.Observation {
	o := webproto.Observation{Operation: op, Snapshot: benchSnapshot("ana", "card", benchID("c")), Key: "card", BenchID: benchID("c"), Member: member, Path: path}
	if op == webproto.OpFile || op == webproto.OpLog {
		o.Length = 65536
	}
	if op == webproto.OpDiff {
		o.BaseCheckpoint = checkpointID
	}
	return o
}

func decoded(t *testing.T, data *string) string {
	t.Helper()
	if data == nil {
		t.Fatal("no data")
	}
	raw, err := base64.StdEncoding.DecodeString(*data)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// cannedRunner answers each command with a fixed output and records the
// stdin of every call.
type cannedRunner struct {
	reply map[string]Output
	calls []string
}

func (c *cannedRunner) Run(_ context.Context, _ Viewer, _ model.Bench, command string, in []byte, limit int) (Output, error) {
	c.calls = append(c.calls, string(in))
	out := c.reply[command]
	if len(out.Stdout) > limit {
		out.Stdout, out.Cut = out.Stdout[:limit], true
	}
	return out, nil
}

func TestHiddenMatchesEveryComponent(t *testing.T) {
	d := remotepolicy.DefaultSecretPatterns
	for name, want := range map[string]bool{".env": true, ".env.local": true, "a/b/server.pem": true, "keys/id_ed25519.pub": true,
		"id_rsa/notes.txt": true, "config/tls.key/readme": true, ".ENV": false, "env": false, "a/b/server.pem.txt": false, "src/main.go": false, "identity": false} {
		if Hidden(name, d) != want {
			t.Errorf("Hidden(%q) = %v", name, !want)
		}
	}
	if Hidden(".env", []string{}) || !Hidden("notes.txt", []string{"*.txt"}) || !Hidden("anything", []string{"[bad"}) {
		t.Fatal("explicit patterns, or a malformed pattern failing closed")
	}
}

// TestHiddenNeverServed (Review Focus): a hidden path's bytes are never
// asked for, a hidden name coming back from the payload carries no size or
// counts, and asking for it is content_unavailable.
func TestHiddenNeverServed(t *testing.T) {
	f := newFixture(t)
	f.contentBench("/srv/data/card", strings.Repeat("1", 40), strings.Repeat("2", 40))
	run := &cannedRunner{reply: map[string]Output{
		treeCommand:     {Stdout: []byte("f 4 .env\x00f 9 server.pem\x00d 4096 a\x00f 3 ok\x00l 5 id_rsa\x00f 1 bad\nname\x00#\x00")},
		diffListCommand: {Stdout: []byte("M\x00.env\x00A\x00a/b/server.pem\x00M\x00src/ok.go\x00#\x001\t2\t.env\x003\t0\ta/b/server.pem\x004\t1\tsrc/ok.go\x00")},
		fileCommand:     {Stdout: []byte("SECRET")},
		diffPathCommand: {Stdout: []byte("+SECRET")},
	}}
	r, v := f.contentReader(run), contentViewer()

	got, err := observe(t, r, v, ask(webproto.OpTree, "api", ""))
	if err != nil {
		t.Fatal(err)
	}
	size := uint64(3)
	want := []webproto.TreeEntry{{Name: ".env", Kind: "file", Hidden: true}, {Name: "a", Kind: "directory", Readable: true},
		{Name: "id_rsa", Kind: "symlink", Hidden: true}, {Name: "ok", Kind: "file", Readable: true, Size: &size}, {Name: "server.pem", Kind: "file", Hidden: true}}
	if tree := got.(*webproto.TreeResult); !reflect.DeepEqual(tree.Entries, want) || !tree.Complete {
		t.Fatalf("tree %+v", tree.Entries)
	}
	got, err = observe(t, r, v, ask(webproto.OpDiff, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	files := *got.(*webproto.DiffResult).Files
	if len(files) != 3 || !files[0].Hidden || files[0].Additions != nil || !files[1].Hidden || files[1].Deletions != nil || files[1].Status != "added" ||
		files[2].Hidden || *files[2].Additions != 4 || *files[2].Deletions != 1 || files[2].Repository != "api" {
		t.Fatalf("changes %+v", files)
	}

	calls := len(run.calls)
	for _, o := range []webproto.Observation{ask(webproto.OpFile, "api", ".env"), ask(webproto.OpFile, "api", "a/b/server.pem"),
		ask(webproto.OpFile, "api", "id_rsa/notes"), ask(webproto.OpDiff, "api", ".env"), ask(webproto.OpDiff, "api", "a/b/server.pem"),
		ask(webproto.OpTree, "api", "keys/id_rsa")} {
		if got, err := r.Observe(context.Background(), v, o); !errors.Is(err, ErrContentUnavailable) || Code(err) != webproto.CodeContentUnavailable {
			t.Fatalf("%s %q: %v %+v", o.Operation, o.Path, err, got)
		}
	}
	if len(run.calls) != calls {
		t.Fatal("a hidden path reached the payload:", run.calls[calls:])
	}
	// The host's own patterns decide: with none, .env is ordinary.
	got, err = observe(t, f.contentReader(run, []string{}...), v, ask(webproto.OpFile, "api", ".env"))
	if err != nil || decoded(t, &got.(*webproto.FileResult).DataBase64) != "SECRET" {
		t.Fatal("no patterns", err)
	}
}

// fakeScopes records the web scopes opened and closed.
type fakeScopes struct {
	mu      sync.Mutex
	opened  []remotestate.Admission
	session []string
	closed  []string
	refuse  error
}

func (s *fakeScopes) OpenWebWatch(a remotestate.Admission, session string) (remotestate.Admission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != nil {
		return remotestate.Admission{}, s.refuse
	}
	a.Execution.ID = strings.Repeat(string(rune('a'+len(s.opened))), 32)
	a.Execution.Kind = remotestate.KindWatch
	s.opened, s.session = append(s.opened, a), append(s.session, session)
	return a, nil
}

func (s *fakeScopes) CloseWatch(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = append(s.closed, id)
	return nil
}

// fakeLauncher runs no process: its "command" takes stdin and writes reply.
type fakeLauncher struct {
	mu         sync.Mutex
	fail       int
	reply      []byte
	code       int
	stdin      []string
	scopes     []string
	terminated int
}

type fakeProcess struct {
	l    *fakeLauncher
	done chan struct{}
	code int
}

func (p *fakeProcess) Wait() (int, string, error) { <-p.done; return p.code, "", nil }
func (p *fakeProcess) Terminate() {
	p.l.mu.Lock()
	p.l.terminated++
	p.l.mu.Unlock()
}

func (l *fakeLauncher) Start(_ context.Context, a remotestate.Admission, spec remotessh.SessionSpec, fds []*os.File) (remotessh.Process, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail > 0 || spec.Mode != "exec" || len(fds) != 3 {
		l.fail--
		closeFiles(fds)
		return nil, errors.New("refused")
	}
	l.scopes = append(l.scopes, a.Execution.ID)
	p := &fakeProcess{l: l, done: make(chan struct{}), code: l.code}
	go func() {
		in, _ := io.ReadAll(fds[0])
		l.mu.Lock()
		l.stdin = append(l.stdin, string(in))
		l.mu.Unlock()
		_, _ = fds[1].Write(l.reply)
		closeFiles(fds)
		close(p.done)
	}()
	return p, nil
}

func TestScopeRunnerOpensOneScopePerSessionAndBench(t *testing.T) {
	f := newFixture(t)
	b := f.contentBench("/srv/data/card", strings.Repeat("1", 40), strings.Repeat("2", 40))
	scopes, launcher := &fakeScopes{}, &fakeLauncher{reply: []byte("out")}
	s := &ScopeRunner{Scopes: scopes, Launcher: launcher, Now: func() time.Time { return f.now }}
	v := contentViewer()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		out, err := s.Run(ctx, v, b, fileCommand, stdin("api", "-rf"), 16)
		if err != nil || string(out.Stdout) != "out" || out.Cut || out.Code != 0 {
			t.Fatal(out, err)
		}
	}
	want := remotestate.Admission{Key: "card", BenchID: b.Workspace.ID, LayoutID: b.Workspace.ID, Root: "/srv/data/card", Access: "read",
		Claims: remoteca.Claims{BenchID: b.Workspace.ID, Mode: "read", GrantID: v.Grants[0].ID, Principal: "ana"}}
	if len(scopes.opened) != 1 || scopes.session[0] != "session-1" || scopes.opened[0].Execution.ID == "" {
		t.Fatal("scopes", scopes.opened)
	}
	got := scopes.opened[0]
	got.Execution = want.Execution
	if !reflect.DeepEqual(got, want) || !slices.Equal(launcher.stdin, []string{"api\x00-rf\x00", "api\x00-rf\x00"}) {
		t.Fatalf("admission %+v, stdin %q", got, launcher.stdin)
	}
	// A launch refused (its scope fenced meanwhile) closes that scope and
	// opens a new one, once.
	launcher.fail = 1
	if _, err := s.Run(ctx, v, b, fileCommand, nil, 16); err != nil || len(scopes.opened) != 2 || !slices.Equal(scopes.closed, []string{scopes.opened[0].Execution.ID}) {
		t.Fatal("reopen", err, scopes.closed)
	}
	launcher.fail = 2
	if _, err := s.Run(ctx, v, b, fileCommand, nil, 16); err == nil || len(scopes.opened) != 3 {
		t.Fatal("a second refusal", err)
	}
	// Another session gets its own scope; End closes only that session's.
	other := contentViewer()
	other.Session = "session-2"
	if _, err := s.Run(ctx, other, b, fileCommand, nil, 16); err != nil || scopes.session[len(scopes.session)-1] != "session-2" {
		t.Fatal("second session", err)
	}
	closed := len(scopes.closed)
	if err := s.End("session-2"); err != nil || len(scopes.closed) != closed+1 || scopes.closed[closed] != scopes.opened[len(scopes.opened)-1].Execution.ID {
		t.Fatal("end", err, scopes.closed)
	}
	// Refusals that open nothing.
	opened := len(scopes.opened)
	if _, err := s.Run(ctx, v, b, "cat /etc/passwd", nil, 16); err == nil {
		t.Fatal("a command that is not one of the fixed ones ran")
	}
	if _, err := s.Run(ctx, viewer("bench:"+b.Workspace.ID), b, fileCommand, nil, 16); !errors.Is(err, ErrContentUnavailable) {
		t.Fatal("no session", err)
	}
	if _, err := s.Run(ctx, Viewer{Principal: "ana", Session: "session-3"}, b, fileCommand, nil, 16); !errors.Is(err, ErrNotFound) {
		t.Fatal("no covering grant", err)
	}
	scopes.refuse = remotestate.ErrRevoked
	if _, err := s.Run(ctx, Viewer{Principal: "ana", Session: "session-4", Grants: v.Grants}, b, fileCommand, nil, 16); !errors.Is(err, ErrContentUnavailable) {
		t.Fatal("revoked at open", err)
	}
	if len(scopes.opened) != opened {
		t.Fatal("a refusal opened a scope")
	}
}

// TestDiffLimits (launcher half): output of exactly the limit is whole;
// one byte more is cut to the limit and the command stopped. The real
// commands' limits are in the Linux tests.
func TestDiffLimits(t *testing.T) {
	f := newFixture(t)
	b := f.contentBench("/srv/data/card", strings.Repeat("1", 40), strings.Repeat("2", 40))
	for _, extra := range []int{0, 1} {
		launcher := &fakeLauncher{reply: bytes.Repeat([]byte("+"), maxDiff+extra)}
		s := &ScopeRunner{Scopes: &fakeScopes{}, Launcher: launcher, Now: func() time.Time { return f.now }}
		out, err := s.Run(context.Background(), contentViewer(), b, diffPathCommand, nil, maxDiff)
		if err != nil || len(out.Stdout) != maxDiff || out.Cut != (extra == 1) || launcher.terminated != extra {
			t.Fatalf("+%d: %v cut %v len %d terminated %d", extra, err, out.Cut, len(out.Stdout), launcher.terminated)
		}
		// Served through the reader: 2 MiB in 64 KiB pages, the cut said
		// only on the last.
		r := f.contentReader(&cannedRunner{reply: map[string]Output{diffPathCommand: {Stdout: launcher.reply}}})
		o, total := ask(webproto.OpDiff, "api", "big.txt"), 0
		for page := 0; ; page++ {
			got, err := observe(t, r, contentViewer(), o)
			if err != nil {
				t.Fatal(err)
			}
			d := got.(*webproto.DiffResult)
			total += len(decoded(t, d.DataBase64))
			if d.Truncated != (d.Complete && extra == 1) {
				t.Fatalf("+%d page %d truncated %v complete %v", extra, page, d.Truncated, d.Complete)
			}
			if d.Complete {
				break
			}
			o.Cursor = d.NextCursor
		}
		if total != maxDiff {
			t.Fatalf("+%d served %d bytes", extra, total)
		}
	}
}

// sealedRun records a sealed run of card with a log of size bytes, the last
// of which are "end".
func (f *fixture) sealedRun(id string, size int, truncated bool) []byte {
	f.t.Helper()
	raw := append(bytes.Repeat([]byte("x"), size-3), "end"...)
	path := filepath.Join(f.state, "run-"+id+".log")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		f.t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		f.t.Fatal(err)
	}
	exit := 0
	r := history.Record{ID: id, Key: "card", Holder: "worker", StartedAt: t0.Add(time.Minute), SealedAt: t0.Add(2 * time.Minute), ExitCode: &exit, Truncated: truncated, Size: int64(size),
		File: &reap.Entry{Path: "run-" + id + ".log", Mode: uint32(info.Mode()), Inode: uint64(info.Sys().(*syscall.Stat_t).Ino), SHA256: strings.Repeat("a", 64)}}
	f.tx(func(tx *sql.Tx) error { return history.Start(tx, r) })
	return raw
}

func TestLogTailOneMiB(t *testing.T) {
	f := newFixture(t)
	f.contentBench("/srv/data/card", strings.Repeat("1", 40), strings.Repeat("2", 40))
	f.event("card", "created", t0, "", "", "")
	big, small, other := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	raw := f.sealedRun(big, maxLogTail+10, false)
	f.sealedRun(small, 100, false)
	r, v := f.contentReader(nil), contentViewer()
	o := ask(webproto.OpLog, "", "")
	o.RunID = big
	got, err := observe(t, r, v, o)
	if err != nil {
		t.Fatal(err)
	}
	l := got.(*webproto.LogResult)
	if l.Capture != "sealed" || l.Outcome != "known" || l.ObservedBytes != maxLogTail || l.CaptureComplete || l.Complete || decoded(t, l.DataBase64) != string(raw[10:10+65536]) {
		t.Fatalf("first chunk %+v", l)
	}
	o.Offset = maxLogTail - 65536
	if got, err = observe(t, r, v, o); err != nil || !got.(*webproto.LogResult).Complete || !strings.HasSuffix(decoded(t, got.(*webproto.LogResult).DataBase64), "end") {
		t.Fatal("last chunk", err)
	}
	o.Offset = maxLogTail + 1
	if _, err = r.Observe(context.Background(), v, o); !errors.Is(err, ErrInvalid) {
		t.Fatal("past the tail", err)
	}
	o.RunID, o.Offset = small, 0
	if got, err = observe(t, r, v, o); err != nil || !got.(*webproto.LogResult).CaptureComplete || got.(*webproto.LogResult).ObservedBytes != 100 {
		t.Fatal("small log", err, got)
	}
	// A run of no timeline of this bench is not served; a run still going
	// with no log yet is absent.
	o.RunID = other
	if _, err = r.Observe(context.Background(), v, o); !errors.Is(err, ErrContentUnavailable) {
		t.Fatal("unknown run", err)
	}
	f.run("card", other, t0.Add(3*time.Minute), nil)
	if got, err = observe(t, r, v, o); err != nil || got.(*webproto.LogResult).Capture != "absent" || got.(*webproto.LogResult).DataBase64 != nil {
		t.Fatal("running run without a log", err, got)
	}
	// A sealed log replaced on disk is stale.
	replacement := filepath.Join(f.state, "replacement")
	if err = os.WriteFile(replacement, bytes.Repeat([]byte("y"), 100), 0600); err == nil {
		err = os.Rename(replacement, filepath.Join(f.state, "run-"+small+".log"))
	}
	if err != nil {
		t.Fatal(err)
	}
	o.RunID = small
	if _, err = r.Observe(context.Background(), v, o); !errors.Is(err, ErrStale) {
		t.Fatal("replaced log", err)
	}
}

// The 2 000-file cut counts git's records, so names left out cannot hide it,
// and output cut at the listing bound keeps its whole records and says more.
func TestChangesCutCountsRecords(t *testing.T) {
	var raw []byte
	raw = append(raw, "M\x00a\nb\x00"...)
	for i := 1; i <= maxFiles; i++ {
		raw = append(raw, fmt.Sprintf("M\x00f%04d\x00", i)...)
	}
	raw = append(raw, "#\x00"...)
	files, consumed, more, err := changedFiles(raw, false, "api", nil, maxFiles)
	if err != nil || consumed != maxFiles || !more || len(files) != maxFiles-1 || files[0].Path != "f0001" {
		t.Fatal("dropped name hid the cut", err, consumed, more, len(files))
	}
	files, consumed, more, err = changedFiles([]byte("M\x00a\x00A\x00b\x00M\x00par"), true, "api", nil, maxFiles)
	if err != nil || consumed != 2 || !more || len(files) != 2 || files[1].Status != "added" || files[1].Additions != nil {
		t.Fatal("cut listing", err, consumed, more, files)
	}
	// Cut inside the numstat section: the list is whole, its counts are not.
	files, consumed, more, err = changedFiles([]byte("M\x00a\x00M\x00b\x00#\x001\t1\ta\x001\t"), true, "api", nil, maxFiles)
	if err != nil || consumed != 2 || !more || len(files) != 2 || files[0].Additions == nil || files[1].Additions != nil {
		t.Fatal("cut in numstat", err, consumed, more, files)
	}
	if _, _, _, err = changedFiles([]byte("M\x00a\x00"), false, "api", nil, maxFiles); err == nil {
		t.Fatal("whole output without its separator")
	}
	// Through the reader: a dropped name before the cut still says truncated.
	f := newFixture(t)
	f.contentBench("/srv/data/card", strings.Repeat("1", 40), strings.Repeat("2", 40))
	r := f.contentReader(&cannedRunner{reply: map[string]Output{diffListCommand: {Stdout: raw}}})
	got, err := observe(t, r, contentViewer(), ask(webproto.OpDiff, "", ""))
	if err != nil || !got.(*webproto.DiffResult).Truncated {
		t.Fatal("truncated lost", err)
	}
}

// A cached scope is reused only while its grant still covers the bench:
// with its grant gone it is closed and a new one opened under another
// covering grant; with none left, not_found and the old one closed.
func TestScopeRunnerRechecksTheScopesGrant(t *testing.T) {
	f := newFixture(t)
	b := f.contentBench("/srv/data/card", strings.Repeat("1", 40), strings.Repeat("2", 40))
	scopes := &fakeScopes{}
	s := &ScopeRunner{Scopes: scopes, Launcher: &fakeLauncher{reply: []byte("out")}, Now: func() time.Time { return f.now }}
	v := contentViewer()
	v.Grants = append(v.Grants, grant("ana", "label:team=x"))
	b.Workspace.Labels, b.Workspace.LabelsBy = map[string]string{"team": "x"}, 1000
	ctx := context.Background()
	run := func(v Viewer) error { _, err := s.Run(ctx, v, b, fileCommand, nil, 16); return err }
	if err := run(v); err != nil || len(scopes.opened) != 1 || scopes.opened[0].Claims.GrantID != v.Grants[0].ID {
		t.Fatal("first read", err, scopes.opened)
	}
	if err := run(v); err != nil || len(scopes.opened) != 1 || len(scopes.closed) != 0 {
		t.Fatal("reuse while the grant covers", err)
	}
	first := scopes.opened[0].Execution.ID
	v.Grants = v.Grants[1:]
	if err := run(v); err != nil || len(scopes.opened) != 2 || !slices.Equal(scopes.closed, []string{first}) || scopes.opened[1].Claims.GrantID != v.Grants[0].ID {
		t.Fatal("grant removed, another covers", err, scopes.closed, scopes.opened)
	}
	second := scopes.opened[1].Execution.ID
	v.Grants = nil
	if err := run(v); !errors.Is(err, ErrNotFound) || len(scopes.opened) != 2 || !slices.Equal(scopes.closed, []string{first, second}) {
		t.Fatal("no grant left", err, scopes.closed)
	}
}
