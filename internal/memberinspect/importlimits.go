package memberinspect

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// Git before 2.49 ignores core.packedGitWindowSize and core.packedGitLimit in
// upload-pack, from every config source, and maps packs in its default 1 GiB
// windows, aligned at half that, so a pack above 512 MiB can be mapped up to
// twice over. Mapping costs address space, not heap.
const defaultWindowAlign = 512 << 20

// mapPageKiB covers rounding each mapping up to a page (64 KiB pages on arm64).
const mapPageKiB = 64

// mappedPacksKiB is the address space upload-pack may spend mapping every
// pack in dirs whole: each pack's size, twice for a pack above the window
// alignment, plus a page per mapping.
func mappedPacksKiB(dirs ...string) (uint64, error) {
	var total uint64
	for _, dir := range dirs {
		packs, err := filepath.Glob(filepath.Join(dir, "*.pack"))
		if err != nil {
			return 0, err
		}
		for _, pack := range packs {
			info, err := os.Lstat(pack)
			if err != nil {
				return 0, err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			size, maps := uint64(info.Size()), uint64(1)
			if size > defaultWindowAlign {
				maps = 2
			}
			total += maps * ((size+1023)/1024 + mapPageKiB)
		}
	}
	return total, nil
}

// importCommand is the /bin/sh argv that runs one import Git command, given
// as Git's argv (global options, then the command and its arguments), with a
// finite address-space limit. Every process keeps the soft limit limitKiB.
// Given mappedKiB, the command must be a fetch: its hard limit, and the soft
// limit of the upload-pack it starts through --upload-pack, is
// limitKiB+mappedKiB, so upload-pack can map the packs it serves from, and the
// packObjectsHook from packWindows puts upload-pack's pack-objects back to
// limitKiB, soft and hard. The fetch's own index-pack and rev-list keep the
// soft limitKiB. dash sets both limits unless told -S or -H, and a child
// cannot raise a hard limit, so the soft one is lowered first.
func importCommand(limitKiB, mappedKiB uint64, global, args []string) []string {
	hard := limitKiB + mappedKiB
	argv := append(append([]string{}, global...), args[0])
	if mappedKiB > 0 {
		argv = append(argv, "--upload-pack="+uploadPack(hard))
	}
	argv = append(argv, args[1:]...)
	return append([]string{"-c", `ulimit -S -v "$1" && ulimit -H -v "$2" && shift 2 && exec /usr/bin/git "$@"`, "sh",
		strconv.FormatUint(limitKiB, 10), strconv.FormatUint(hard, 10)}, argv...)
}

// uploadPack is the --upload-pack command; the local transport runs it with
// the quarantine path appended through /bin/sh.
func uploadPack(limitKiB uint64) string {
	return raiseSoft(limitKiB) + " && exec /usr/bin/git upload-pack"
}

func raiseSoft(limitKiB uint64) string { return fmt.Sprintf("ulimit -S -v %d", limitKiB) }

// packObjectsHook is uploadpack.packObjectsHook: upload-pack runs it through
// /bin/sh followed by "git pack-objects …".
func packObjectsHook(limitKiB uint64) string {
	return fmt.Sprintf("ulimit -v %d && exec", limitKiB)
}
