//go:build linux

package payloadfetch

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadlaunch"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/serviceidentity"
)

// Timeout bounds one fetch, the helper included.
const Timeout = 30 * time.Minute

// ErrFetch is a fetch the helper refused or that failed; its message ends
// with the last lines the helper and the manager wrote.
var ErrFetch = errors.New("payload store fetch failed")

// tail keeps the last bytes written, for a bounded failure reason.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2048 {
		t.buf = t.buf[len(t.buf)-2048:]
	}
	return len(p), nil
}

// Fetch asks the installed payload helper, through its fixed sudo rule, to
// fill the store for one manager's committed files. It runs in a new scope of
// the daemon's delegated cgroup, fenced when it ends, so nothing it started
// outlives it. The helper takes no path, account or command from this side.
func Fetch(ctx context.Context, m payloadstore.Manager, files []payloadstore.File) (payloadstore.Result, error) {
	var zero payloadstore.Result
	authority, err := serviceidentity.ResolveService()
	if err != nil {
		return zero, errors.Join(ErrFetch, err)
	}
	p, err := authority.Policy()
	if err != nil {
		return zero, errors.Join(ErrFetch, err)
	}
	registry, err := serviceidentity.ForPolicy(p)
	if err != nil {
		return zero, errors.Join(ErrFetch, err)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return zero, errors.Join(ErrFetch, err)
	}
	e := &execution.Execution{ID: hex.EncodeToString(nonce[:]), Root: p.CgroupRoot, Phase: "starting"}
	identity, err := execution.Host{}.Create(e.Root, e.ID)
	if err != nil {
		return zero, errors.Join(ErrFetch, err)
	}
	e.HostID, e.BootID = identity.HostID, identity.BootID
	r := payloadstore.Request{Version: payloadstore.Version, PolicyDigest: registry.PolicySHA256, Scope: payloadstore.Scope{ID: e.ID, HostID: e.HostID, BootID: e.BootID}, Manager: m, Files: files}
	raw, err := r.Bytes()
	if err != nil {
		return zero, errors.Join(ErrFetch, err, execution.Host{}.Fence(e))
	}
	frame := make([]byte, 4, 4+len(raw))
	binary.BigEndian.PutUint32(frame, uint32(len(raw)))
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	// Daemon-owned pipes only: no inherited descriptor, terminal or ambient env.
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "--", payloadlaunch.Helper)
	cmd.Dir, cmd.Env = "/", []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.Stdin = bytes.NewReader(append(frame, raw...))
	stdout, stderr := &limited{max: payloadstore.MaxResult + 1}, &tail{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 5 * time.Second
	host := execution.Host{}
	if err = host.Start(cmd, e); err == nil {
		err = cmd.Wait()
	}
	if fence := host.Fence(e); err == nil {
		err = fence
	}
	if err != nil {
		stderr.mu.Lock()
		reason := strings.Join(strings.Fields(string(stderr.buf)), " ")
		stderr.mu.Unlock()
		return zero, fmt.Errorf("%w: %v: %s", ErrFetch, err, reason)
	}
	result, err := payloadstore.ParseResult(r, bytes.TrimSuffix(stdout.Bytes(), []byte("\n")))
	if err != nil {
		return zero, errors.Join(ErrFetch, err)
	}
	return result, nil
}
