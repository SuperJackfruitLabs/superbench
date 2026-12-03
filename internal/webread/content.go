package webread

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/history"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// Content limits (the plan's): a text file is served up to 1 MiB, a file's
// diff up to 2 MiB, a changes list up to 2 000 files, a run log's last 1 MiB;
// one reply chunk is at most 64 KiB.
const (
	maxFile    = 1 << 20
	maxDiff    = 2 << 20
	maxFiles   = 2000
	maxLogTail = 1 << 20
	maxChunk   = 64 << 10
	// maxListing bounds a tree or one member's changes list as read back.
	maxListing = 8 << 20
)

// PayloadContent serves tree, file and diff through Run (the payload user in
// the viewer's read-only web scope) and log from benchd's own run logs under
// Store.State. Every path is a canonical contract path, checked against the
// secret patterns before it is sent, and every name read back is checked
// again: a hidden path's bytes, size and counts never leave.
type PayloadContent struct {
	Store  bench.Store
	Run    Runner
	Policy func() remotepolicy.Policy
}

func (c PayloadContent) patterns() []string {
	if c.Policy == nil {
		return remotepolicy.DefaultSecretPatterns
	}
	return c.Policy().Web.Patterns()
}

// member is the named registered member whose checkout is its name's
// directory in the bench root. A workspace read names one.
func member(b model.Bench, name string) (model.WorkspaceMember, error) {
	if name == "" || b.Workspace == nil {
		return model.WorkspaceMember{}, ErrInvalid
	}
	for _, m := range b.Workspace.Members {
		if m.Name == name && memberName.MatchString(m.Name) && b.Path != "" && m.Path == filepath.Join(b.Path, m.Name) {
			return m, nil
		}
	}
	return model.WorkspaceMember{}, ErrContentUnavailable
}

// path checks a requested path: canonical (the parser's rule, again here)
// and not hidden. Hidden is content_unavailable, exactly as a missing file.
func (c PayloadContent) path(p string, root bool) error {
	if !webproto.CanonicalPath(p, root) {
		return ErrInvalid
	}
	if p != "" && Hidden(p, c.patterns()) {
		return ErrContentUnavailable
	}
	return nil
}

// run runs one fixed command and maps its refusals: 3 to 6 are
// content_unavailable, anything else unavailable.
func (c PayloadContent) run(ctx context.Context, v Viewer, b model.Bench, command string, limit int, in ...string) (Output, error) {
	if c.Run == nil {
		return Output{}, ErrContentUnavailable
	}
	out, err := c.Run.Run(ctx, v, b, command, stdin(in...), limit)
	switch {
	case err != nil:
		return Output{}, err
	case out.Cut:
		return out, nil
	case out.Code >= 3 && out.Code <= 6:
		return Output{}, ErrContentUnavailable
	case out.Code != 0:
		return Output{}, fmt.Errorf("webread: payload command exit %d", out.Code)
	}
	return out, nil
}

// Tree lists one directory of a member.
func (c PayloadContent) Tree(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.TreeResult, error) {
	m, err := member(b, o.Member)
	if err != nil {
		return nil, err
	}
	if err = c.path(o.Path, true); err != nil {
		return nil, err
	}
	out, err := c.run(ctx, v, b, treeCommand, maxListing, m.Name, o.Path)
	if err != nil {
		return nil, err
	}
	if out.Cut {
		return nil, ErrContentUnavailable
	}
	entries, err := treeEntries(out.Stdout, o.Path, c.patterns())
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%q %s %v %v %v %s\x00", e.Name, e.Kind, e.Readable, e.Hidden, e.Ignored, count(e.Size))
	}
	start, end, next, err := page(o.Snapshot, o.Cursor, len(entries), limit(o), h.Sum(nil))
	if err != nil {
		return nil, err
	}
	return &webproto.TreeResult{Key: b.Key, BenchID: b.Workspace.ID, Member: o.Member, Path: o.Path, Entries: entries[start:end],
		NextCursor: next, Complete: next == ""}, nil
}

// treeEntries reads treeCommand's output: entries by name, a name that
// cannot be named on the wire (or .git) left out, hidden ones without size
// and unreadable, ignored directories collapsed, symlinks and special files
// unreadable.
func treeEntries(raw []byte, dir string, patterns []string) ([]webproto.TreeEntry, error) {
	all := fields(raw)
	sep := slices.Index(all, "#")
	if sep < 0 {
		return nil, errors.New("webread: tree output without its separator")
	}
	prefix := dir
	if prefix != "" {
		prefix += "/"
	}
	ignored := map[string]bool{}
	for _, p := range all[sep+1:] {
		if name, ok := strings.CutPrefix(strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/"), prefix); ok {
			ignored[name] = true
		}
	}
	kinds := map[byte]string{'f': "file", 'd': "directory", 'l': "symlink"}
	entries := []webproto.TreeEntry{}
	for _, record := range all[:sep] {
		kind, rest, ok := strings.Cut(record, " ")
		size, name, ok2 := strings.Cut(rest, " ")
		n, err := strconv.ParseUint(size, 10, 63)
		if !ok || !ok2 || len(kind) != 1 || err != nil {
			return nil, errors.New("webread: malformed tree entry")
		}
		if !nameable(name, true) || strings.EqualFold(name, ".git") {
			continue
		}
		e := webproto.TreeEntry{Name: name, Kind: kinds[kind[0]]}
		if e.Kind == "" {
			e.Kind = "unavailable"
		}
		e.Hidden = Hidden(name, patterns)
		e.Ignored = e.Kind == "directory" && ignored[name]
		e.Readable = (e.Kind == "file" || e.Kind == "directory") && !e.Hidden && !e.Ignored
		if e.Kind == "file" && !e.Hidden {
			e.Size = &n
		}
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b webproto.TreeEntry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// File serves a range of one regular file of at most 1 MiB; a larger one is
// content_unavailable, as are a symlink on the path and a hidden path.
func (c PayloadContent) File(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.FileResult, error) {
	m, err := member(b, o.Member)
	if err != nil {
		return nil, err
	}
	if err = c.path(o.Path, false); err != nil {
		return nil, err
	}
	out, err := c.run(ctx, v, b, fileCommand, maxFile, m.Name, o.Path)
	if err != nil {
		return nil, err
	}
	if out.Cut {
		return nil, ErrContentUnavailable
	}
	data, start, end, err := chunk(out.Stdout, o.Offset, o.Length)
	if err != nil {
		return nil, err
	}
	return &webproto.FileResult{Key: b.Key, BenchID: b.Workspace.ID, Member: o.Member, Path: o.Path, Offset: start, DataBase64: data,
		ContentSHA256: digest(out.Stdout[start:end]), TotalBytes: uint64(len(out.Stdout)), Complete: end == uint64(len(out.Stdout))}, nil
}

// chunk is raw[offset:offset+length] (length 0 is one whole chunk), base64.
func chunk(raw []byte, offset uint64, length int) (string, uint64, uint64, error) {
	if length <= 0 || length > maxChunk {
		length = maxChunk
	}
	if offset > uint64(len(raw)) {
		return "", 0, 0, ErrInvalid
	}
	end := min(offset+uint64(length), uint64(len(raw)))
	return base64.StdEncoding.EncodeToString(raw[offset:end]), offset, end, nil
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// page cuts n items into pages of size from cursor, whose position is
// "<index>-<listing digest>": a listing that changed under the cursor is
// stale.
func page(snapshot, cursor string, n, size int, sum []byte) (start, end int, next string, err error) {
	tag := hex.EncodeToString(sum[:8])
	if cursor != "" {
		pos, err := position(snapshot, cursor)
		if err != nil {
			return 0, 0, "", err
		}
		index, listing, ok := strings.Cut(pos, "-")
		if start, err = strconv.Atoi(index); !ok || err != nil || start < 0 || start > n {
			return 0, 0, "", ErrInvalid
		}
		if listing != tag {
			return 0, 0, "", ErrStale
		}
	}
	end = min(start+size, n)
	if end < n {
		next = cursorFor(snapshot, strconv.Itoa(end)+"-"+tag)
	}
	return start, end, next, nil
}

// compared is what one member's diff compares: base, and head ("" for the
// working tree), both commits from the bench record, never from the request.
func compared(b model.Bench, m model.WorkspaceMember, compare string) (base, head string, err error) {
	var checkpoint string
	if cp := b.Workspace.Checkpoint; cp != nil {
		for _, c := range cp.Members {
			if c.Name == m.Name {
				checkpoint = c.Commit
			}
		}
	}
	switch compare {
	case webproto.CompareWorktreeBase:
		base = m.Source
	case webproto.CompareCheckpointBase:
		base, head = m.Source, checkpoint
	default:
		base = checkpoint
	}
	if !commit.MatchString(base) || head != "" && !commit.MatchString(head) || compare == webproto.CompareCheckpointBase && head == "" {
		return "", "", ErrContentUnavailable
	}
	return base, head, nil
}

// Diff is the changes list (no path) or one file's diff bytes (path).
func (c PayloadContent) Diff(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.DiffResult, error) {
	compare := o.Compare
	if compare == "" {
		compare = webproto.CompareWorktreeCheckpoint
	}
	if (compare == webproto.CompareWorktreeBase) != (o.BaseCheckpoint == "") {
		return nil, ErrInvalid
	}
	if compare != webproto.CompareWorktreeBase {
		cp := b.Workspace.Checkpoint
		if cp == nil || cp.Seal == "" {
			return nil, ErrContentUnavailable
		}
		if cp.Digest != o.BaseCheckpoint {
			return nil, ErrStale
		}
	}
	result := &webproto.DiffResult{Key: b.Key, BenchID: b.Workspace.ID, Member: o.Member, BaseCheckpoint: o.BaseCheckpoint, Compare: compare, Path: o.Path}
	if o.Path == "" {
		return c.changes(ctx, v, b, o, compare, result)
	}
	m, err := member(b, o.Member)
	if err != nil {
		return nil, err
	}
	if err = c.path(o.Path, false); err != nil {
		return nil, err
	}
	base, head, err := compared(b, m, compare)
	if err != nil {
		return nil, err
	}
	out, err := c.run(ctx, v, b, diffPathCommand, maxDiff, m.Name, base, head, o.Path)
	if err != nil {
		return nil, err
	}
	if symlinkDiff(out.Stdout) {
		return nil, ErrContentUnavailable
	}
	var offset uint64
	start, _, next, err := page(o.Snapshot, o.Cursor, (len(out.Stdout)+maxChunk-1)/maxChunk, 1, sha256Of(out.Stdout))
	if err != nil {
		return nil, err
	}
	offset = uint64(start) * maxChunk
	data, _, end, err := chunk(out.Stdout, offset, maxChunk)
	if err != nil {
		return nil, err
	}
	result.DataBase64, result.ContentSHA256 = &data, digest(out.Stdout[offset:end])
	result.NextCursor, result.Complete = next, next == ""
	result.Truncated = out.Cut && result.Complete
	return result, nil
}

func sha256Of(raw []byte) []byte {
	sum := sha256.Sum256(raw)
	return sum[:]
}

// symlinkHeader is a diff header line naming a symlink's mode: its "content"
// would be the link's target.
var symlinkHeader = regexp.MustCompile(`^(?:(?:old|new|new file|deleted file) mode|index [0-9a-f]+\.\.[0-9a-f]+) 120000$`)

// symlinkDiff reports whether a diff's header lines (every line that is not
// hunk content) give a symlink mode.
func symlinkDiff(raw []byte) bool {
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(line) > 0 && !strings.ContainsRune(" +-@\\", rune(line[0])) && symlinkHeader.Match(line) {
			return true
		}
	}
	return false
}

// changes is the changes list over the named member, or every member by
// name: at most 2 000 files, the first page saying when the list was cut.
func (c PayloadContent) changes(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation, compare string, result *webproto.DiffResult) (*webproto.DiffResult, error) {
	members := slices.Clone(b.Workspace.Members)
	slices.SortFunc(members, func(a, b model.WorkspaceMember) int { return strings.Compare(a.Name, b.Name) })
	if o.Member != "" {
		m, err := member(b, o.Member)
		if err != nil {
			return nil, err
		}
		members = []model.WorkspaceMember{m}
	}
	files := []webproto.DiffFile{}
	truncated, used := false, 0
	for _, m := range members {
		if _, err := member(b, m.Name); err != nil {
			return nil, err
		}
		base, head, err := compared(b, m, compare)
		if err != nil {
			return nil, err
		}
		out, err := c.run(ctx, v, b, diffListCommand, maxListing, m.Name, base, head)
		if err != nil {
			return nil, err
		}
		got, consumed, more, err := changedFiles(out.Stdout, out.Cut, m.Name, c.patterns(), maxFiles-used)
		if err != nil {
			return nil, err
		}
		files, used, truncated = append(files, got...), used+consumed, more
		if truncated {
			break
		}
	}
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%s\x00%s %v %v %v %v\x00", f.Repository, f.Path, f.Status, f.Hidden, f.Binary, count(f.Additions), count(f.Deletions))
	}
	start, end, next, err := page(o.Snapshot, o.Cursor, len(files), pageSize, h.Sum(nil))
	if err != nil {
		return nil, err
	}
	shown := files[start:end]
	result.Files, result.NextCursor, result.Complete = &shown, next, next == ""
	result.Truncated = truncated && o.Cursor == ""
	return result, nil
}

func count(n *uint64) string {
	if n == nil {
		return "-"
	}
	return strconv.FormatUint(*n, 10)
}

var statuses = map[string]string{"A": "added", "D": "deleted"}

// changedFiles reads diffListCommand's output. A path that cannot be named
// on the wire is left out; a hidden one carries no counts.
//
// The 2 000-file limit counts the records git wrote, not the files kept, so
// a cut is never lost to names left out: at most room records are read, and
// more says there were others. Output cut at the listing bound, in either
// section, keeps its whole name-status records (without counts past the
// cut) and says more.
func changedFiles(raw []byte, cut bool, repository string, patterns []string, room int) (files []webproto.DiffFile, consumed int, more bool, err error) {
	all := fields(raw)
	if cut && len(all) > 0 {
		all = all[:len(all)-1] // the last field may be partial
	}
	sep := -1
	for i := 0; i < len(all); i += 2 {
		if all[i] == "#" {
			sep = i
			break
		}
	}
	if sep < 0 && !cut {
		return nil, 0, false, errors.New("webread: changes output without its separator")
	}
	if sep < 0 {
		sep, all = len(all)/2*2, append(all[:len(all)/2*2], "#")
		more = true
	}
	records := sep / 2
	consumed = min(records, room)
	more = more || cut || records > room
	counts := map[string][2]string{}
	for _, record := range all[sep+1:] {
		parts := strings.SplitN(record, "\t", 3)
		if len(parts) != 3 {
			return nil, 0, false, errors.New("webread: malformed numstat record")
		}
		counts[parts[2]] = [2]string{parts[0], parts[1]}
	}
	files = []webproto.DiffFile{}
	for i := 0; i < 2*consumed; i += 2 {
		path := all[i+1]
		if !nameable(path, false) {
			continue
		}
		f := webproto.DiffFile{Repository: repository, Path: path, Status: statuses[all[i]]}
		if f.Status == "" {
			f.Status = "modified"
		}
		if Hidden(path, patterns) {
			f.Hidden = true
			files = append(files, f)
			continue
		}
		if n, ok := counts[path]; ok {
			if n == [2]string{"-", "-"} {
				f.Binary = true
			} else if add, err1 := strconv.ParseUint(n[0], 10, 53); err1 == nil {
				if del, err2 := strconv.ParseUint(n[1], 10, 53); err2 == nil {
					f.Additions, f.Deletions = &add, &del
				}
			}
		}
		files = append(files, f)
	}
	return files, consumed, more, nil
}

// Log serves a range of the last 1 MiB of one of the bench's runs' logs,
// from benchd's own run-<id>.log: a run the bench's timeline lists.
func (c PayloadContent) Log(ctx context.Context, v Viewer, b model.Bench, o webproto.Observation) (*webproto.LogResult, error) {
	if !history.ID.MatchString(o.RunID) || b.Workspace == nil {
		return nil, ErrInvalid
	}
	var run *history.Record
	err := Reader{Store: c.Store}.read(func(s state) error {
		if s.db == nil {
			return nil
		}
		entries, _, err := s.entries(&b)
		if err != nil || !slices.ContainsFunc(entries, func(e entry) bool { return e.rank == rankRun && e.id == o.RunID }) {
			return err
		}
		r, err := history.Get(s.db, o.RunID)
		run = &r
		return err
	})
	if err != nil {
		return nil, err
	}
	if run == nil || run.Key != b.Key {
		return nil, ErrContentUnavailable
	}
	r := *run
	result := &webproto.LogResult{Key: b.Key, BenchID: b.Workspace.ID, RunID: r.ID, Offset: o.Offset, Outcome: "unknown", Complete: true}
	sealed := !r.SealedAt.IsZero() && r.File != nil
	if sealed && r.Interruption == nil && r.ExitCode != nil && *r.ExitCode >= 0 && *r.ExitCode <= 255 {
		result.Outcome = "known"
	}
	switch {
	case r.Collection != "" || !r.CollectedAt.IsZero():
		result.Capture = "collected"
		return result, nil
	case r.Interruption != nil:
		result.Capture, result.Outcome = "interrupted", "unknown"
	case sealed:
		result.Capture = "sealed"
	default:
		result.Capture = "unsealed"
	}
	f, err := os.OpenFile(filepath.Join(c.Store.State, "run-"+r.ID+".log"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) && result.Capture == "unsealed" {
		result.Capture = "absent"
		return result, nil
	}
	if err != nil {
		return nil, ErrContentUnavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrContentUnavailable
	}
	st, _ := info.Sys().(*syscall.Stat_t)
	if r.File != nil && (st == nil || uint64(st.Ino) != r.File.Inode || sealed && info.Size() != r.Size) {
		return nil, ErrStale
	}
	size := uint64(info.Size())
	window := min(size, maxLogTail)
	if o.Offset > window {
		return nil, ErrInvalid
	}
	length := uint64(maxChunk)
	if o.Length > 0 && o.Length < maxChunk {
		length = uint64(o.Length)
	}
	buf := make([]byte, min(length, window-o.Offset))
	n, err := f.ReadAt(buf, int64(size-window+o.Offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, ErrContentUnavailable
	}
	buf = buf[:n]
	data := base64.StdEncoding.EncodeToString(buf)
	result.DataBase64, result.ContentSHA256 = &data, digest(buf)
	result.ObservedBytes = window
	result.Complete = o.Offset+uint64(len(buf)) == window
	result.CaptureComplete = result.Capture == "sealed" && !r.Truncated && window == size
	return result, nil
}
