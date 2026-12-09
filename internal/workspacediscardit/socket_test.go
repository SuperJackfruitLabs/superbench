package workspacediscardit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/client"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/service"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := gitcontrol.Command(context.Background(), dir, args...)
	cmd.Env = append(gitcontrol.Environment(os.Environ()), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// serve starts benchd on a private socket with cancellation enabled, as a
// Fresh host runs it, after a first start without it has migrated state.
func serve(t *testing.T, store bench.Store) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sbd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "benchd.sock")
	operators := map[uint32]bool{uint32(os.Getuid()): true}
	for _, switches := range []activation.Switches{{}, {Cancellation: true}} {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- service.Serve(ctx, service.Config{Socket: socket, Store: store, Operators: operators, Activation: switches})
		}()
		deadline := time.Now().Add(30 * time.Second)
		for {
			if _, err := client.CallV2(context.Background(), socket, protocolv2.Request{Version: protocolv2.Version, Operation: "host_status"}); err == nil {
				break
			}
			select {
			case err := <-done:
				t.Fatal("benchd stopped", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("benchd did not answer")
			}
			time.Sleep(50 * time.Millisecond)
		}
		if switches.Cancellation {
			t.Cleanup(func() { cancel(); <-done })
			break
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	return socket
}

// A discard is a growth operation with a durable receipt, and is not
// cancellable: with cancellation enabled it still claims its receipt. The
// same request id replays the stored answer without discarding again, and
// the same id with another body is a conflict.
func TestDiscardOverTheSocketReplaysItsReceipt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := bench.Store{State: filepath.Join(root, "state"), Data: filepath.Join(root, "data")}
	repo := filepath.Join(root, "api")
	git(t, root, "init", "-q", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "base")
	socket := serve(t, store)
	ctx := context.Background()
	yes := true
	call := func(r protocolv2.Request) (protocolv2.Response, error) {
		r.Version, r.Key = protocolv2.Version, "card"
		return client.CallV2(ctx, socket, r)
	}
	if _, err := call(protocolv2.Request{Operation: "create", RequestID: "create-1", Initialize: &yes, CheckpointRepository: "api", Repositories: []protocolv2.Repository{{Name: "api", Repository: repo}}}); err != nil {
		t.Fatal("create", err)
	}
	leased, err := call(protocolv2.Request{Operation: "lease", Holder: "worker", RequestID: "lease-1"})
	if err != nil {
		t.Fatal("lease", err)
	}
	m := leased.Result.(*protocolv2.Mutation)
	token, member := m.Grant.LeaseToken, filepath.Join(m.RootPath, "api")
	if err := os.WriteFile(filepath.Join(member, "scratch.txt"), []byte("left behind\n"), 0600); err != nil {
		t.Fatal(err)
	}
	discard := protocolv2.Request{Operation: "discard", LeaseToken: token, RequestID: "discard-1"}
	first, err := call(discard)
	if err != nil {
		t.Fatal("discard", err)
	}
	outcome, ok := first.Result.(*protocolv2.DiscardOutcome)
	if !ok || outcome.Discard.Members[0].Paths != 1 || outcome.Discard.Members[0].FirstPaths[0] != "scratch.txt" || outcome.Workspace.Lease == nil {
		t.Fatalf("discard answer %+v", first.Result)
	}
	if _, err := os.Lstat(filepath.Join(member, "scratch.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("discard left the untracked file", err)
	}
	// New stray work after the discard: a replay must not discard it.
	if err := os.WriteFile(filepath.Join(member, "later.txt"), []byte("new\n"), 0600); err != nil {
		t.Fatal(err)
	}
	replay, err := call(discard)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatalf("replay differs: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(member, "later.txt")); err != nil {
		t.Fatal("a replay discarded again", err)
	}
	other := discard
	other.LeaseToken = strings.Repeat("b", 32)
	if response, err := call(other); err == nil || response.Error == nil || response.Error.Code != "conflict" {
		t.Fatalf("same request id with another body: %+v %v", response.Error, err)
	}
	// Checkpoint refuses the new stray file until the holder deals with it.
	if response, err := call(protocolv2.Request{Operation: "release", LeaseToken: token}); err == nil || response.Error == nil || response.Error.Code != "conflict" {
		t.Fatalf("release with new stray work: %+v %v", response.Error, err)
	}
	if _, err := call(protocolv2.Request{Operation: "discard", LeaseToken: token, RequestID: "discard-2"}); err != nil {
		t.Fatal("second discard", err)
	}
	if _, err := call(protocolv2.Request{Operation: "release", LeaseToken: token}); err != nil {
		t.Fatal("release after discard", err)
	}
}
