package payloadstore

import (
	"errors"
	"strings"
	"testing"
)

const npmPackage = `{"name":"fixture","version":"1.0.0","private":true,"dependencies":{"dep":"1.0.0"}}` + "\n"
const npmLock = `{"name":"fixture","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"fixture","version":"1.0.0","dependencies":{"dep":"1.0.0"}},"node_modules/dep":{"version":"1.0.0","resolved":"https://registry.npmjs.org/dep/-/dep-1.0.0.tgz","integrity":"sha512-AAAA"}}}` + "\n"

const pnpmLock = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true
  excludeLinksFromLockfile: false

importers:

  .:
    dependencies:
      b:
        specifier: workspace:*
        version: link:../b
      ms:
        specifier: 2.1.3
        version: 2.1.3

packages:

  ms@2.1.3:
    resolution: {integrity: sha512-6FlzubTLZG3J2a/NVCAleEhjzq5oxgHyaCU9yYXvcLsvoVaHJq/s5xXI6/XXP6tz7R9xAOtHnSO/tXtF3WRTlA==}

  tar@1.0.0:
    resolution: {integrity: sha512-AAAA, tarball: https://registry.example.com/tar/-/tar-1.0.0.tgz}
    engines: {node: '>=4'}

snapshots:

  ms@2.1.3: {}
`

const goMod = "module example.com/m\n\ngo 1.22\n\nrequire github.com/google/uuid v1.6.0\n"
const goSum = "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\ngithub.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n"

func reader(files map[string]string) func(string) ([]byte, bool, error) {
	return func(name string) ([]byte, bool, error) {
		data, ok := files[name]
		return []byte(data), ok, nil
	}
}

func request(t *testing.T, m Manager, files map[string]string) Request {
	t.Helper()
	built, err := Files(m, reader(files))
	if err != nil {
		t.Fatalf("Files(%s): %v", m, err)
	}
	return Request{Version: Version, PolicyDigest: strings.Repeat("a", 64), Scope: Scope{ID: strings.Repeat("b", 32), HostID: strings.Repeat("c", 64), BootID: "01234567-89ab-cdef-0123-456789abcdef"}, Manager: m, Files: built}
}

func TestRequestRoundTripAndCanonical(t *testing.T) {
	for _, r := range []Request{
		request(t, Npm, map[string]string{"package.json": npmPackage, "package-lock.json": npmLock}),
		request(t, Pnpm, map[string]string{"pnpm-lock.yaml": pnpmLock}),
		request(t, Pnpm, map[string]string{"pnpm-lock.yaml": pnpmLock, "package.json": `{"name":"x","scripts":{"preinstall":"evil"},"packageManager":"pnpm@10.12.1"}`}),
		request(t, Go, map[string]string{"go.mod": goMod, "go.sum": goSum}),
	} {
		raw, err := r.Bytes()
		if err != nil {
			t.Fatalf("%s: %v", r.Manager, err)
		}
		parsed, err := Parse(raw)
		if err != nil || parsed.Digest() != r.Digest() {
			t.Fatalf("%s: parse %v", r.Manager, err)
		}
		extra := append(append([]byte(nil), raw[:len(raw)-1]...), []byte(`,"Extra":1}`)...)
		if _, err := Parse(extra); err == nil {
			t.Fatalf("%s: a frame with an unknown field parsed", r.Manager)
		}
		tampered := strings.Replace(string(raw), `"Version":"`+Version, `"Version":"superbench.payload-fetch.v0`, 1)
		if _, err := Parse([]byte(tampered)); err == nil {
			t.Fatalf("%s: another version parsed", r.Manager)
		}
	}
}

func TestPnpmManifestKeepsOnlyThePinnedPnpm(t *testing.T) {
	r := request(t, Pnpm, map[string]string{"pnpm-lock.yaml": pnpmLock, "package.json": `{"name":"x","scripts":{"preinstall":"evil"},"packageManager":"pnpm@10.12.1+sha512.` + strings.Repeat("ab", 64) + `"}`})
	if len(r.Files) != 2 || string(r.Files[1].Data) != `{"packageManager":"pnpm@10.12.1+sha512.`+strings.Repeat("ab", 64)+`"}`+"\n" {
		t.Fatalf("manifest = %q", r.Files[1].Data)
	}
	none := request(t, Pnpm, map[string]string{"pnpm-lock.yaml": pnpmLock, "package.json": `{"name":"x"}`})
	if len(none.Files) != 1 {
		t.Fatalf("a manifest without packageManager was kept: %d files", len(none.Files))
	}
	for _, pinned := range []string{`"pnpm@https://evil.example/pnpm.tgz"`, `"yarn@4.0.0"`, `"pnpm@latest"`, `7`} {
		_, err := Files(Pnpm, reader(map[string]string{"pnpm-lock.yaml": pnpmLock, "package.json": `{"packageManager":` + pinned + `}`}))
		if !errors.Is(err, ErrPolicy) {
			t.Fatalf("packageManager %s: %v", pinned, err)
		}
	}
	// The helper takes only the sanitized form, never a full manifest.
	r.Files[1].Data = []byte(`{"packageManager":"pnpm@10.12.1","scripts":{}}` + "\n")
	if r.Validate() == nil {
		t.Fatal("an unsanitized manifest validated")
	}
}

func TestAbsentFilesAreNothingToFetch(t *testing.T) {
	for m, files := range map[Manager]map[string]string{
		Npm:  {"package-lock.json": npmLock},
		Pnpm: {"package.json": `{}`},
		Go:   {"go.mod": goMod},
	} {
		if _, err := Files(m, reader(files)); !errors.Is(err, ErrAbsent) {
			t.Fatalf("%s: %v", m, err)
		}
	}
}

func TestNpmPolicy(t *testing.T) {
	ok := map[string]string{"package.json": npmPackage, "package-lock.json": npmLock}
	if _, err := Files(Npm, reader(ok)); err != nil {
		t.Fatal(err)
	}
	bundled := strings.Replace(npmLock, `}}}`, `},"node_modules/dep/node_modules/inner":{"version":"1.0.0","inBundle":true}}}`, 1)
	if _, err := Files(Npm, reader(map[string]string{"package.json": npmPackage, "package-lock.json": bundled})); err != nil {
		t.Fatalf("a bundled dependency: %v", err)
	}
	for name, lock := range map[string]string{
		"git":          strings.Replace(npmLock, `https://registry.npmjs.org/dep/-/dep-1.0.0.tgz`, `git+ssh://git@github.com/x/dep.git#abc`, 1),
		"file":         strings.Replace(npmLock, `https://registry.npmjs.org/dep/-/dep-1.0.0.tgz`, `file:../dep`, 1),
		"git-hosted":   strings.Replace(npmLock, `https://registry.npmjs.org/dep/-/dep-1.0.0.tgz`, `https://codeload.github.com/x/dep/tar.gz/abc`, 1),
		"no-hash":      strings.Replace(npmLock, `,"integrity":"sha512-AAAA"`, ``, 1),
		"link":         strings.Replace(npmLock, `"version":"1.0.0","resolved"`, `"link":true,"resolved"`, 1),
		"version-1":    strings.Replace(npmLock, `"lockfileVersion":3`, `"lockfileVersion":1`, 1),
		"not-json":     "{",
		"bad-hash":     strings.Replace(npmLock, `sha512-AAAA`, `md5-AAAA`, 1),
		"space-in-url": strings.Replace(npmLock, `dep-1.0.0.tgz`, `dep 1.0.0.tgz`, 1),
	} {
		_, err := Files(Npm, reader(map[string]string{"package.json": npmPackage, "package-lock.json": lock}))
		if !errors.Is(err, ErrPolicy) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	_, err := Files(Npm, reader(map[string]string{"package.json": `{"workspaces":["a"]}`, "package-lock.json": npmLock}))
	if !errors.Is(err, ErrPolicy) {
		t.Fatalf("workspaces: %v", err)
	}
}

func TestPnpmPolicy(t *testing.T) {
	if _, err := Files(Pnpm, reader(map[string]string{"pnpm-lock.yaml": pnpmLock})); err != nil {
		t.Fatal(err)
	}
	registry := `    resolution: {integrity: sha512-6FlzubTLZG3J2a/NVCAleEhjzq5oxgHyaCU9yYXvcLsvoVaHJq/s5xXI6/XXP6tz7R9xAOtHnSO/tXtF3WRTlA==}`
	for name, lock := range map[string]string{
		"git":          strings.Replace(pnpmLock, registry, `    resolution: {commit: abc, repo: https://github.com/x/y, type: git}`, 1),
		"directory":    strings.Replace(pnpmLock, registry, `    resolution: {directory: ../x, type: directory}`, 1),
		"block":        strings.Replace(pnpmLock, registry, "    resolution:\n      integrity: sha512-AAAA", 1),
		"quoted":       strings.Replace(pnpmLock, registry, `    'resolution': {integrity: sha512-AAAA}`, 1),
		"escaped":      strings.Replace(pnpmLock, registry, `    "r\x65solution": {integrity: sha512-AAAA}`, 1),
		"tab":          strings.Replace(pnpmLock, registry, "\tresolution: {integrity: sha512-AAAA}", 1),
		"anchor":       strings.Replace(pnpmLock, registry, registry+"\n    extra: &a {type: x}", 1),
		"alias":        strings.Replace(pnpmLock, registry, `    resolution: *a`, 1),
		"tag":          strings.Replace(pnpmLock, registry, registry+"\n    extra: !!str x", 1),
		"tarball-only": strings.Replace(pnpmLock, registry, `    resolution: {tarball: https://registry.example.com/x.tgz}`, 1),
		"git-hosted":   strings.Replace(pnpmLock, `https://registry.example.com/tar/-/tar-1.0.0.tgz`, `https://gitlab.com/x/y/-/archive/abc.tgz`, 1),
		"codeload":     strings.Replace(pnpmLock, `https://registry.example.com/tar/-/tar-1.0.0.tgz`, `https://codeload.github.com/x/y/tar.gz/abc`, 1),
		"file-dep":     strings.Replace(pnpmLock, `version: link:../b`, `version: file:../b`, 1),
		"github-short": strings.Replace(pnpmLock, `specifier: 2.1.3`, `specifier: github:x/ms`, 1),
		"flow-hidden":  strings.Replace(pnpmLock, registry, `    {resolution: {type: git}}`, 1),
		"no-version":   strings.Replace(pnpmLock, `lockfileVersion: '9.0'`, `lockfileVersion: '5.4'`, 1),
	} {
		_, err := Files(Pnpm, reader(map[string]string{"pnpm-lock.yaml": lock}))
		if !errors.Is(err, ErrPolicy) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestGoPolicy(t *testing.T) {
	if _, err := Files(Go, reader(map[string]string{"go.mod": goMod, "go.sum": goSum})); err != nil {
		t.Fatal(err)
	}
	for name, files := range map[string]map[string]string{
		"no-module": {"go.mod": "go 1.22\n", "go.sum": goSum},
		"bad-sum":   {"go.mod": goMod, "go.sum": "rm -rf /\n"},
	} {
		if _, err := Files(Go, reader(files)); !errors.Is(err, ErrPolicy) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestValidateRefusesShapeAndBounds(t *testing.T) {
	good := request(t, Npm, map[string]string{"package.json": npmPackage, "package-lock.json": npmLock})
	for name, change := range map[string]func(*Request){
		"manager":   func(r *Request) { r.Manager = "bun" },
		"order":     func(r *Request) { r.Files[0], r.Files[1] = r.Files[1], r.Files[0] },
		"extra":     func(r *Request) { r.Files = append(r.Files, File{Name: "x", Data: []byte("x")}) },
		"missing":   func(r *Request) { r.Files = r.Files[:1] },
		"empty":     func(r *Request) { r.Files[0].Data = nil },
		"large":     func(r *Request) { r.Files[0].Data = make([]byte, MaxManifest+1) },
		"scope":     func(r *Request) { r.Scope.ID = "x" },
		"policy":    func(r *Request) { r.PolicyDigest = "" },
		"name":      func(r *Request) { r.Files[0].Name = "../package.json" },
		"wrong-mgr": func(r *Request) { r.Manager = Go },
	} {
		r := good
		r.Files = append([]File(nil), good.Files...)
		change(&r)
		if r.Validate() == nil {
			t.Fatalf("%s validated", name)
		}
	}
}

func TestDigestIsContentIdentity(t *testing.T) {
	a := request(t, Npm, map[string]string{"package.json": npmPackage, "package-lock.json": npmLock})
	b := request(t, Npm, map[string]string{"package.json": npmPackage, "package-lock.json": npmLock})
	b.Scope.ID = strings.Repeat("d", 32)
	if a.Digest() != b.Digest() {
		t.Fatal("the same files on two benches have different digests")
	}
	c := request(t, Npm, map[string]string{"package.json": npmPackage, "package-lock.json": strings.Replace(npmLock, "AAAA", "AAAB", 1)})
	if a.Digest() == c.Digest() {
		t.Fatal("a changed lockfile kept its digest")
	}
	// Moving bytes between fields changes the digest (length-prefixed).
	if Digest(Npm, []File{{"ab", []byte("c")}}) == Digest(Npm, []File{{"a", []byte("bc")}}) {
		t.Fatal("field boundaries do not count")
	}
}

func TestResult(t *testing.T) {
	r := request(t, Go, map[string]string{"go.mod": goMod, "go.sum": goSum})
	raw, err := Result{Version: ResultVersion, Manager: Go, Digest: r.Digest(), Fetched: true}.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseResult(r, raw); err != nil || !got.Fetched {
		t.Fatalf("%v %v", got, err)
	}
	other, _ := Result{Version: ResultVersion, Manager: Go, Digest: strings.Repeat("e", 64)}.Bytes()
	if _, err := ParseResult(r, other); err == nil {
		t.Fatal("a result for another digest parsed")
	}
}

func TestPaths(t *testing.T) {
	if Root("relative") != "" || Path("/srv/d", "bun") != "" {
		t.Fatal("an invalid root or manager has a path")
	}
	if Path("/srv/d", Go) != "/srv/d/payload-store/go-mod" || Path("/srv/d", Pnpm) != "/srv/d/payload-store/pnpm" || Path("/srv/d", Npm) != "/srv/d/payload-store/npm" {
		t.Fatal("manager directories moved")
	}
	if GoProxy("/srv/d") != "file:///srv/d/payload-store/go-mod/cache/download,https://proxy.golang.org,direct" {
		t.Fatalf("GoProxy = %s", GoProxy("/srv/d"))
	}
}
