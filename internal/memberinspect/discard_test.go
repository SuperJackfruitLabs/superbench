package memberinspect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
)

// A member mid-merge has unmerged index entries no tree can hold: capture
// refuses before it stages anything, and the conflict is left as it was.
func TestCaptureRefusesUnmergedIndexWithoutTouchingIt(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	run(t, filepath.Dir(repo), nil, "init", "-q", "-b", "main", repo)
	write := func(content string) {
		if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("base\n")
	run(t, repo, nil, "add", "file.txt")
	run(t, repo, nil, "commit", "-q", "-m", "base")
	checkpoint := strings.TrimSpace(run(t, repo, nil, "rev-parse", "HEAD"))
	run(t, repo, nil, "checkout", "-q", "-b", "other")
	write("other\n")
	run(t, repo, nil, "commit", "-q", "-am", "other")
	run(t, repo, nil, "checkout", "-q", "main")
	write("main\n")
	run(t, repo, nil, "commit", "-q", "-am", "main")
	cmd := []string{"merge", "-q", "other"}
	if _, err := daemonGit(context.Background(), repo, cmd...); err == nil {
		t.Fatal("fixture merge did not conflict")
	}
	before := run(t, repo, nil, "status", "--porcelain=v1")
	member := model.WorkspaceMember{Name: "repo", Path: repo, Mirror: repo, ObjectFormat: "sha1"}
	_, err := (Inspector{}).Capture(context.Background(), &model.Bench{}, member, checkpoint, t.TempDir(), filepath.Join(t.TempDir(), "repo.bundle"), 1<<20)
	if !errors.Is(err, ErrUnmerged) {
		t.Fatalf("unmerged capture: %v", err)
	}
	if after := run(t, repo, nil, "status", "--porcelain=v1"); after != before || !strings.Contains(after, "UU file.txt") {
		t.Fatalf("refused capture changed the conflict: %q -> %q", before, after)
	}
}
