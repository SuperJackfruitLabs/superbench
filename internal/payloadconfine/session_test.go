package payloadconfine

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"
)

func runSession(t *testing.T, prog []Instruction, data [64]byte) uint32 {
	t.Helper()
	var acc uint32
	for pc := 0; pc < len(prog); pc++ {
		i := prog[pc]
		switch i.Code {
		case ldAbs:
			acc = binary.LittleEndian.Uint32(data[i.K:])
		case jeqK, jgeK, jsetK:
			taken := i.Code == jeqK && acc == i.K || i.Code == jgeK && acc >= i.K || i.Code == jsetK && acc&i.K != 0
			if taken {
				pc += int(i.Jt)
			} else {
				pc += int(i.Jf)
			}
		case aluAndK:
			acc &= i.K
		case retK:
			return i.K
		default:
			t.Fatalf("unexpected opcode %#x", i.Code)
		}
	}
	t.Fatal("program fell off its end")
	return 0
}

func TestSessionProgramRefusesUserNamespaces(t *testing.T) {
	const newUser, newNS, thread = 0x10000000, 0x00020000, 0x00010000
	for _, a := range []Arch{AMD64, ARM64} {
		n := sessionNumbers[a.Audit]
		prog := SessionProgram(a)
		for name, c := range map[string]struct {
			data [64]byte
			want uint32
		}{
			"clone thread":      {call(a.Audit, n.clone, thread), RetAllow},
			"clone fork":        {call(a.Audit, n.clone, 17), RetAllow},
			"clone new user":    {call(a.Audit, n.clone, newUser|17), RetErrnoEPERM},
			"unshare new ns":    {call(a.Audit, n.unshare, newNS), RetAllow},
			"unshare new user":  {call(a.Audit, n.unshare, newUser|newNS), RetErrnoEPERM},
			"unshare high bits": {call(a.Audit, n.unshare, 1<<40|newUser), RetErrnoEPERM},
			"setns":             {call(a.Audit, n.setns, 3, 0), RetErrnoEPERM},
			"clone3":            {call(a.Audit, n.clone3, 0, 88), RetErrnoENOSYS},
			"read":              {call(a.Audit, 0, 0), RetAllow},
			"foreign arch":      {call(0x40000003, n.unshare, newUser), RetKillProcess},
		} {
			if got := runSession(t, prog, c.data); got != c.want {
				t.Errorf("%#x %s: %#x, want %#x", a.Audit, name, got, c.want)
			}
		}
	}
	if got := runSession(t, SessionProgram(AMD64), call(AMD64.Audit, x32Bit|272, 0x10000000)); got != RetKillProcess {
		t.Errorf("x32 unshare: %#x", got)
	}
	if SessionProgram(Arch{Audit: 1}) != nil {
		t.Error("unknown architecture got a session filter")
	}
}

// FR-SB-4: a writer's session filter is byte for byte what it was before
// watchers refused Unix sockets (digests taken at 4006fb1), and the read
// filter is that filter with the socket rule added.
func TestWriterSessionFilterUnchanged(t *testing.T) {
	digest := func(prog []Instruction) string {
		h := sha256.New()
		for _, i := range prog {
			_ = binary.Write(h, binary.LittleEndian, i)
		}
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	for a, want := range map[Arch]string{
		AMD64: "1432991e8a12590d7838a5162ec7f8b167ed874b3728d8cd36ab1fcd725d4699",
		ARM64: "a693a720124a73e602b23ed9ffb61515b176a724385b5b71ca6f956ec251d974",
	} {
		if got := digest(SessionProgram(a)); got != want {
			t.Errorf("%#x writer session filter changed: %s", a.Audit, got)
		}
		if read := ReadSessionProgram(a); slices.Equal(read, SessionProgram(a)) || len(read) <= len(SessionProgram(a)) {
			t.Errorf("%#x read session filter adds nothing", a.Audit)
		}
	}
}

// A watcher's session cannot create an AF_UNIX socket, so it connects to no
// socket file (a writer's in the bench, or one under /run); every other
// domain, socketpair and all the session rules are as for a writer.
func TestReadSessionProgramRefusesUnixSockets(t *testing.T) {
	const unix, inet, inet6, netlink, vsock = 1, 2, 10, 16, 40
	const stream, dgram, seqpacket, nonblock, cloexec = 1, 2, 5, 0x800, 0x80000
	socketNr := map[uint32]uint32{AMD64.Audit: 41, ARM64.Audit: 198}
	socketpairNr := map[uint32]uint32{AMD64.Audit: 53, ARM64.Audit: 199}
	for _, a := range []Arch{AMD64, ARM64} {
		n, socket, pair := sessionNumbers[a.Audit], socketNr[a.Audit], socketpairNr[a.Audit]
		read, write := ReadSessionProgram(a), SessionProgram(a)
		for name, c := range map[string]struct {
			data        [64]byte
			read, write uint32
		}{
			"socket unix":          {call(a.Audit, socket, unix, 1), RetErrnoEPERM, RetAllow},
			"socket unix cloexec":  {call(a.Audit, socket, unix, 1|0x80000), RetErrnoEPERM, RetAllow},
			"socket unix high":     {call(a.Audit, socket, 1<<40|unix, 1), RetErrnoEPERM, RetAllow},
			"socket inet":          {call(a.Audit, socket, inet, 1), RetAllow, RetAllow},
			"socket inet6":         {call(a.Audit, socket, inet6, 2), RetAllow, RetAllow},
			"socket netlink":       {call(a.Audit, socket, netlink, 3), RetAllow, RetAllow},
			"socket vsock":         {call(a.Audit, socket, vsock, stream), RetErrnoEPERM, RetAllow},
			"socketpair stream":    {call(a.Audit, pair, unix, stream), RetAllow, RetAllow},
			"socketpair stream nb": {call(a.Audit, pair, unix, stream|nonblock|cloexec), RetAllow, RetAllow},
			"socketpair dgram":     {call(a.Audit, pair, unix, dgram), RetErrnoEPERM, RetAllow},
			"socketpair dgram nb":  {call(a.Audit, pair, unix, dgram|cloexec), RetErrnoEPERM, RetAllow},
			"socketpair seqpacket": {call(a.Audit, pair, unix, seqpacket), RetErrnoEPERM, RetAllow},
			"socketpair type high": {call(a.Audit, pair, unix, stream|0x10000), RetErrnoEPERM, RetAllow},
			"socketpair inet":      {call(a.Audit, pair, inet, stream), RetErrnoEPERM, RetAllow},
			"setns":                {call(a.Audit, n.setns, 3, 0), RetErrnoEPERM, RetErrnoEPERM},
			"unshare new user":     {call(a.Audit, n.unshare, 0x10000000), RetErrnoEPERM, RetErrnoEPERM},
			"clone3":               {call(a.Audit, n.clone3, 0, 88), RetErrnoENOSYS, RetErrnoENOSYS},
			"read":                 {call(a.Audit, 0, 0), RetAllow, RetAllow},
			"foreign arch socket":  {call(0x40000003, socket, unix), RetKillProcess, RetKillProcess},
		} {
			if got := runSession(t, read, c.data); got != c.read {
				t.Errorf("%#x read %s: %#x, want %#x", a.Audit, name, got, c.read)
			}
			if got := runSession(t, write, c.data); got != c.write {
				t.Errorf("%#x write %s: %#x, want %#x", a.Audit, name, got, c.write)
			}
		}
	}
	if got := runSession(t, ReadSessionProgram(AMD64), call(AMD64.Audit, x32Bit|41, 1)); got != RetKillProcess {
		t.Errorf("x32 socket: %#x", got)
	}
	if ReadSessionProgram(Arch{Audit: 1}) != nil {
		t.Error("unknown architecture got a read session filter")
	}
}
