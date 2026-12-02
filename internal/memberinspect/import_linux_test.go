//go:build linux

package memberinspect

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A mirror pack larger than the import's address-space limit must still be
// readable: Git maps it in small windows, never whole, except upload-pack
// before Git 2.49, which gets the pack's size beyond the limit.
func TestImportReadsAMirrorPackLargerThanItsMemoryLimit(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &importFixture{t: t, state: filepath.Join(root, "state"), source: filepath.Join(root, "source"), mirror: filepath.Join(root, "mirror.git")}
	if err = os.Mkdir(f.state, 0700); err != nil {
		t.Fatal(err)
	}
	run(t, root, nil, "init", "-q", "-b", "main", f.source)
	large := make([]byte, 256<<20) // incompressible, so the mirror's one pack is about 256 MiB
	if _, err = rand.Read(large); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.source, "large.bin"), large, 0600); err != nil {
		t.Fatal(err)
	}
	run(t, f.source, nil, "add", "large.bin")
	run(t, f.source, nil, "commit", "-q", "-m", "large")
	f.base = strings.TrimSpace(run(t, f.source, nil, "rev-parse", "HEAD"))
	run(t, root, nil, "clone", "-q", "--bare", "--no-local", f.source, f.mirror)
	run(t, f.source, nil, "commit", "-q", "--allow-empty", "-m", "payload work")
	f.head = strings.TrimSpace(run(t, f.source, nil, "rev-parse", "HEAD"))
	f.bench = benchFor(f)
	if _, err = f.importing(f.bundle("HEAD", "--not", f.base), f.head, 192<<10); err != nil {
		t.Fatalf("a mirror pack above the 192 MiB limit blocked the import: %v", err)
	}
	run(t, f.mirror, nil, "cat-file", "-e", f.head+"^{commit}")
}

// Every process in the fetch's chain keeps a finite address-space limit: the
// fetch the import limit soft and limit plus packs hard, the upload-pack it
// starts limit plus packs, and upload-pack's pack-objects the import limit
// again, soft and hard. It runs the real wrapper, --upload-pack prefix and
// packObjectsHook from the import's global config, reading /proc limits.
func TestImportFetchChainKeepsEveryLimitFinite(t *testing.T) {
	const limit, mapped = 192 << 10, 300 << 10
	global, err := packWindows(t.TempDir(), limit, true)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(global)
	hook, err := exec.Command("/usr/bin/git", "config", "-f", global, "uploadpack.packObjectsHook").Output()
	if err != nil || strings.TrimSpace(string(hook)) != packObjectsHook(limit) {
		t.Fatalf("import config does not carry the pack-objects hook: %q %v", hook, err)
	}
	dir := t.TempDir()
	probe := `grep "^Max address space" /proc/self/limits`
	// upload-pack runs the hook through sh with "git pack-objects …" after it.
	uploadPackStage := fmt.Sprintf("%s && %s && exec sh -c '%s \"$@\"' hook %s", raiseSoft(limit+mapped), probe, packObjectsHook(limit), probe)
	if err = os.WriteFile(filepath.Join(dir, "chain.sh"), []byte(probe+"\n"+uploadPackStage+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	argv := importCommand(limit, mapped, []string{"-c", "alias.chain=!sh " + filepath.Join(dir, "chain.sh")}, []string{"chain"})
	cmd := exec.Command("/bin/sh", argv...)
	cmd.Env = isolated
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("import chain: %v: %s", err, out)
	}
	want := func(soft, hard uint64) string { return fmt.Sprintf("%d %d", soft<<10, hard<<10) }
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		got = append(got, strings.Join(f[3:5], " "))
	}
	expected := []string{want(limit, limit+mapped), want(limit+mapped, limit+mapped), want(limit, limit)}
	if strings.Join(got, "|") != strings.Join(expected, "|") {
		t.Fatalf("fetch, upload-pack, pack-objects limits = %v, want %v", got, expected)
	}
	if argv[len(argv)-2] != "chain" || argv[len(argv)-1] != "--upload-pack="+uploadPack(limit+mapped) {
		t.Fatalf("the fetch does not start upload-pack under its own limit: %v", argv)
	}
}

// A real fetch, started the way runImportGit starts it, runs upload-pack
// through --upload-pack and its pack-objects through the global config's
// hook, each under its own limit, whatever the installed Git version; a hook
// in the quarantine's own config never runs. Probes are spliced in after each
// ulimit.
func TestImportFetchStartsUploadPackAndItsHookUnderTheirLimits(t *testing.T) {
	f := newImport(t)
	run(t, f.mirror, nil, "repack", "-adq")
	root := filepath.Dir(f.mirror)
	repo := filepath.Join(root, "quarantine.git")
	run(t, root, nil, "init", "-q", "--bare", repo)
	if err := os.WriteFile(filepath.Join(repo, "objects", "info", "alternates"), []byte(filepath.Join(f.mirror, "objects")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run(t, f.source, nil, "push", "-q", repo, "HEAD:"+quarantineRef)
	marker := filepath.Join(root, "repo-hook-ran")
	run(t, repo, nil, "config", "uploadpack.packObjectsHook", "touch "+marker+"; exec")
	const limit = 192 << 10
	mapped, err := mappedPacksKiB(filepath.Join(f.mirror, "objects", "pack"), filepath.Join(repo, "objects", "pack"))
	if err != nil || mapped == 0 {
		t.Fatalf("mapped packs = %d, %v", mapped, err)
	}
	global, err := packWindows(t.TempDir(), limit, true)
	if err != nil {
		t.Fatal(err)
	}
	probe := ` && grep "^Max address space" /proc/self/limits >&2 && exec`
	config, err := os.ReadFile(global)
	if err != nil || bytes.Count(config, []byte(` && exec"`)) != 1 {
		t.Fatalf("import config has no pack-objects hook: %s %v", config, err)
	}
	probe = strings.ReplaceAll(probe, `"`, `\"`)
	if err = os.WriteFile(global, bytes.Replace(config, []byte(` && exec"`), []byte(probe+`"`), 1), 0600); err != nil {
		t.Fatal(err)
	}
	argv := importCommand(limit, mapped, []string{"-c", "protocol.allow=never", "-c", "protocol.file.allow=always", "-C", f.mirror},
		[]string{"fetch", "--no-tags", "--no-write-fetch-head", repo, quarantineRef})
	spliced := 0
	for n, arg := range argv {
		if strings.HasPrefix(arg, "--upload-pack=") && strings.HasSuffix(arg, " && exec /usr/bin/git upload-pack") {
			argv[n], spliced = strings.TrimSuffix(arg, " && exec /usr/bin/git upload-pack")+` && grep "^Max address space" /proc/self/limits >&2 && exec /usr/bin/git upload-pack`, spliced+1
		}
	}
	if spliced != 1 {
		t.Fatalf("the fetch does not start upload-pack under its own limit: %v", argv)
	}
	cmd := exec.Command("/bin/sh", argv...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + global}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		t.Fatalf("fetch: %v: %s", err, stderr.String())
	}
	var got []string
	for _, m := range regexp.MustCompile(`Max address space +(\d+) +(\d+)`).FindAllStringSubmatch(stderr.String(), -1) {
		got = append(got, m[1]+" "+m[2])
	}
	want := func(soft, hard uint64) string { return fmt.Sprintf("%d %d", soft<<10, hard<<10) }
	if expected := []string{want(limit+mapped, limit+mapped), want(limit, limit)}; strings.Join(got, "|") != strings.Join(expected, "|") {
		t.Fatalf("upload-pack, pack-objects limits = %v, want %v\n%s", got, expected, stderr.String())
	}
	run(t, f.mirror, nil, "cat-file", "-e", f.head+"^{commit}")
	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the quarantine's own packObjectsHook ran: %v", err)
	}
}
