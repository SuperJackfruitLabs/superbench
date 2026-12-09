package architecture

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The privileged routes these pins guard cannot run unprivileged; the lower XFS
// fixture proves them. These pins keep the wiring from being dropped silently.
func TestPayloadConfinementAndLeafChecksStayWired(t *testing.T) {
	root := filepath.Join("..", "..")
	read := func(path string) string {
		raw, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	// The one payload-uid transition installs the filter after the capability
	// drop and before its final proof, which requires seccomp filter mode.
	drop := read("internal/payloadexec/credentials_linux.go")
	// dropCredentials (the payload) and the store fetch (the cache account)
	// share one drop, dropTo, which confines whichever account it becomes.
	body := drop[strings.Index(drop, "func dropTo("):strings.Index(drop, "func verifyDropped(")]
	install, capset, proof := strings.Index(body, "payloadconfine.Install()"), strings.Index(body, "SYS_CAPSET"), strings.Index(body, "return verifyDroppedTo(uid, gid)")
	if install < 0 || capset < 0 || proof < 0 || !(capset < install && install < proof) {
		t.Fatal("dropTo must install payload confinement after the capability drop and before its proof")
	}
	if !strings.Contains(drop, "dropTo(p.PayloadUID, p.PayloadGID)") {
		t.Fatal("dropCredentials must drop to the payload account through dropTo")
	}
	if n := strings.Count(read("internal/payloadexec/fetch_linux.go"), "dropTo("); n != 1 || !strings.Contains(read("internal/payloadexec/fetch_linux.go"), "dropTo(account.UID, account.GID)") {
		t.Fatalf("the store fetch must reach the cache account only through dropTo, found %d calls", n)
	}
	if !strings.Contains(drop, `"Seccomp:": "2"`) {
		t.Fatal("verifyDropped must require seccomp filter mode")
	}
	if n := strings.Count(read("internal/payloadexec/exec_linux.go"), "dropCredentials("); n != 1 {
		t.Fatalf("Exec must reach the payload uid only through dropCredentials, found %d calls", n)
	}
	// Only these files may switch credentials: set a Credential or call any
	// set*uid/set*gid. Each is either confined (its payload-uid processes run
	// under the payload filter, proven below) or a reviewed exception.
	switches := map[string]string{
		"internal/payloadexec/credentials_linux.go":       "confined: the payload drop installs the filter itself",
		"internal/freshrecovery/worker_linux.go":          "confined: the clean worker it spawns, the purge as the payload account included, installs the filter first",
		"internal/payloadbootstrap/git_linux.go":          "exception: Git as the daemon account during bootstrap, never the payload",
		"internal/lowerfixture/lowerfixture_linux.go":     "exception: fixture-only daemon-account Git, tag freshstoragefixture",
		"internal/confinefixture/confine_linux.go":        "exception: fixture-only unconfined control proving the escape is real",
		"internal/freshrecovery/fixture/reclaim_linux.go": "exception: fixture-only unconfined payload writes and an in-use process",
	}
	pattern := regexp.MustCompile(`Credential\{|\bSet(res|re|fs)?[ug]id\(|SYS_SET(RES|RE|FS)?[UG]ID`)
	seen := map[string]bool{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			for _, line := range strings.Split(read(rel), "\n") {
				if pattern.MatchString(line) {
					if _, ok := switches[rel]; !ok {
						t.Errorf("%s switches credentials outside the reviewed routes: %s", rel, strings.TrimSpace(line))
					}
					seen[rel] = true
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for rel := range switches {
		if !seen[rel] {
			t.Errorf("%s no longer switches credentials; drop it from the allow-list", rel)
		}
	}
	// The clean worker spawn re-executes bench-quota as the worker, which
	// installs the filter right after no_new_privs, before reading anything,
	// and proves filter mode in its status self-check.
	if spawn := read("internal/freshrecovery/worker_linux.go"); !strings.Contains(spawn, `exec.CommandContext(ctx, "/proc/self/exe")`) || !strings.Contains(spawn, "cleanworker.Command") {
		t.Fatal("the clean worker spawn must re-execute bench-quota as the clean worker")
	}
	worker := read("internal/cleanworker/worker_linux.go")
	isolate := worker[strings.Index(worker, "func isolate() error {"):]
	isolate = isolate[:strings.Index(isolate, "\n}\n")]
	nnp, confine := strings.Index(isolate, "noNewPrivs()"), strings.Index(isolate, "payloadconfine.Install()")
	if nnp < 0 || confine < nnp {
		t.Fatal("the clean worker must install payload confinement after no_new_privs")
	}
	run := worker[strings.Index(worker, "func run("):]
	if first := strings.Index(run, "if err := isolate(); err != nil"); first < 0 || strings.Contains(run[:first], "parseArgs(") {
		t.Fatal("the clean worker must isolate itself before anything else")
	}
	if !strings.Contains(read("internal/cleanworker/selfcheck.go"), `"NoNewPrivs:": "1", "Seccomp:": "2"}`) {
		t.Fatal("the clean worker's status self-check must require seccomp filter mode")
	}
	// Reclaim walks the tree as root before retention and the purge (idle),
	// and checks the emptied leaf before removing it.
	reclaim := read("internal/freshrecovery/reclaim_linux.go")
	if !strings.Contains(reclaim, "contained: c.contained,") || !strings.Contains(reclaim, "if err = c.treeContained(leaf); err != nil") || !strings.Contains(reclaim, "quotaleaf.Tree(leaf, c.assignment.ProjectID, int(c.assignment.Inodes))") {
		t.Fatal("reclaim must check the whole tree's project before the purge and the removal")
	}
	removal := reclaim[strings.Index(reclaim, "func (c *reclaiming) remove("):]
	if strings.Index(removal, "c.treeContained(leaf)") > strings.Index(removal, "rmdirAt(") {
		t.Fatal("the emptied leaf must be checked before it is removed")
	}
	if !strings.Contains(read("internal/hoststorage/verify_linux.go"), "quotaleaf.Leaf(benches, key, a.ProjectID)") {
		t.Fatal("root's read-only verify must check the bench leaf's project and inherit flag")
	}
	if !strings.Contains(read("internal/workspace/lifecycle.go"), "l.FreshQuota(committed); err != nil") {
		t.Fatal("checkpoint export must verify managed storage first")
	}
}

// Session mode reaches the payload uid through the one reviewed drop, only in
// the session's PID 1 stage, after the bench's mount namespace exists and its
// own /proc is mounted; the target starts only after the drop.
func TestSessionReachesPayloadUIDOnlyThroughDropCredentials(t *testing.T) {
	read := func(path string) string {
		raw, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	session := read("internal/payloadexec/session_linux.go")
	if n := strings.Count(session, "dropCredentials("); n != 1 || strings.Contains(session, "syscall.Exec(") {
		t.Fatalf("Session must reach the payload uid only through one dropCredentials and exec nothing itself, found %d calls", n)
	}
	enter, run, begin, drop, start := strings.Index(session, "payloadsession.Enter("), strings.Index(session, "payloadsession.Run("), strings.Index(session, "payloadsession.Begin("), strings.Index(session, "dropCredentials("), strings.Index(session, "payloadsession.Init(")
	if enter < 0 || run < enter || begin < run || drop < begin || start < drop {
		t.Fatal("Session must enter the mount namespace, then fork PID 1, which mounts its /proc, drops, then starts the target")
	}
	pidns := read("internal/payloadsession/pidns_linux.go")
	for _, pin := range []string{"Cloneflags: syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC, Pdeathsig: syscall.SIGKILL", "syscall.PR_SET_DUMPABLE, 0", "payloadconfine.InstallSession(h.Read)", "h.Device, h.Ino, h.Read = st.Dev, st.Ino, enteredRead", `syscall.Mount("proc", "/proc", "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "hidepid=2")`, "syscall.PR_SET_PDEATHSIG"} {
		if !strings.Contains(pidns, pin) {
			t.Fatalf("the session's PID namespace lost %s", pin)
		}
	}
	namespace := read("internal/payloadsession/namespace_linux.go")
	for _, shared := range []string{`"/tmp":`, `"/var/tmp":`, `"/dev/shm":`, "for path, options := range sharedTmp {"} {
		if !strings.Contains(namespace, shared) {
			t.Fatalf("the session no longer gets its own %s", shared)
		}
	}
	// FR-SB-1: a watcher's session, and only a watcher's, has its own network.
	if strings.Count(namespace, "isolateNetwork()") != 1 || !strings.Contains(namespace, "flags |= syscall.MS_RDONLY\n\t\tif err := isolateNetwork(); err != nil {") || !strings.Contains(read("internal/payloadsession/network_linux.go"), "syscall.Unshare(syscall.CLONE_NEWNET)") {
		t.Fatal("a read session must enter its own network namespace, in Enter's read-only branch")
	}
	// FR-SB-4: only a watcher's Enter marks the handoff read, so only a watcher's PID 1 gets the AF_UNIX rule.
	if strings.Count(namespace, "enteredRead = ") != 1 || !strings.Contains(namespace, "enteredRead = readOnly") {
		t.Fatal("Read must come from Enter's readOnly alone")
	}
	if strings.Count(pidns, "syscall.ForkExec(") != 2 || strings.Count(pidns, "syscall.Exec(") != 0 {
		t.Fatal("payloadsession forks exactly PID 1 and the target")
	}
	if lines := strings.Count(session, "\n"); lines > 150 {
		t.Fatalf("session_linux.go is %d lines; payloadexec's budget allows 150", lines)
	}
}

// Read access comes only from the benchd-written frame: Enter's fourth
// argument and the watcher environment are exactly the frame's Access.
func TestSessionEnterPassesAccessFromFrame(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal/payloadexec/session_linux.go"))
	if err != nil {
		t.Fatal(err)
	}
	session := string(raw)
	if strings.Count(session, "payloadsession.Enter(") != 1 || !strings.Contains(session, `payloadsession.Enter(p, s.Key, b.cwd, s.Access == "read")`) {
		t.Fatal(`Session must call Enter once, with exactly s.Access == "read"`)
	}
	frame, watch, env := strings.Index(session, "payloadwire.ReadSessionFrame(os.Stdin"), strings.Index(session, `payloadsession.WatcherEnvironment(environment, s.Access == "read")`), strings.Index(session, "Environment(home, tmp, ambient)")
	if strings.Count(session, "WatcherEnvironment(") != 1 || frame < 0 || env < frame || watch < env {
		t.Fatal(`Session must apply WatcherEnvironment(environment, s.Access == "read") once, after Environment`)
	}
	if strings.Count(session, "s.Access") != 2 || strings.Contains(session, "os.Args") || strings.Contains(session, "Getenv") {
		t.Fatal("read access must come from the frame only, never argv or the environment")
	}
}
