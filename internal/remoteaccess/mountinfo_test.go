package remoteaccess

import (
	"strings"
	"testing"
)

// managed is benchd's mount table on a managed host, abridged: the data
// root is its own XFS filesystem, and the unit's ProtectSystem, PrivateTmp
// and ReadWritePaths add mounts of the root filesystem that never reach it.
const managed = `1693 111 8:1 / / ro,relatime shared:55 master:1 - ext4 /dev/sda1 rw
1694 1693 0:7 / /dev rw,nosuid shared:78 master:2 - devtmpfs devtmpfs rw,mode=755
1695 1694 0:26 / /dev/shm rw,nosuid,nodev shared:80 master:3 - tmpfs tmpfs rw
1717 1693 0:28 / /run rw,nosuid,nodev shared:388 master:12 - tmpfs tmpfs rw,mode=755
1718 1717 0:28 /systemd/inaccessible/dir /run/user ro,nosuid,nodev,noexec - tmpfs tmpfs rw,mode=755
1749 1693 8:1 /var/lib/superbench /var/lib/superbench rw,relatime - ext4 /dev/sda1 rw
1757 1693 8:1 /var/lib/superbench-quota /var/lib/superbench-quota rw,relatime - ext4 /dev/sda1 rw
1758 1693 8:1 /var/tmp/systemd-private-a7e3-superbench.service-AJfr5v/tmp /var/tmp rw,relatime - ext4 /dev/sda1 rw
1980 1693 0:34 / /tmp rw,nosuid,nodev shared:554 master:17 - tmpfs tmpfs rw
1983 1693 7:7 / /srv/superbench-data rw,relatime shared:559 master:22 - xfs /dev/loop7 rw,prjquota
1984 1693 7:1 / /snap/snapd/28332 ro,nodev,relatime shared:560 master:1092 - squashfs /dev/loop1 ro
`

// netns is what a container runtime adds: each network namespace it keeps is
// a namespace file bound onto a path, and its root is not a path but the
// namespace (nsfs, its own device).
const netns = `283 33 0:5 net:[4026531833] /run/docker/netns/default rw shared:52 - nsfs nsfs rw
918 33 0:5 net:[4026532503] /run/docker/netns/269e029ba409 rw shared:323 - nsfs nsfs rw
`

// onRoot is a data root on the root filesystem, which the unit's
// ReadWritePaths binds onto itself.
const onRoot = `1 0 8:1 / / ro,relatime - ext4 /dev/sda1 rw
2 1 8:1 /srv/superbench-data /srv/superbench-data rw,relatime - ext4 /dev/sda1 rw
3 1 8:1 /var/lib/superbench /var/lib/superbench rw,relatime - ext4 /dev/sda1 rw
`

// ostree is an ostree host (Fedora CoreOS, IoT): /var is a bind of the
// deployment's var, and the physical root stays mounted at /sysroot.
const ostree = `60 1 252:4 /ostree/deploy/fedora-coreos/deploy/0123abc.0 / ro,relatime - xfs /dev/vda4 rw
61 60 252:4 / /sysroot ro,relatime - xfs /dev/vda4 rw
62 60 252:4 /ostree/deploy/fedora-coreos/var /var rw,relatime - xfs /dev/vda4 rw
63 60 252:3 / /boot ro,relatime - ext4 /dev/vda3 rw
`

func TestDataRootAlias(t *testing.T) {
	const data = "/srv/superbench-data"
	for name, c := range map[string]struct {
		mountinfo, data, alias string
	}{
		"managed layout":                   {managed, data, ""},
		"data root on the root filesystem": {onRoot, data, ""},
		"unrelated device":                 {managed + "2000 1693 8:17 / /mnt/backup rw - ext4 /dev/sdb1 rw\n", data, ""},
		"same device, unrelated subtree":   {onRoot + "4 1 8:1 /home/ops /mnt/ops rw - ext4 /dev/sda1 rw\n", data, ""},
		"sibling only sharing a prefix":    {onRoot + "4 1 8:1 /srv/superbench-database /mnt/db rw - ext4 /dev/sda1 rw\n", data, ""},
		"bind of the data root":            {managed + "2000 1693 7:7 / /mnt/data rw - xfs /dev/loop7 rw\n", data, "/mnt/data"},
		"bind of the data root on root":    {onRoot + "4 1 8:1 /srv/superbench-data /mnt/data rw - ext4 /dev/sda1 rw\n", data, "/mnt/data"},
		"same volume mounted twice":        {managed + "2000 1693 7:7 / /media/again ro - xfs /dev/loop7 ro\n", data, "/media/again"},
		"bind of an ancestor":              {onRoot + "4 1 8:1 /srv /mnt/srv rw - ext4 /dev/sda1 rw\n", data, "/mnt/srv"},
		"root filesystem mounted again":    {onRoot + "4 1 8:1 / /mnt/root rw - ext4 /dev/sda1 rw\n", data, "/mnt/root"},
		"bind of one bench":                {managed + "2000 1693 7:7 /benches/card /mnt/card rw - xfs /dev/loop7 rw\n", data, "/mnt/card"},
		"ostree /sysroot":                  {ostree, "/var/srv/superbench-data", "/sysroot"},
		"escaped mount point":              {managed + "2000 1693 7:7 / /mnt/my\\040data rw - xfs /dev/loop7 rw\n", data, "/mnt/my data"},
		"bind into the data root itself":   {managed + "2000 1983 7:7 /benches /srv/superbench-data/view rw - xfs /dev/loop7 rw\n", data, ""},
		"overmounted later, last one wins": {managed + "2000 1693 0:99 / /srv/superbench-data rw - tmpfs tmpfs rw\n", data, ""},
		"namespace files":                  {managed + netns, data, ""},
		"namespace files, data on root":    {onRoot + netns, data, ""},
		"namespace files and a bind":       {managed + netns + "2000 1693 7:7 / /mnt/data rw - xfs /dev/loop7 rw\n", data, "/mnt/data"},
	} {
		alias, err := dataRootAlias([]byte(c.mountinfo), c.data)
		if err != nil || alias != c.alias {
			t.Errorf("%s: alias %q, %v; want %q", name, alias, err, c.alias)
		}
	}
}

func TestDataRootAliasRefusesWhatItCannotRead(t *testing.T) {
	for name, mountinfo := range map[string]string{
		"empty":               "",
		"short line":          "1 0 8:1 /\n",
		"relative mount":      "1 0 8:1 / srv rw - ext4 /dev/sda1 rw\n",
		"bad escape":          "1 0 8:1 / /mnt\\04 rw - ext4 /dev/sda1 rw\n",
		"no device":           "1 0 x / / rw - ext4 /dev/sda1 rw\n",
		"no mount containing": "1 0 8:1 / /home rw - ext4 /dev/sda1 rw\n",
		"relative root":       "1 0 8:1 srv / rw - ext4 /dev/sda1 rw\n",
		// A root that is not a path on the data root's device, or a mount
		// with such a root holding the data root, cannot be placed.
		"non-path root on the data device": onRoot + "4 1 8:1 net:[1] /run/x rw - nsfs nsfs rw\n",
		"non-path root holding the data":   "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 0:5 net:[1] /srv rw - nsfs nsfs rw\n",
	} {
		if alias, err := dataRootAlias([]byte(mountinfo), "/srv/superbench-data"); err == nil {
			t.Errorf("%s: accepted, alias %q", name, alias)
		}
	}
	if _, err := dataRootAlias([]byte(managed), "srv/superbench-data"); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("relative data root: %v", err)
	}
}
