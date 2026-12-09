package allocationledger

import (
	"encoding/json"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/quotapolicy"
)

func withStore() (Ledger, Binding) {
	b := binding
	pinned := b // as the ledger file holds it: no payload store caps
	l := Ledger{FormatVersion: 3, FilesystemUUID: "11111111-1111-1111-1111-111111111111", Binding: &pinned, Root: "/bench", Next: 10000,
		Assignments: map[string]quotapolicy.Assignment{"payload-store": {Path: "/bench/payload-store", ProjectID: PayloadStoreProject, Bytes: 32 << 20, Inodes: 4096}}}
	b.PayloadStoreBytes, b.PayloadStoreInodes = 32<<20, 4096
	return l, b
}

func TestPayloadStoreRowIsPinnedByItsPolicyCaps(t *testing.T) {
	l, b := withStore()
	if err := l.Validate("/bench", b, false); err != nil {
		t.Fatalf("payload store row: %v", err)
	}
	for name, change := range map[string]func(*Binding, *Ledger){
		"no budget":      func(b *Binding, _ *Ledger) { b.PayloadStoreBytes, b.PayloadStoreInodes = 0, 0 },
		"changed bytes":  func(b *Binding, _ *Ledger) { b.PayloadStoreBytes = 64 << 20 },
		"changed inodes": func(b *Binding, _ *Ledger) { b.PayloadStoreInodes = 1 },
		"another project": func(_ *Binding, l *Ledger) {
			l.Assignments["payload-store"] = quotapolicy.Assignment{Path: "/bench/payload-store", ProjectID: 103, Bytes: 32 << 20, Inodes: 4096}
		},
		"another path": func(_ *Binding, l *Ledger) {
			l.Assignments["payload-store"] = quotapolicy.Assignment{Path: "/bench/store", ProjectID: PayloadStoreProject, Bytes: 32 << 20, Inodes: 4096}
		},
		"store's project": func(_ *Binding, l *Ledger) {
			l.Assignments["payload-store"] = quotapolicy.Assignment{Path: "/bench/payload-store", ProjectID: 100, Bytes: 32 << 20, Inodes: 4096}
		},
	} {
		l, b := withStore()
		change(&b, &l)
		if l.Validate("/bench", b, false) == nil {
			t.Fatalf("%s validated", name)
		}
	}
}

// Adding the payload store's caps to a running host's policy must not change
// the pinned header or the operation authority derived from it.
func TestPayloadStoreCapsAreOutsideThePinnedBinding(t *testing.T) {
	l, b := withStore()
	if err := l.Header(b, false); err != nil {
		t.Fatalf("header with payload store caps: %v", err)
	}
	if err := l.Header(binding, false); err != nil {
		t.Fatalf("header without them: %v", err)
	}
	raw, err := json.Marshal(b)
	if err != nil || strings.Contains(string(raw), "PayloadStore") {
		t.Fatalf("binding JSON %s %v", raw, err)
	}
	changed := b
	changed.StoreBytes++
	if l.Header(changed, false) == nil {
		t.Fatal("a changed pinned cap passed the header")
	}
}

func TestSharedAllocationsAndPayloadStoreBudget(t *testing.T) {
	b := binding
	for name, want := range map[string]Shared{"store": {"/r/store", 100, b.StoreBytes, b.StoreInodes}, "mirrors": {"/r/mirrors", 101, b.MirrorBytes, b.MirrorInodes}} {
		if got, err := SharedAllocation("/r", name, b); err != nil || got != want {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
	for _, name := range []string{"payload-store", "benches", ""} {
		if _, err := SharedAllocation("/r", name, b); err == nil {
			t.Fatalf("%s without a budget allocated", name)
		}
	}
	if b.ValidPayloadStore() != nil {
		t.Fatal("no payload store is valid")
	}
	b.PayloadStoreBytes, b.PayloadStoreInodes = 1<<30, 1<<20
	if got, err := SharedAllocation("/r", "payload-store", b); err != nil || got != (Shared{"/r/payload-store", PayloadStoreProject, 1 << 30, 1 << 20}) || b.ValidPayloadStore() != nil {
		t.Fatalf("payload store %+v %v", got, err)
	}
	for _, caps := range [][2]uint64{{1 << 30, 0}, {0, 1}, {1025, 1}, {1 << 60, 1}, {1 << 30, 1<<40 + 1}} {
		c := binding
		c.PayloadStoreBytes, c.PayloadStoreInodes = caps[0], caps[1]
		if c.ValidPayloadStore() == nil {
			t.Fatalf("caps %v validated", caps)
		}
	}
}
