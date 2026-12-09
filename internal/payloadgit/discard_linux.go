//go:build linux

package payloadgit

import (
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/serviceidentity"
)

// Discard binds the discard route to one member of a held workspace and that
// member's recorded checkpoint commit. Unlike New it accepts a lease fenced by
// stop or stop_admin, because the caller has already proven the writer
// stopped; in exchange Execute runs only the fixed discard vectors below.
func Discard(authority serviceidentity.Authority, b *model.Bench, member, checkpoint string) (Route, error) {
	p, err := authority.Policy()
	if err != nil || b == nil || b.Workspace == nil || b.Lease == nil || b.Lease.Token == "" || b.Lease.Holder == "" || b.ArchivedAt != "" || !objectID(checkpoint) {
		return Route{}, ErrRefused
	}
	r, err := newRoute(authority, p.DataRoot, b, member)
	if err != nil {
		return Route{}, err
	}
	r.discard = checkpoint
	return r, nil
}

// discardVectors are the exact argv the discard route runs without input:
// the capture (status list, HEAD, the index tree, add -A, the working tree)
// and the reset's clean. Ignored files are never named, so clean keeps them.
var discardVectors = map[string]bool{}

func init() {
	for _, args := range [][]string{
		{"status", "--porcelain=v1", "-z", "--untracked-files=all"},
		{"rev-parse", "--verify", "HEAD^{commit}"},
		{"write-tree"},
		{"add", "-A"},
		{"clean", "-fd"},
	} {
		discardVectors[strings.Join(args, "\x00")] = true
	}
}

// discardAllowed is the whole discard policy. Beyond the fixed vectors it
// accepts read-tree of one object ID (restoring the index after the capture),
// reset --hard to the bound checkpoint and nothing else, and pack-objects
// whose input names object IDs, then --not and the checkpoint.
func (r Route) discardAllowed(args []string, input []byte) bool {
	joined := strings.Join(args, "\x00")
	switch {
	case discardVectors[joined], joined == "reset\x00--hard\x00"+r.discard, len(args) == 2 && args[0] == "read-tree" && objectID(args[1]):
		return len(input) == 0
	case joined == "pack-objects\x00--revs\x00--stdout":
		return discardRevisions(string(input), r.discard)
	}
	return false
}

func discardRevisions(input, checkpoint string) bool {
	lines := strings.Split(input, "\n")
	if len(lines) < 4 || lines[len(lines)-1] != "" || lines[len(lines)-2] != checkpoint || lines[len(lines)-3] != "--not" {
		return false
	}
	for _, line := range lines[:len(lines)-3] {
		if !objectID(line) {
			return false
		}
	}
	return true
}

func objectID(s string) bool { return model.ValidCommit(s) && s == strings.ToLower(s) }
