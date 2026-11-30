package remoteaccess

import (
	"log"
	"net/http"
	"os"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// The probe finds mount_setattr on every kernel CI runs (5.12 or later):
// only ENOSYS refuses, so EBADF and a seccomp EPERM both pass.
func TestProbeFindsMountSetattr(t *testing.T) {
	if err := probeMountSetattr(); err != nil {
		t.Fatal(err)
	}
}

// The installed host refuses roots in the system's /tmp, which is where
// t.TempDir puts them unless TMPDIR moves it.
func TestInstalledHostRefusesRootsUnderTmp(t *testing.T) {
	_, store := hostFixture(t)
	store.Data = "/tmp/superbench-data"
	refusedFor(t, installedHost.check(store), "data root /tmp/superbench-data must not be under /tmp")
}

// FR-SB-2: another mount of the data root's filesystem that reaches it
// would hand every watcher a writable view of every bench, so Serve stops
// serving watchers, says where in one log line, and keeps serving writers. A
// mount table it cannot read refuses watchers the same way.
func TestServeRefusesWatchersWhenTheDataRootHasAnAlias(t *testing.T) {
	for name, mountinfo := range map[string]func() ([]byte, error){
		"alias": func() ([]byte, error) {
			return []byte(meetsMountinfo + "2 1 8:1 / /mnt/alias rw - ext4 /dev/sda1 rw\n"), nil
		},
		"unreadable": func() ([]byte, error) { return nil, os.ErrPermission },
	} {
		t.Run(name, func(t *testing.T) {
			var logged lockedBuffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			f := newWatchFixture(t, "card")
			f.access.host.mountinfo = mountinfo
			f.serve(t)
			code, body := f.route(t, operator, "/v2/remote/grants", remoteproto.GrantRequest{Version: remoteproto.Version, Operation: remoteproto.OperationGrantAdd, Principal: principal, Key: "card"})
			if code != http.StatusNotFound || !strings.Contains(string(body), `"watchers_off"`) {
				t.Fatalf("grant add on an aliased data root: %d %s", code, body)
			}
			if cred, _ := f.credential(t, "card", newClient(t)); cred.Certificate == "" {
				t.Fatal("the writer's credential was refused")
			}
			want := map[string]string{"alias": "/mnt/alias", "unreadable": "/proc/self/mountinfo"}[name]
			if lines := strings.Count(logged.String(), "remote access: watchers refused"); lines != 1 || !strings.Contains(logged.String(), want) {
				t.Fatalf("want one line naming %s, logged:\n%s", want, logged.String())
			}
		})
	}
}
