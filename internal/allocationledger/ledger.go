// Package allocationledger owns the durable quota allocation format and replay guards.
package allocationledger

import (
	"encoding/json"
	"errors"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/quotapolicy"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var Key = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
var volumePattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type Ledger struct {
	FormatVersion  int      `json:",omitempty"`
	FilesystemUUID string   `json:",omitempty"`
	VolumeID       string   `json:",omitempty"`
	Binding        *Binding `json:",omitempty"`
	Root           string
	Next           uint32
	Fresh          map[string]uint32 `json:",omitempty"`
	Assignments    map[string]quotapolicy.Assignment
	// Retired holds, in order, the retired Fresh projects of keys that have a
	// later generation. Each stays permanent evidence: its project ID is never
	// assigned again, and its row moved here only when the next generation of
	// the same key was allocated. It requires format 4.
	Retired []RetiredBench `json:",omitempty"`
}

// RetiredBench is an earlier generation's retired Fresh project under a key.
type RetiredBench struct {
	Name      string
	ProjectID uint32
}

// FormatGenerations is the ledger format that holds earlier generations.
const FormatGenerations = 4

type Binding struct {
	OperationJournal                                      string `json:",omitempty"`
	OwnerUID, OwnerGID                                    int
	BenchBytes, StoreBytes, MirrorBytes, ReserveBytes     uint64
	BenchInodes, StoreInodes, MirrorInodes, ReserveInodes uint64
	// The payload store's caps are optional policy, never pinned in the
	// ledger's header: adding them to a running host's policy changes no
	// binding or operation authority. Its own row pins them once allocated.
	PayloadStoreBytes, PayloadStoreInodes uint64 `json:"-"`
}

// PayloadStoreProject is the payload store's fixed quota project.
const PayloadStoreProject = 102

// Shared is a fixed shared allocation's place and caps under a policy.
type Shared struct {
	Path          string
	ProjectID     uint32
	Bytes, Inodes uint64
}

// SharedAllocation is one of the fixed shared allocations: the daemon's
// store (project 100), the mirrors (101) and, when the policy sets its
// budget, the payload store (102).
func SharedAllocation(root, name string, b Binding) (Shared, error) {
	switch name {
	case "store":
		return Shared{filepath.Join(root, "store"), 100, b.StoreBytes, b.StoreInodes}, nil
	case "mirrors":
		return Shared{filepath.Join(root, "mirrors"), 101, b.MirrorBytes, b.MirrorInodes}, nil
	case "payload-store":
		if b.PayloadStoreBytes == 0 {
			return Shared{}, errors.New("the host policy sets no payload store budget (PayloadStoreBytes, PayloadStoreInodes)")
		}
		return Shared{filepath.Join(root, "payload-store"), PayloadStoreProject, b.PayloadStoreBytes, b.PayloadStoreInodes}, nil
	}
	return Shared{}, errors.New("unknown shared resource")
}

// ValidPayloadStore checks the payload store's optional caps: both zero (no
// store), or positive whole KiB at most 1 PiB and an inode count at most 2^40.
func (b Binding) ValidPayloadStore() error {
	if (b.PayloadStoreBytes == 0) != (b.PayloadStoreInodes == 0) {
		return errors.New("the payload store needs both PayloadStoreBytes and PayloadStoreInodes, or neither")
	}
	if b.PayloadStoreBytes != 0 && (b.PayloadStoreBytes < 1024 || b.PayloadStoreBytes%1024 != 0 || b.PayloadStoreBytes > 1<<50 || b.PayloadStoreInodes > 1<<40) {
		return errors.New("payload store budgets must be positive whole KiB, at most 1 PiB, and at most 2^40 inodes")
	}
	return nil
}

func (l Ledger) FreshBench(key string) bool {
	_, exists := l.Fresh["bench:"+key]
	return exists
}

func (l Ledger) Filesystem() string {
	if l.FormatVersion >= 2 {
		return l.FilesystemUUID
	}
	return l.VolumeID
}

func (l Ledger) Header(expected Binding, upgrading bool) error {
	if l.FormatVersion < 3 && len(l.Fresh) != 0 || l.FormatVersion != FormatGenerations && len(l.Retired) != 0 {
		return errors.New("fresh markers require quota ledger format 3, and earlier generations format 4")
	}
	switch l.FormatVersion {
	case 0:
		if expected.OperationJournal != "" {
			return errors.New("indexed operation policy requires a bound v2 ledger")
		}
		if l.VolumeID == "" || l.FilesystemUUID != "" || l.Binding != nil {
			return errors.New("invalid legacy ledger identity")
		}
	case 2, 3, FormatGenerations:
		if l.VolumeID != "" || !volumePattern.MatchString(l.FilesystemUUID) || l.Binding == nil {
			return errors.New("invalid quota ledger identity or policy binding")
		}
		actual, expected := *l.Binding, expected
		actual.PayloadStoreBytes, actual.PayloadStoreInodes = 0, 0
		expected.PayloadStoreBytes, expected.PayloadStoreInodes = 0, 0
		if upgrading {
			actual.BenchInodes, actual.StoreInodes, actual.MirrorInodes, actual.ReserveInodes = 0, 0, 0, 0
			expected.BenchInodes, expected.StoreInodes, expected.MirrorInodes, expected.ReserveInodes = 0, 0, 0, 0
		}
		if actual != expected {
			return errors.New("quota policy differs from the pinned ledger; explicit migration required")
		}
	default:
		return errors.New("unsupported quota ledger format")
	}
	return nil
}

func (l *Ledger) Bind(binding Binding) {
	identity := l.Filesystem()
	if l.FormatVersion < 2 {
		l.FormatVersion = 2
	}
	l.FilesystemUUID, l.VolumeID = identity, ""
	l.Binding = &binding
}

func (l Ledger) Validate(root string, p Binding, upgrading bool) error {
	if e := l.Header(p, upgrading); e != nil {
		return e
	}
	if l.Root != root || l.Assignments == nil || l.Next < 10000 {
		return errors.New("privileged ledger conflicts with policy")
	}
	seen := map[uint32]bool{}
	for name, a := range l.Assignments {
		var path string
		var bytes, inodes uint64
		switch name {
		case "store", "mirrors", "payload-store":
			shared, err := SharedAllocation(root, name, p)
			if err != nil || a.ProjectID != shared.ProjectID {
				return errors.New("invalid shared project, or a shared allocation the policy has no budget for")
			}
			path, bytes, inodes = shared.Path, shared.Bytes, shared.Inodes
		default:
			if len(name) < 7 || name[:6] != "bench:" || !Key.MatchString(name[6:]) || a.ProjectID < 10000 || a.ProjectID >= l.Next {
				return errors.New("invalid bench allocation")
			}
			path = filepath.Join(root, "benches", name[6:])
			bytes = p.BenchBytes
			if l.FormatVersion >= 2 && a.Bytes != 0 {
				if a.Bytes < 1024 || a.Bytes%1024 != 0 || a.Bytes > p.BenchBytes {
					return errors.New("bench allocation exceeds pinned quota ceiling")
				}
				bytes = a.Bytes
			}
			inodes = p.BenchInodes
			if a.Bytes == 0 {
				bytes = 0
				inodes = 0
			} // A zero-byte bench assignment is a permanent retired ID.
		}
		if seen[a.ProjectID] || a.Path != path || a.Bytes != bytes || (!upgrading || a.Bytes == 0) && a.Inodes != inodes {
			return errors.New("ledger allocation conflicts with policy; explicit migration required")
		}
		seen[a.ProjectID] = true
	}
	for name, id := range l.Fresh {
		a, ok := l.Assignments[name]
		if l.FormatVersion < 3 || !strings.HasPrefix(name, "bench:") || !ok || a.ProjectID != id {
			return errors.New("invalid fresh allocation marker")
		}
	}
	// An earlier generation's project is in the bench range, unique among every
	// project, and older than its key's current Fresh generation, a validated
	// bench row whose ID is below Next.
	for _, r := range l.Retired {
		current, ok := l.Assignments[r.Name]
		if r.ProjectID < 10000 || seen[r.ProjectID] || !ok || current.ProjectID <= r.ProjectID || l.Fresh[r.Name] != current.ProjectID {
			return errors.New("invalid earlier bench generation")
		}
		seen[r.ProjectID] = true
	}
	return nil
}

// Succeed retires name's current Fresh project, previous, to make way for the
// key's next generation: the row must be exactly previous's tombstone (zero
// caps at path) with its Fresh marker. The tombstone moves to Retired, never
// to be assigned again, and the caller saves the next generation's row with
// it. The caller's maps are not changed.
func (l *Ledger) Succeed(name, path string, previous uint32) error {
	current, ok := l.Assignments[name]
	if !ok || previous < 10000 || current != (quotapolicy.Assignment{Path: path, ProjectID: previous}) || l.Fresh[name] != previous {
		return errors.New("the previous generation is not this key's retired Fresh project")
	}
	assignments, fresh := maps.Clone(l.Assignments), maps.Clone(l.Fresh)
	delete(assignments, name)
	delete(fresh, name)
	l.Assignments, l.Fresh = assignments, fresh
	l.Retired = append(slices.Clone(l.Retired), RetiredBench{Name: name, ProjectID: previous})
	l.FormatVersion = FormatGenerations
	return nil
}

// Bound reports a bound v2 ledger: format 2, 3 or 4.
func (l Ledger) Bound() bool {
	return l.FormatVersion == 2 || l.FormatVersion == 3 || l.FormatVersion == FormatGenerations
}

func Save(dir, path string, v any) error {
	raw, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, "ledger-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(raw); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	d, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}

func (p Binding) Request(kind string, size uint64) error {
	if size != 0 && (kind != "bench" || size < 1024 || size%1024 != 0 || size > p.BenchBytes) {
		return errors.New("requested bench quota must be whole KiB within the root policy ceiling")
	}
	return nil
}
