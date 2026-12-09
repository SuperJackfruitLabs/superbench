package payloadstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ErrPolicy is a lockfile the store does not take; its message says why. The
// member then installs from its own per-bench cache, online.
var ErrPolicy = errors.New("the store does not take this lockfile")

// ErrAbsent is a manager with nothing to fetch for a member.
var ErrAbsent = errors.New("no committed lockfile for this manager")

type refusal string

func (r refusal) Error() string        { return string(r) }
func (r refusal) Is(target error) bool { return target == ErrPolicy }

func refuse(reason string) error { return refusal(reason) }

// Check is the fixed policy the helper enforces before any fetch, and the
// daemon applies first to say why it falls back. Only registry packages pinned
// by integrity hashes enter the store: no Git, file, directory or workspace
// link a fetch would have to build or read, so no repository code runs.
func Check(m Manager, files []File) error {
	switch m {
	case Npm:
		if err := checkPackage(files[0].Data); err != nil {
			return err
		}
		return checkNpmLock(files[1].Data)
	case Pnpm:
		if len(files) == 2 {
			if _, err := sanitizedManifest(files[1].Data, true); err != nil {
				return err
			}
		}
		return checkPnpmLock(files[0].Data)
	case Go:
		return checkGo(files[0].Data, files[1].Data)
	}
	return ErrRequest
}

// Files builds a manager's request files from committed content: read returns
// a file's bytes and whether the commit has it. For pnpm only package.json's
// packageManager is kept, so the fetch runs the pnpm the repository pins and
// reads nothing else of the manifest. ErrAbsent means nothing to fetch.
func Files(m Manager, read func(name string) ([]byte, bool, error)) ([]File, error) {
	required, optional := names(m)
	if required == nil {
		return nil, ErrRequest
	}
	var files []File
	for _, name := range required {
		raw, present, err := read(name)
		if err != nil {
			return nil, err
		}
		if !present {
			return nil, ErrAbsent
		}
		if len(raw) == 0 || len(raw) > limit(name) {
			return nil, refuse(name + " is empty or larger than the store takes")
		}
		files = append(files, File{Name: name, Data: raw})
	}
	if optional != "" {
		raw, present, err := read(optional)
		if err != nil {
			return nil, err
		}
		if present {
			manifest, err := sanitizedManifest(raw, false)
			if err != nil {
				return nil, err
			}
			if manifest != nil {
				files = append(files, File{Name: optional, Data: manifest})
			}
		}
	}
	if err := ValidFiles(m, files); err != nil {
		if errors.Is(err, ErrPolicy) {
			return nil, err
		}
		return nil, refuse("the committed files are outside the store's bounds")
	}
	return files, nil
}

var pnpmManager = regexp.MustCompile(`^pnpm@[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,6}(-[0-9A-Za-z.-]{1,64})?(\+sha(1|224|256|384|512)\.[0-9a-f]{40,128})?$`)

// sanitizedManifest is {"packageManager":"pnpm@X.Y.Z"} for a manifest that
// pins a released pnpm, nil for one that pins nothing, and a refusal for one
// that pins anything else (a URL, another manager). Exact requires raw to be
// that sanitized form already, as the helper receives it.
func sanitizedManifest(raw []byte, exact bool) ([]byte, error) {
	var manifest map[string]json.RawMessage
	if len(raw) > MaxManifest || !utf8.Valid(raw) || json.Unmarshal(raw, &manifest) != nil || manifest == nil {
		return nil, refuse("package.json is not a JSON object")
	}
	field, ok := manifest["packageManager"]
	if !ok {
		if exact {
			return nil, ErrRequest
		}
		return nil, nil
	}
	var pinned string
	if json.Unmarshal(field, &pinned) != nil || !pnpmManager.MatchString(pinned) {
		return nil, refuse("package.json's packageManager is not a released pnpm")
	}
	out, err := json.Marshal(struct {
		PackageManager string `json:"packageManager"`
	}{pinned})
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	if exact && !bytes.Equal(out, raw) {
		return nil, ErrRequest
	}
	return out, nil
}

func checkPackage(raw []byte) error {
	var manifest map[string]json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &manifest) != nil || manifest == nil {
		return refuse("package.json is not a JSON object")
	}
	if _, ok := manifest["workspaces"]; ok {
		return refuse("package.json declares npm workspaces, whose packages are not in the lockfile alone")
	}
	return nil
}

var integrity = regexp.MustCompile(`^(sha1|sha256|sha384|sha512)-[A-Za-z0-9+/]+={0,2}$`)

// gitHosted names hosts whose tarballs package managers treat as Git
// dependencies, which they may build (run prepare) while fetching.
func gitHosted(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return true
	}
	switch strings.ToLower(u.Hostname()) {
	case "codeload.github.com", "github.com", "gitlab.com", "bitbucket.org", "gist.github.com":
		return true
	}
	return false
}

func checkNpmLock(raw []byte) error {
	var lock struct {
		LockfileVersion json.Number                `json:"lockfileVersion"`
		Packages        map[string]json.RawMessage `json:"packages"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if !utf8.Valid(raw) || dec.Decode(&lock) != nil {
		return refuse("package-lock.json is not valid JSON")
	}
	if lock.LockfileVersion != "2" && lock.LockfileVersion != "3" || lock.Packages == nil {
		return refuse("package-lock.json is not lockfile version 2 or 3")
	}
	for path, entry := range lock.Packages {
		if path == "" {
			continue
		}
		var p struct {
			Resolved  *string `json:"resolved"`
			Integrity *string `json:"integrity"`
			Link      bool    `json:"link"`
			InBundle  bool    `json:"inBundle"`
		}
		if json.Unmarshal(entry, &p) != nil {
			return refuse("package-lock.json has a malformed package entry")
		}
		if p.Link {
			return refuse("package-lock.json links a local package")
		}
		if p.InBundle && p.Resolved == nil {
			continue // shipped inside its parent's checked tarball
		}
		if p.Resolved == nil || p.Integrity == nil || !integrity.MatchString(*p.Integrity) {
			return refuse("package-lock.json has a package without a registry tarball and integrity hash")
		}
		resolved := *p.Resolved
		if !strings.HasPrefix(resolved, "https://") && !strings.HasPrefix(resolved, "http://") || strings.ContainsAny(resolved, " \t\r\n\\") || gitHosted(resolved) {
			return refuse("package-lock.json has a Git, file or Git-hosted dependency")
		}
	}
	return nil
}

var pnpmVersion = regexp.MustCompile(`^lockfileVersion: '(6\.0|6\.1|9\.0)'$`)
var pnpmResolution = regexp.MustCompile(`^ +resolution: \{integrity: (sha1|sha256|sha384|sha512)-[A-Za-z0-9+/]+={0,2}(, tarball: (https?://[A-Za-z0-9._~:/?#@!$&()*+;=%-]+))?\}$`)
var yamlAnchorOrTag = regexp.MustCompile(`(^|[ \[{,:?-])[&!][^ ]`)

// pnpmRefused matches what no store lockfile line may hold: Git, file and
// directory dependencies and Git-hosted tarballs, which pnpm would clone,
// read from the host or build while fetching.
var pnpmRefused = regexp.MustCompile(`(^|[\s'"{\[,])(git\+|git:|github:|gitlab:|bitbucket:|gist:|file:|directory:|commit:|repo:)|type: (git|directory)|codeload\.`)

// checkPnpmLock is a conservative line check, not a YAML parser: every line
// naming a resolution must be the registry form pnpm writes, and anything
// that could make a YAML parser read a line differently (escapes, tabs,
// anchors, aliases, tags) refuses. A lockfile that only looks unusual falls
// back to the bench's own cache; none can reach the store unchecked.
func checkPnpmLock(raw []byte) error {
	if !utf8.Valid(raw) || bytes.ContainsAny(raw, "\\\t\r\x00") {
		return refuse("pnpm-lock.yaml holds escapes or control characters")
	}
	versioned := false
	for _, line := range strings.Split(string(raw), "\n") {
		if pnpmVersion.MatchString(line) {
			versioned = true
			continue
		}
		if pnpmRefused.MatchString(line) {
			return refuse("pnpm-lock.yaml has a Git, file, directory or Git-hosted dependency")
		}
		if yamlAnchorOrTag.MatchString(line) {
			return refuse("pnpm-lock.yaml uses YAML anchors, aliases or tags")
		}
		if strings.Contains(line, "resolution") {
			match := pnpmResolution.FindStringSubmatch(line)
			if match == nil || match[3] != "" && gitHosted(match[3]) {
				return refuse("pnpm-lock.yaml has a package without a registry integrity hash")
			}
		}
	}
	if !versioned {
		return refuse("pnpm-lock.yaml is not lockfile version 6 or 9")
	}
	return nil
}

var goSumLine = regexp.MustCompile(`^[^\s]+ [^\s]+ h1:[A-Za-z0-9+/]+={0,2}$`)

func checkGo(mod, sum []byte) error {
	if !utf8.Valid(mod) || !utf8.Valid(sum) || bytes.IndexByte(mod, 0) >= 0 {
		return refuse("go.mod or go.sum is not text")
	}
	module := false
	for _, line := range strings.Split(string(mod), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "module ") {
			module = true
		}
	}
	if !module {
		return refuse("go.mod names no module")
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(sum), "\n"), "\n") {
		if !goSumLine.MatchString(line) {
			return refuse("go.sum has a line that is not a module hash")
		}
	}
	return nil
}
