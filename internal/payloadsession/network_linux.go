//go:build linux

package payloadsession

import (
	"errors"
	"strings"
	"syscall"
	"unsafe"
)

// isolateNetwork gives the calling thread, which Enter has locked, a network
// namespace of its own with loopback up and nothing else, and PID 1 is forked
// from this thread into it. A watcher then reaches no listener on the host's
// loopback and no abstract Unix socket (both belong to a network namespace),
// not even a writer's on its own bench. The session's pipes, PTY and control
// socket were opened before and are unaffected. The payload cannot leave: it
// has no capability, and the session filter refuses setns and new user
// namespaces.
func isolateNetwork() error {
	before, err := threadNetwork()
	if err != nil {
		return err
	}
	if err := syscall.Unshare(syscall.CLONE_NEWNET); err != nil {
		return errors.Join(ErrSession, err)
	}
	if after, err := threadNetwork(); err != nil || after == before {
		return errors.Join(ErrSession, err)
	}
	if err := loopbackUp(); err != nil {
		return err
	}
	links, err := networkLinks()
	if err != nil {
		return err
	}
	return onlyLoopbackUp(links)
}

// threadNetwork identifies this thread's network namespace: namespaces are
// per thread, so never /proc/self, which is the process's main thread.
func threadNetwork() ([2]uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat("/proc/thread-self/ns/net", &st); err != nil {
		return [2]uint64{}, errors.Join(ErrSession, err)
	}
	return [2]uint64{st.Dev, st.Ino}, nil
}

// ifreqFlags is struct ifreq with its ifr_flags member, 40 bytes on the
// shipped architectures.
type ifreqFlags struct {
	name  [syscall.IFNAMSIZ]byte
	flags uint16
	_     [22]byte
}

// loopbackUp sets IFF_UP on lo in the calling thread's network namespace.
func loopbackUp() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return errors.Join(ErrSession, err)
	}
	defer syscall.Close(fd)
	var req ifreqFlags
	copy(req.name[:], "lo")
	for _, op := range []uintptr{syscall.SIOCGIFFLAGS, syscall.SIOCSIFFLAGS} {
		if op == syscall.SIOCSIFFLAGS {
			req.flags |= syscall.IFF_UP
		}
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), op, uintptr(unsafe.Pointer(&req))); errno != 0 {
			return errors.Join(ErrSession, errno)
		}
	}
	return nil
}

// networkLinks lists the calling thread's network namespace's links and
// their flags, over rtnetlink.
func networkLinks() (map[string]uint32, error) {
	rib, err := syscall.NetlinkRIB(syscall.RTM_GETLINK, syscall.AF_UNSPEC)
	if err != nil {
		return nil, errors.Join(ErrSession, err)
	}
	messages, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return nil, errors.Join(ErrSession, err)
	}
	links := map[string]uint32{}
	for i := range messages {
		m := &messages[i]
		if m.Header.Type != syscall.RTM_NEWLINK {
			continue
		}
		if len(m.Data) < syscall.SizeofIfInfomsg {
			return nil, ErrSession
		}
		info := (*syscall.IfInfomsg)(unsafe.Pointer(&m.Data[0]))
		attrs, err := syscall.ParseNetlinkRouteAttr(m)
		if err != nil {
			return nil, errors.Join(ErrSession, err)
		}
		for _, a := range attrs {
			if a.Attr.Type == syscall.IFLA_IFNAME {
				links[strings.TrimRight(string(a.Value), "\x00")] = info.Flags
			}
		}
	}
	return links, nil
}

// onlyLoopbackUp: lo is a loopback and up, and no other link is up. A new
// namespace has only lo, plus a down fallback device for each tunnel module
// the host has loaded (sit0, tunl0, ...), which the payload, with no
// CAP_NET_ADMIN, cannot bring up.
func onlyLoopbackUp(links map[string]uint32) error {
	if links["lo"]&(syscall.IFF_UP|syscall.IFF_LOOPBACK) != syscall.IFF_UP|syscall.IFF_LOOPBACK {
		return ErrSession
	}
	for name, flags := range links {
		if name != "lo" && flags&syscall.IFF_UP != 0 {
			return ErrSession
		}
	}
	return nil
}
