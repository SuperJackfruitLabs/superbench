package workspacediscard

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Version names the retained record's format.
const Version = "superbench.workspace-discard.v1"

// MaxRetained is how many discards one workspace keeps; the oldest goes.
const MaxRetained = 8

// MaxRecord bounds a retained record read back.
const MaxRecord = 64 << 10

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

// Record is discard.json: what one discard removed and who asked. The
// bundles and paths.txt beside it hold the content and the full list.
type Record struct {
	Version   string         `json:"version"`
	ID        string         `json:"id"`
	Key       string         `json:"key"`
	BenchID   string         `json:"bench_id"`
	RequestID string         `json:"request_id"`
	UID       uint32         `json:"uid"`
	Caller    string         `json:"caller"` // the holder, or "admin"
	Time      string         `json:"time"`
	Members   []RecordMember `json:"members"`
}
type RecordMember struct {
	Name          string `json:"name"`
	Checkpoint    string `json:"checkpoint"`
	DiscardedHead string `json:"discarded_head"`
	Paths         int    `json:"paths"`
	Bundle        string `json:"bundle,omitempty"`
	Bytes         int64  `json:"bytes"`
}

// Directory is where key's discards are kept: <state>/workspace-discards/<key>.
func Directory(state, key string) string {
	return filepath.Join(state, "workspace-discards", key)
}

// open makes key's private directory and removes staging that an earlier,
// interrupted discard left. Discards of one key run under the host lock, so
// any staging found here belongs to no running discard.
func open(state, key string) (string, error) {
	if !keyPattern.MatchString(key) {
		return "", errors.New("invalid workspace key")
	}
	dir := Directory(state, key)
	for _, path := range []string{filepath.Dir(dir), dir} {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if info, err := os.Lstat(path); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			return "", errors.Join(errors.New("discard retention must be a private directory"), err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".staging-") {
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				return "", err
			}
		}
	}
	return dir, nil
}

// publish makes a fully written staging directory the retained discard id:
// every file and the directory are synced before the rename, and the parent
// after it. A discard exists only once this returns.
func publish(staging, final string) error {
	entries, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			if err := syncPath(filepath.Join(staging, entry.Name())); err != nil {
				return err
			}
		}
	}
	if err := syncPath(staging); err != nil {
		return err
	}
	if err := os.Rename(staging, final); err != nil {
		return err
	}
	return syncPath(filepath.Dir(final))
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	return errors.Join(err, f.Close())
}

func writeFile(path string, raw []byte) error {
	return os.WriteFile(path, raw, 0600)
}

// records reads every retained discard of key, oldest first. An entry that
// is not a readable record of this key is left alone and not counted.
func records(state, key string) ([]Record, error) {
	dir := Directory(state, key)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, entry := range entries {
		if !idPattern.MatchString(entry.Name()) || !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name(), "discard.json")
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > MaxRecord {
			continue
		}
		raw, err := os.ReadFile(path)
		var r Record
		if err != nil || json.Unmarshal(raw, &r) != nil || r.Version != Version || r.ID != entry.Name() || r.Key != key {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time < out[j].Time
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// prune keeps the newest MaxRetained discards of key.
func prune(state, key string) error {
	kept, err := records(state, key)
	if err != nil {
		return err
	}
	var errs []error
	for len(kept) > MaxRetained {
		errs = append(errs, os.RemoveAll(filepath.Join(Directory(state, key), kept[0].ID)))
		kept = kept[1:]
	}
	return errors.Join(errs...)
}

// Retained names the discard a request kept, if it kept one: a retry of an
// interrupted discard answers with it. Only a published record counts, and
// a discard resets nothing before it publishes, so no record means no file
// was removed.
func Retained(state, key string, uid uint32, requestID string) (string, bool) {
	if !keyPattern.MatchString(key) || requestID == "" {
		return "", false
	}
	all, err := records(state, key)
	if err != nil {
		return "", false
	}
	for _, r := range all {
		if r.UID == uid && r.RequestID == requestID {
			return r.ID, true
		}
	}
	return "", false
}

// Forget removes every discard key kept. Reclaim calls it: no discard
// outlives the workspace it came from.
func Forget(state, key string) error {
	if !keyPattern.MatchString(key) {
		return errors.New("invalid workspace key")
	}
	dir := Directory(state, key)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("discard retention is not a directory")
	}
	return os.RemoveAll(dir)
}
