//go:build linux && serviceidentityfixture

package remoteaccessit

// Opt-in root fixture: the web's content reads (internal/webread) run their
// fixed commands through the real installed helper, as the payload user, in
// a web session's own watch scope. The daemon uid runs webread.ScopeRunner
// with remotesession.Installed, as benchd does; every write refusal below is
// the kernel's.
import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotesession"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webread"
)

const webDaemonMode = "SUPERBENCH_WEB_CONTENT_FIXTURE_DAEMON"

type webConfig struct{ Scopes, Root, LayoutID, Head string }

// webRequest is one read (Op tree, file or diff, of Path in member api) or,
// with Probe, one write attempt in a scope opened exactly as the reads' are.
type webRequest struct{ Op, Path, Probe string }

type webReply struct {
	Data, Code, Error string
	Names             []string
	Hidden            []string
	Unreadable        []string
}

// webHost opens real web watch scopes in the delegated cgroup root.
type webHost struct {
	root string
	mu   sync.Mutex
	open map[string]execution.Execution
}

func (h *webHost) OpenWebWatch(a remotestate.Admission, session string) (remotestate.Admission, error) {
	if session == "" {
		return remotestate.Admission{}, remotestate.ErrConflict
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return remotestate.Admission{}, err
	}
	id := hex.EncodeToString(raw)
	identity, err := execution.Host{}.Create(h.root, id)
	if err != nil {
		return remotestate.Admission{}, err
	}
	a.Execution = execution.Execution{ID: id, Root: h.root, BootID: identity.BootID, HostID: identity.HostID, Phase: "running", Kind: remotestate.KindWatch}
	h.mu.Lock()
	h.open[id] = a.Execution
	h.mu.Unlock()
	return a, nil
}

func (h *webHost) CloseWatch(id string) error {
	h.mu.Lock()
	e, ok := h.open[id]
	delete(h.open, id)
	h.mu.Unlock()
	if !ok {
		return nil
	}
	return execution.Host{}.Fence(&e)
}

// webDaemon is benchd's content reader for one web session, as the daemon
// uid. It answers requests until its stdin closes, then ends the session.
func webDaemon() int {
	syscall.Umask(0o077)
	in := bufio.NewReader(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	line, err := in.ReadBytes('\n')
	var c webConfig
	if err != nil || json.Unmarshal(line, &c) != nil {
		_ = out.Encode(webReply{Error: "no configuration"})
		return 1
	}
	b := model.Bench{Key: fixtureKey, Path: c.Root, Workspace: &model.Workspace{ID: c.LayoutID, Phase: "ready",
		Members: []model.WorkspaceMember{{Name: "api", Path: filepath.Join(c.Root, "api"), Source: c.Head, ObjectFormat: "sha1"}}}}
	v := webread.Viewer{Principal: "web:viewer", Session: "web-session-1",
		Grants: []remotegrant.Grant{{ID: "g1", Principal: "web:viewer", Scope: "bench:" + c.LayoutID, Mode: remotegrant.ModeRead, CreatedBy: remotegrant.OperatorCreator(0), CreatedAt: time.Now().Add(-time.Hour)}}}
	host := &webHost{root: c.Scopes, open: map[string]execution.Execution{}}
	runner := &webread.ScopeRunner{Scopes: host, Launcher: logged{remotesession.Installed{}}}
	content := webread.PayloadContent{Run: runner}
	ctx := context.Background()
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			break
		}
		var r webRequest
		if json.Unmarshal(line, &r) != nil {
			return 1
		}
		_ = out.Encode(serveWeb(ctx, content, host, v, b, r))
	}
	if err := runner.End(v.Session); err != nil || len(host.open) != 0 {
		fmt.Fprintln(os.Stderr, "end:", err, len(host.open))
		return 1
	}
	return 0
}

func serveWeb(ctx context.Context, content webread.PayloadContent, host *webHost, v webread.Viewer, b model.Bench, r webRequest) webReply {
	if r.Probe != "" {
		return probe(ctx, host, v, b, r.Probe)
	}
	o := webproto.Observation{Operation: r.Op, Member: "api", Path: r.Path, Length: 65536, Compare: webproto.CompareWorktreeBase}
	var reply webReply
	var err error
	switch r.Op {
	case webproto.OpTree:
		var t *webproto.TreeResult
		if t, err = content.Tree(ctx, v, b, o); err == nil {
			for _, e := range t.Entries {
				reply.Names = append(reply.Names, e.Name)
				if e.Hidden {
					reply.Hidden = append(reply.Hidden, e.Name)
				}
				if !e.Readable {
					reply.Unreadable = append(reply.Unreadable, e.Name)
				}
			}
		}
	case webproto.OpFile:
		var f *webproto.FileResult
		if f, err = content.File(ctx, v, b, o); err == nil {
			raw, _ := base64.StdEncoding.DecodeString(f.DataBase64)
			reply.Data = string(raw)
		}
	case webproto.OpDiff:
		var d *webproto.DiffResult
		if d, err = content.Diff(ctx, v, b, o); err == nil {
			raw, _ := base64.StdEncoding.DecodeString(*d.DataBase64)
			reply.Data = string(raw)
		}
	}
	if err != nil {
		reply.Code, reply.Error = webread.Code(err), err.Error()
	}
	return reply
}

// probe runs script in a web scope opened as ScopeRunner opens one (read
// access, a watch scope for the session) through the installed helper.
func probe(ctx context.Context, host *webHost, v webread.Viewer, b model.Bench, script string) webReply {
	a := remotestate.Admission{Key: b.Key, BenchID: b.Workspace.ID, LayoutID: b.Workspace.ID, Root: b.Path, Access: remotegrant.ModeRead}
	a, err := host.OpenWebWatch(a, v.Session)
	if err != nil {
		return webReply{Error: err.Error()}
	}
	defer host.CloseWatch(a.Execution.ID)
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	_ = inW.Close()
	p, err := remotesession.Installed{}.Start(ctx, a, remotessh.SessionSpec{Mode: "exec", Command: script}, []*os.File{inR, outW, errW})
	if err != nil {
		return webReply{Error: err.Error()}
	}
	go func() { _, _ = io.Copy(io.Discard, errR) }()
	raw, _ := io.ReadAll(outR)
	code, _, _ := p.Wait()
	return webReply{Data: string(raw), Code: fmt.Sprint(code)}
}

// startWeb runs this binary as the daemon uid in its own child of the
// delegated root, serving content reads of the fixture's bench.
func (f *watcherFixture) startWeb(layoutID string) func(webRequest) webReply {
	t, p := f.t, f.p
	group := execution.Execution{Root: p.CgroupRoot, ID: randomHex(t)}
	must(t, os.Mkdir(filepath.Join(group.Root, group.ID), 0755))
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(group.Root, group.ID)); err != nil {
			t.Errorf("web daemon cgroup: %v", err)
		}
	})
	stderr := &lockedBuffer{}
	cmd := exec.Command("/proc/self/exe")
	cmd.Dir, cmd.Env, cmd.Stderr = "/", []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", webDaemonMode + "=1"}, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: p.DaemonUID, Gid: p.DaemonGID, Groups: []uint32{}}, Setpgid: true}
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, execution.Host{}.Start(cmd, &group))
	t.Cleanup(func() {
		_ = in.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("web daemon exit: %v %s", err, stderr.String())
			}
		case <-time.After(20 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
			t.Errorf("web daemon did not stop: %s", stderr.String())
		}
		t.Logf("web daemon log:\n%s", stderr.String())
	})
	config, err := json.Marshal(webConfig{Scopes: p.CgroupRoot, Root: f.bench, LayoutID: layoutID, Head: f.head})
	must(t, err)
	_, err = in.Write(append(config, '\n'))
	must(t, err)
	replies := json.NewDecoder(out)
	return func(r webRequest) webReply {
		t.Helper()
		raw, err := json.Marshal(r)
		must(t, err)
		_, err = in.Write(append(raw, '\n'))
		must(t, err)
		var reply webReply
		if err := replies.Decode(&reply); err != nil {
			t.Fatalf("web daemon: %v %s", err, stderr.String())
		}
		return reply
	}
}

func TestInstalledWebContentReads(t *testing.T) {
	f, _, layoutID := installedWorld(t)
	payload := [2]uint32{f.p.PayloadUID, f.p.PayloadGID}
	checkout := filepath.Join(f.bench, "api")
	hostile := []string{"$(touch x)", "-rf", `say "hi"`}
	for _, name := range hostile {
		write(t, filepath.Join(checkout, name), []byte("data of "+name+"\n"), payload[0], payload[1], 0644)
	}
	write(t, filepath.Join(checkout, ".env"), []byte("SECRET=1\n"), payload[0], payload[1], 0600)
	must(t, os.Symlink(".env", filepath.Join(checkout, "notes")))
	must(t, os.Lchown(filepath.Join(checkout, "notes"), int(payload[0]), int(payload[1])))
	write(t, filepath.Join(checkout, "f"), []byte("member file\nchanged\n"), payload[0], payload[1], 0644)
	before := f.digest()
	read := f.startWeb(layoutID)

	if r := read(webRequest{Op: "file", Path: "f"}); r.Error != "" || r.Data != "member file\nchanged\n" {
		t.Fatalf("file through the helper: %+v", r)
	}
	r := read(webRequest{Op: "tree"})
	if r.Error != "" || strings.Join(r.Hidden, ",") != ".env" || !strings.Contains(strings.Join(r.Unreadable, ","), "notes") || strings.Contains(strings.Join(r.Names, ","), ".git") {
		t.Fatalf("tree through the helper: %+v", r)
	}
	if r := read(webRequest{Op: "diff", Path: "f"}); r.Error != "" || !strings.Contains(r.Data, "+changed\n") {
		t.Fatalf("diff through the helper: %+v", r)
	}
	t.Log("WEB_CONTENT_READS_THROUGH_HELPER")

	for _, path := range []string{"notes", ".env"} {
		if r := read(webRequest{Op: "file", Path: path}); r.Code != webproto.CodeContentUnavailable || strings.Contains(r.Data, "SECRET") {
			t.Fatalf("file %s: %+v", path, r)
		}
	}
	for _, name := range hostile {
		if r := read(webRequest{Op: "file", Path: name}); r.Error != "" || r.Data != "data of "+name+"\n" {
			t.Fatalf("file %q: %+v", name, r)
		}
	}
	if _, err := os.Lstat(filepath.Join(checkout, "x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a hostile name ran", err)
	}
	t.Log("WEB_CONTENT_HIDDEN_SYMLINK_HOSTILE")

	script := `for w in "touch x" "mkdir d" "rm f" "git commit --allow-empty -q -m web"; do (cd api && $w) </dev/null 2>&1 | sed "s/^/WRITE /"; done; echo "UID=$(id -u)"`
	r = read(webRequest{Probe: script})
	t.Logf("web scope writes (exit %s):\n%s", r.Code, r.Data)
	if r.Error != "" || strings.Count(r.Data, "Read-only file system") < 3 || !strings.Contains(r.Data, fmt.Sprintf("UID=%d\n", f.p.PayloadUID)) {
		t.Fatalf("web scope writes were not refused by the kernel: %+v", r)
	}
	f.unchanged(before, "the web content reads")
	t.Log("WEB_CONTENT_SCOPE_READ_ONLY")
}
