//go:build linux

package payloadexec

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadconfine"
)

var errCredentials = errors.New("managed payload credential drop refused")

// This leaf belongs only in the dedicated fixed helper immediately before exec,
// after policy/caller/scope/layout validation. It must never run in the daemon.
// AllThreadsSyscall refuses unsupported runtimes instead of falling back to a
// single-thread credential or capability change.
func dropCredentials(p Policy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if err := dropTo(p.PayloadUID, p.PayloadGID); err != nil {
		return err
	}
	return verifyDropped(p)
}

// dropTo is the one irreversible drop, to the payload account or to the
// store's cache account: no groups, no capabilities, no new privileges and
// the confinement filter, for this process and everything it starts.
func dropTo(uid, gid uint32) error {
	if os.Getuid() != 0 || os.Geteuid() != 0 || uid == 0 || gid == 0 {
		return errCredentials
	}
	runtime.LockOSThread()
	// The caller exits on any failure and execs on success; never unlock into a
	// different thread between the final proof and exec.
	prctl := func(option, value uintptr) error {
		_, _, errno := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, option, value, 0, 0, 0, 0)
		if errno != 0 {
			return errors.Join(errCredentials, errno)
		}
		return nil
	}
	if err := prctl(38, 1); err != nil { // PR_SET_NO_NEW_PRIVS
		return err
	}
	if err := prctl(8, 0); err != nil { // PR_SET_KEEPCAPS
		return err
	}
	if err := prctl(47, 4); err != nil { // PR_CAP_AMBIENT_CLEAR_ALL
		return err
	}
	raw, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil || len(raw) > 32 {
		return errors.Join(errCredentials, err)
	}
	last, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || last < 0 || last > 63 {
		return errors.Join(errCredentials, err)
	}
	for capability := 0; capability <= last; capability++ {
		if err := prctl(24, uintptr(capability)); err != nil { // PR_CAPBSET_DROP
			return err
		}
	}
	if err := syscall.Setgroups([]int{}); err != nil {
		return errors.Join(errCredentials, err)
	}
	if err := syscall.Setresgid(int(gid), int(gid), int(gid)); err != nil {
		return errors.Join(errCredentials, err)
	}
	if err := syscall.Setresuid(int(uid), int(uid), int(uid)); err != nil {
		return errors.Join(errCredentials, err)
	}
	header := struct{ Version, PID uint32 }{Version: 0x20080522}
	var data [2]struct{ Effective, Permitted, Inheritable uint32 }
	_, _, errno := syscall.AllThreadsSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&data[0])), 0)
	runtime.KeepAlive(header)
	runtime.KeepAlive(data)
	if errno != 0 {
		return errors.Join(errCredentials, errno)
	}
	// Every payload-uid process descends from here: Git observations, the
	// final exec and all their children inherit the filter, which refuses the
	// owner's project-ID and inherit-flag changes that would escape the quota.
	if err := payloadconfine.Install(); err != nil {
		return errors.Join(errCredentials, err)
	}
	return verifyDroppedTo(uid, gid)
}

func verifyDropped(p Policy) error {
	return verifyDroppedTo(p.PayloadUID, p.PayloadGID)
}

func verifyDroppedTo(uid, gid uint32) error {
	if uint32(os.Getuid()) != uid || uint32(os.Geteuid()) != uid || uint32(os.Getgid()) != gid || uint32(os.Getegid()) != gid {
		return errCredentials
	}
	groups, err := syscall.Getgroups()
	if err != nil || len(groups) != 0 {
		return errors.Join(errCredentials, err)
	}
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil || len(raw) > 64<<10 {
		return errors.Join(errCredentials, err)
	}
	wanted := map[string]string{"Uid:": fmt.Sprintf("%d %d %d %d", uid, uid, uid, uid), "Gid:": fmt.Sprintf("%d %d %d %d", gid, gid, gid, gid), "Groups:": "", "CapInh:": "0000000000000000", "CapPrm:": "0000000000000000", "CapEff:": "0000000000000000", "CapBnd:": "0000000000000000", "CapAmb:": "0000000000000000", "NoNewPrivs:": "1", "Seccomp:": "2"}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, _ := strings.Cut(line, "\t")
		want, check := wanted[key]
		if check {
			if seen[key] || strings.Join(strings.Fields(value), " ") != want {
				return errCredentials
			}
			seen[key] = true
		}
	}
	if len(seen) != len(wanted) {
		return errCredentials
	}
	return nil
}
