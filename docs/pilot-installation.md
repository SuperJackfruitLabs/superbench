# Fresh Linux installation and checkpoint pilot configuration

This is the installation and configuration handoff for a supervised staging
rehearsal. The coordinator-grant design is accepted, subject to its gates before
enablement. Acceptance does not provision a service principal or prove a working
pilot. SuperBench remains standalone; the suite calls it, and SuperBench does not
call suite products. All suite checkpoint switches remain off by default.

**Current boundary:** on a managed host the installer creates the separate
`superbench-payload` account, the private payload policy and the public service
identity the payload helper requires, and an activation file with every v2 switch
off. benchd turns on the Fresh payload layout, finite I/O, receipt lookup,
cancellation and registration observation only from that root-owned file (see
[Activation](#activation)). With the file absent or all switches off, the daemon
behaves exactly as before. Do not make Node-private worker contexts readable to the
payload account to work around an adapter refusal. Installation success and matching
hashes are not evidence of a successful card or writer fencing.

## Current gaps

The following must be closed or verified before the rehearsal can establish an
end-to-end card result:

- **Activated lifecycle on an installed host.** With all five switches on, an
  installed service on a booted staging host has run the Fresh lifecycle through
  the `bench` CLI and the socket: create with `[setup]` hooks, lease, a run as the
  payload account (`git clone`, edit and commit), checkpoint to the remote and
  release; a `capacity_exhausted` refusal; cancellation of a running payload;
  `systemctl restart` with a lease held and during a run, with the lease and its
  receipt kept; and a non-Fresh workspace kept in its own layout beside Fresh
  ones. No provider-backed card has run yet (see the harness gap below).
- **Fresh lifecycle limits.** After bootstrap the member tree belongs to the
  payload account, mode 0700, and benchd never reads it itself. The payload
  helper does that: initialization, setup, runs, checkpoint and release observe
  and run in the tree as the payload account. These steps refuse a Fresh
  workspace before touching it:
  - archive, reap and automatic archive (`fresh workspace tree is private to the
    payload account`);
  - transfer and cross-host export (the same refusal).

  Lockfile-driven setup and `[caches]` work on a Fresh workspace, with the
  bench's own caches in each member's runtime home inside the bench; each
  workspace downloads its dependencies itself on its first setup. See
  [Repository setup hooks](setup.md).

  A checkpoint copies new commits from the payload checkout into the daemon's
  mirror as a Git bundle. The bundle holds only the commits the mirror lacks:
  - The daemon checks the bundle's header.
  - It unbundles the bundle with `index-pack --strict` into a private
    quarantine repository in its state directory. Every Git process there runs
    with no system or global config, one thread, a 1 GiB address-space limit
    and a timeout.
  - It checks that the quarantined commit is the inspected HEAD.
  - Only then does it fetch the objects reachable from that commit into the
    mirror. A refused bundle leaves the mirror unchanged. Git older than 2.49
    maps whole packs in the upload-pack that serves this fetch, so that one
    process gets extra room on top of the 1 GiB: the size of the mirror's and
    the quarantine's packs, with a pack over 512 MiB counted twice. The fetch's
    hard limit rises by the same amount; its soft limit stays at 1 GiB.

  The cap is 64 MiB of new objects per member and checkpoint. A larger one fails
  with `fresh checkpoint export exceeds the 64 MiB per-member bundle cap`, and
  a retry cannot succeed. Keep large generated or binary files out of the
  checkpointed branches.
- **Reclaim a Fresh bench after its card.** Release returns the lease but keeps
  the bench's full reservation, and archive and reap refuse a Fresh workspace.
  `bench workspace reclaim --socket SOCKET KEY` (v2 operation `reclaim`, operator
  only) returns it: the daemon checks from its own records that the bench is
  released, idle and clean at a checkpoint the mirror and remote confirm, records
  it `reclaiming`, and the fixed helper deletes the tree as the payload account,
  removes the empty leaf and retires the quota project. The bench ends
  `reclaimed` and a later create can use the space. `reclaiming` never returns to
  `ready`: after any failure, rerun the same command. A large tree holds the
  helper's operation lock while it is deleted, so other creates wait.
  Root trusts the daemon that the work is checkpointed (that evidence is in the
  daemon's mirror, which root cannot see). Root's own "in use" check is
  best-effort and point in time; what it guarantees is that it removes only an
  empty leaf and retires the project only at zero usage, and it stops the
  deletion if the payload account interferes with it. See [Reclaiming a released bench](fresh-bootstrap-recovery.md#reclaiming-a-released-bench).
  Before each launch and lease, benchd checks a Fresh bench's pinned allocation
  with the helper's read-only `verify bench KEY`; the helper refuses the ordinary
  bench apply for it.
- **benchd reclaims an idle Fresh bench itself.** With `fresh_payload` on, a
  maintenance sweep (every five minutes) reclaims each released Fresh bench
  that has been idle longer than `fresh_reclaim_idle_hours` (default 24, see
  [Activation](#activation)), exactly as the command above does. A bench is
  idle from the moment its last writer released it: the state update that
  releases a lease records `IdleSince` in the same transaction, whatever route
  released it. A record from before this field, which has none, is given the
  time of the first sweep that sees it, so an upgrade never reclaims a bench at
  once. The sweep takes only a `ready` bench with no lease, nothing pending or
  staged, no archive, transfer or repair, an allocation and a complete
  checkpoint confirmed on the remote; a legacy bench is never touched. The
  reclaim repeats every check, the grace included, in the transaction that
  records `reclaiming`, under the same host lock as a lease acquisition: a
  lease taken, or taken and released, after the sweep chose the bench refuses
  the reclaim, and once `reclaiming` is recorded no lease can be granted. A
  recorded reclaim that failed (the bench in use, the payload account active, a
  lost reply) is resumed by the next sweep, once per sweep, never in a loop;
  the journal logs `automatic reclaim blocked: KEY: ...` for each failure. Set
  `fresh_reclaim_idle_hours` to `0` to turn the sweep off and reclaim by hand.
- **Create a reclaimed key again for its next card.** A bench is a cache over
  its pushed branches. After `reclaimed`, a v2 `create` on the same key (a new
  request ID) makes a new bench, cloned again from the branches the request
  names: the key's next generation. A status read still shows the old bench as
  `reclaimed` until that create records the new one. The new bench has a new
  `bench_id`, a random 128-bit identity drawn for each create and never one an
  earlier generation of the key had, so a lease or receipt bound to the old
  `bench_id` never matches the new bench. It gets a new quota project and a
  fresh tree; the old project ID is never assigned again, and the old bootstrap
  intent, controls and layout registration are kept as evidence
  (`payload-bootstrap/KEY.json`, then `KEY@2.json` for the second generation,
  and `payload-layouts/KEY.<old bench_id>.reclaimed`). Retrying the same create
  is an exact retry, a retry of the old bench's own create returns it unchanged
  (`reclaimed`), and the create needs `fresh_payload`: without it, it is refused
  and the reclaimed record stays. See [Generations of a key](fresh-bootstrap-recovery.md#generations-of-a-key).
- **A refused or failed Fresh create keeps its record until root frees it.** A
  Fresh create that fails, including a `capacity_exhausted` refusal, leaves the
  workspace at `materializing` or `initializing` with its `initialization`
  lease. Which route frees the key depends on how far the bootstrap got:
  - **`materializing`, no quota project: the bootstrap never completed.**
    Recover it with the direct-root steps in
    [Retained Fresh bootstrap evidence](fresh-bootstrap-recovery.md): deny the
    original operation (`bench-quota cancel-operation` with the five values
    from the retained intent), clean, remove the empty leaf and retire. Then a
    `create` on the key with a new request ID asks root, read-only, whether the
    allocation is retired, and on root's proof makes the key's next generation
    in place of the failed record. See
    [After a failed create is retired](fresh-bootstrap-recovery.md#after-a-failed-create-is-retired).
  - **`initializing` (or `materializing` with a project): the bootstrap
    completed, initialization stalled.** The direct-root steps refuse it. Stop
    its initialization owner (`stop`, or `stop_admin` without the token); then
    a `create` on the key with a new request ID has root reclaim the bench, with
    root's own in-use, containment and leaf checks, and makes the next
    generation. See
    [After a stalled initialization](fresh-bootstrap-recovery.md#after-a-stalled-initialization).

  Until then a create on the key is refused as a conflict, and the record is
  unchanged. Each generation's recovery approvals have their own names, so a
  key whose create fails again is recovered the same way. A create the helper
  refused before it recorded an intent, such as a `capacity_exhausted`
  refusal, leaves nothing for root to retire, and its record still has no
  supported removal. Reinitializing the storage (below) does not remove a
  record: the records live in `/var/lib/superbench`, which that procedure
  backs up but keeps.
- **Harness configuration in the payload home.** The payload helper sets `HOME`
  from each bench's Fresh layout. Nothing yet places a harness's provider
  configuration there, and the harness adapter refuses to provision credentials.
  This needs a design decision (a shared read-only profile directory, a bench
  setup step or a keyless provider endpoint) before a provider-backed card can run.
- **Fresh recovery stays manual.** An interrupted or cancelled Fresh bootstrap is
  recovered by the direct-root steps in
  [Retained Fresh bootstrap evidence](fresh-bootstrap-recovery.md); a
  `transferring` tree stays parked. Turn `fresh_payload` on only with those steps
  at hand. Changing modes cannot adopt an incomplete legacy checkout.
- **AgentPod release and pins.** The Node needs an operator-approved AgentPod
  release that contains the coordinator wiring, the harness adapter and a
  compatible worker. Re-pin the installed Node and worker binaries and the registry
  after that upgrade (section 2).

Keep checkpoint flags off until the enablement gates and actual lifecycle checks
pass. Configuration, matching hashes and a successful install are not evidence
that a card can complete.

## 1. Prepare and install the standalone service

Use a fresh, disposable staging Linux host with systemd, delegated cgroup v2,
Python 3, Git and sudo. Managed storage requires XFS tools and a separately mounted
XFS filesystem with enforcing project quotas. Keep SQLite state and the quota
ledger outside the bounded data filesystem. The installer neither formats nor
mounts filesystems. Use the same architecture for the build and target host.

From the reviewed SuperBench source revision, with Go 1.26.4:

```sh
mkdir -p /absolute/build/bin
GOMAXPROCS=8 go build -p 8 -o /absolute/build/bin/bench ./cmd/bench
GOMAXPROCS=8 go build -p 8 -o /absolute/build/bin/benchd ./cmd/benchd
GOMAXPROCS=8 go build -p 8 -o /absolute/build/bin/bench-quota ./cmd/bench-quota
CGO_ENABLED=0 GOMAXPROCS=8 go build -p 8 -o /absolute/build/bin/bench-payload ./cmd/bench-payload
CGO_ENABLED=0 GOMAXPROCS=8 go build -p 8 -o /absolute/build/bin/bench-sftp ./cmd/bench-sftp
CGO_ENABLED=0 GOMAXPROCS=8 go build -p 8 -o /absolute/build/bin/bench-web ./cmd/bench-web
python3 deploy/linux/install.py --bin-dir /absolute/build/bin \
  --root /absolute/private/staging --managed
```

These are the six binaries required by the managed installer (the release
archive holds the same six). The payload
helper and `bench-sftp` must be static Linux executables for the target
architecture; do not omit either or substitute a dynamically linked build. Review the staged files,
owners, modes, systemd unit, wrapper and sudo rule before applying anything.
Staging writes only below the supplied physical absolute root.

### Mount the data volume persistently

The quota state, `/var/lib/superbench-quota`, must be on an ext4, XFS or btrfs
filesystem with a UUID. The helper recognises that filesystem by its UUID; on
tmpfs, overlay or a filesystem without one, `initialize-indexed` refuses before
it writes a ready record. Other records still pin device numbers, so the
supported setup is an ext4 or XFS partition for the state (see [Reboot and device
numbers](#reboot-and-device-numbers)).

Mount the dedicated XFS filesystem at `/srv/superbench-data` with project quotas
before installing, and make the mount survive a reboot. The installer creates
the directory only later, so create the mountpoint first, as root:

```sh
mkdir -p /srv/superbench-data
```

With a block device, add an `/etc/fstab` line using the filesystem's UUID
(`blkid -s UUID -o value DEVICE`):

```text
UUID=FILESYSTEM-UUID  /srv/superbench-data  xfs  defaults,prjquota  0  2
```

For a filesystem image on a staging host, use a root-owned image outside the
state and data directories, attached at a **fixed** loop device by its own unit
rather than by the fstab `loop` option, which takes whichever loop device is free
at boot (see [Reboot and device numbers](#reboot-and-device-numbers)). As root,
write `/etc/systemd/system/superbench-data-loop.service`:

```ini
[Unit]
Description=Attach the SuperBench data image at a fixed loop device
DefaultDependencies=no
RequiresMountsFor=/var/lib/superbench-data.img
Before=local-fs.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/losetup /dev/loop7 /var/lib/superbench-data.img
ExecStop=/usr/sbin/losetup -d /dev/loop7

[Install]
WantedBy=local-fs.target
```

It runs before other loop users such as snaps start at boot. Pick a loop device
whose node exists (`ls /dev/loop7`) and that nothing else attaches. Enable and
start it with `systemctl enable --now superbench-data-loop.service`, read the
filesystem's UUID with `blkid -s UUID -o value /dev/loop7`, and mount by that
UUID once the loop device is attached:

```text
UUID=FILESYSTEM-UUID  /srv/superbench-data  xfs  defaults,prjquota,x-systemd.requires=superbench-data-loop.service  0  0
```

Instead of fstab, a systemd mount unit named `srv-superbench\x2ddata.mount`
(`systemd-escape -p --suffix=mount /srv/superbench-data`) with `What=`, `Where=`,
`Type=xfs` and `Options=prjquota`, enabled with `WantedBy=local-fs.target`, does
the same. After `systemctl daemon-reload`, mount it (`mount /srv/superbench-data`
or `systemctl start 'srv-superbench\x2ddata.mount'`) and check it with
`findmnt /srv/superbench-data` and `xfs_quota -x -c 'state -p' /srv/superbench-data`
(project accounting and enforcement both `ON`). Do not add `nofail` or `noauto`,
and do not mount it with `nouuid`: the installer and the quota helper refuse it.

After `daemon-reload`, `systemd-fstab-generator` may log `Quota was requested for
..., but not supported, ignoring: xfs`. That is harmless: systemd only declines to
start its own quota check and quota-on services, which XFS does not use. XFS
applies `prjquota` itself at mount time, which the `findmnt` and `xfs_quota`
checks above confirm.

The service unit has `RequiresMountsFor=/srv/superbench-data`, so systemd mounts
the volume before benchd and does not start benchd without it. The quota ledger is
bound to the filesystem UUID: mount the same filesystem every time. Keep the
device number the same across reboots too: some records still pin it (see
[Reboot and device numbers](#reboot-and-device-numbers)). The installer's `--storage`
refuses to write the storage policy unless `/srv/superbench-data` is a separate
mounted XFS filesystem root with enforced project quotas (`prjquota`, not
`pqnoenforce`), without `nouuid` and, on a first install, empty.

Project quotas alone do not hold against a file's owner. The owner can move its
own files to another project, or clear the inherit flag on its own directories,
without any capability. SuperBench confines the payload account so that it cannot
do either: `bench-payload` puts every payload process under a seccomp filter that
refuses those attribute changes and io_uring. The read-only `bench-quota verify
bench KEY` refuses a bench whose leaf directory has lost its project ID or inherit
flag (`bench leaf is outside its quota project`). See
[Project quotas and the payload account](execution.md#project-quotas-and-the-payload-account).
Give the payload account no login shell, lingering, cron or at jobs: a process
that does not start through `bench-payload` is not confined. After installing or
upgrading, and before you set `fresh_payload`, run `bench-quota scan-projects` as
direct root. It must report no bench `outside`. For the recovery, see
[Recovering a bench outside its project](execution.md#recovering-a-bench-outside-its-project).

### Reboot and device numbers

A device number (`st_dev`) is not a stable name: a loop image attached with the
fstab `loop` option gets whichever loop device is free at boot, LVM minors follow
activation order, and btrfs gives each subvolume an anonymous number that can
change at boot. SuperBench identifies the quota ledger's state filesystem and the
managed data volume by their UUIDs for the quota ledger and authority, storage
proofs in transfer approvals, storage retirements, the root checks of
missing-source freezes and Fresh allocation recovery.

These records still pin device numbers in this release. After a reboot that
renumbers the device they are on, each fails closed: the operation is refused,
nothing is adopted or changed, and the record is kept:

- quota helper operation identities (the daemon state directory's device), so
  cancelling an operation interrupted before the reboot is refused;
- the Fresh payload bootstrap intent and the registered payload layouts, so
  resuming a bootstrap or running a registered payload is refused;
- archive freeze and reap trees, and worktree registrations in a reap plan;
- sealed run history and log captures;
- worktree transfer and missing-source quarantine evidence;
- mirror clone stages;
- any storage record on an unmanaged host, which has no UUID.

The supported host setup therefore keeps device numbers stable:

- put `/var/lib/superbench` and `/var/lib/superbench-quota` on an ext4 or XFS
  partition, not on btrfs or an LVM volume; initialization refuses a state
  filesystem without a UUID (tmpfs, overlay);
- put the data volume on a partition, or attach its image at a fixed loop device
  with the unit in [Mount the data volume
  persistently](#mount-the-data-volume-persistently) or `losetup` with an
  explicit `/dev/loopN`, never with the fstab `loop` option.

If a device was renumbered anyway, restore the original numbering (attach the
image at the same loop device again) before retrying; do not delete the records.

### Install on the host

Write the reviewed byte **and** inode budgets for the dedicated data volume to a
root-owned file, for example `/root/superbench-budgets.json` (the eight fields of
[the storage policy example](storage.md), and nothing else):

```json
{"BenchBytes": 8589934592, "StoreBytes": 4294967296, "MirrorBytes": 4294967296,
 "ReserveBytes": 2147483648, "BenchInodes": 250000, "StoreInodes": 2000000,
 "MirrorInodes": 1000000, "ReserveInodes": 250000}
```

Every bench reserves its full `BenchBytes`, on top of the two shared caps and the
reserve, so size the volume for the number of benches you expect: an allocation
that would exceed the filesystem is refused. Two more budgets are optional, both or
neither: `PayloadStoreBytes` and `PayloadStoreInodes` give Fresh workspaces their
[shared package store](#shared-package-store), reserved like the shared caps. On a fresh host, with the data volume
mounted, direct Linux root (a root login, not `sudo`) then runs:

```sh
python3 deploy/linux/install.py --bin-dir /absolute/build/bin --root / \
  --managed --prepare --identity --activation \
  --storage /root/superbench-budgets.json
```

This prepares the stable `superbench` account, the separate `superbench-payload`
system account (nologin, its own group, no members, and no other account's
primary group) and the directories, and reloads systemd; it does not start or
enable the service. Existing conflicting files (other than an operator's valid
`/etc/superbench/benchd.env`, which is kept), unsafe paths, an existing account
of either name that does not match that description, and an active installation
refuse before anything is written. This is not an upgrade or
legacy-adoption procedure. See [installer details](install.md) for preflight and
recovery.

`--identity` then writes two root-owned documents from the accounts' actual
numeric IDs:

| File | Mode | Content |
| --- | --- | --- |
| `/etc/superbench/payload-policy.json` | 0600 | `{"DaemonUID":…,"DaemonGID":…,"PayloadUID":…,"PayloadGID":…,"DataRoot":"/srv/superbench-data","StateRoot":"/var/lib/superbench/state","CgroupRoot":"/sys/fs/cgroup/system.slice/superbench.service"}` |
| `/etc/superbench/service-identity.json` | 0644 | `{"Version":"superbench.service-identity.v1","LayoutVersion":"superbench.payload-layout.v1","Policy":{…the same policy…},"PolicySHA256":"…"}` |

Both are the canonical compact JSON the helper and the daemon verify; the
registry's `PolicySHA256` is the SHA-256 of the exact policy bytes. `CgroupRoot`
must be the cgroup the unit is delegated, which `superbench-start` passes to
benchd: `/sys/fs/cgroup` followed by `systemctl show -p ControlGroup --value
superbench.service`. Pass `--cgroup-root` if the unit runs elsewhere. The accounts
must exist (they do after `--prepare`); identity documents found without them,
or documents that differ from what the accounts produce, refuse rather than being
replaced. To change one, remove it deliberately and review the new file.

`--activation` writes `/etc/superbench/activation.json` with every switch off.
Rerunning the installer accepts identical files and refuses changed ones, so do
not pass `--activation` again after editing the file.

### Upgrade the executables

A rerun from a newer revision refuses with `existing file differs; refusing
replacement: /usr/local/bin/bench`, because its executables differ. `--upgrade`
is the one mode that replaces them:

```sh
systemctl stop superbench.service
install -d -o root -g root -m 0755 /var/lib/superbench-upgrade  # once per host
python3 deploy/linux/install.py --bin-dir /absolute/build/bin --root / --managed \
  --upgrade --previous /absolute/previous-build/bin/SHA256SUMS \
  --sums /absolute/build/bin/SHA256SUMS \
  --backup /var/lib/superbench-upgrade/<previous-revision>
```

- **What it replaces.** Only `bench`, `benchd`, `bench-quota`, `bench-payload`,
  `bench-sftp` (installed new when the previous revision lacked it) and
  `bench-web` (likewise; see [SuperBench web](#superbench-web)). Every other installed file (the unit, sudo rule, wrapper,
  sysusers, tmpfiles and the configuration documents) must still be byte-identical,
  or the run refuses before it writes anything. A newer revision that changes one
  of those files needs its own reviewed procedure.
- **What it keeps.** `/etc/superbench/benchd.env` is the operator's: the
  installer writes it only when it is missing, and never compares or replaces
  it, so an edited `BENCHD_OPERATOR_UIDS` (for example `0,993`, with the
  AgentPod node's uid for operator reclaim) survives the upgrade. The installer
  still validates it, before it writes anything, and refuses a symlink, a
  hard-linked file, one that is not root-owned, mode beyond 0644, a name other
  than the six `BENCHD_` settings (the five that `superbench-start` passes, and
  `BENCHD_WEB_RELAY_UID`, which benchd reads itself), a setting given twice, or a value
  benchd would not accept (uid lists are numbers separated by commas, with no
  spaces or quotes). A misspelt name would otherwise leave the default in force
  without a word. Fix the file and rerun.
- **What it refuses.** It replaces an installed executable only if it is a plain
  root-owned file, mode 0755 with one link, whose SHA-256 is the one `--previous`
  lists for it. `--previous` is the previous build's `sha256sum` output. A locally
  patched binary, a symlink, a hard link, a changed mode, or an executable that
  `--previous` does not list refuses, before any effect. Each incoming
  executable in `--bin-dir` must match the new build's reviewed `--sums`.
- **When it runs.** On the live root, `systemctl show` must report the unit
  `inactive` or `failed`, with no main process.
- **Backups.** `--backup` must be a new directory in an existing parent. The
  installer creates it
  (mode 0700) and writes each executable it replaces there, with a
  `SHA256SUMS`, before it replaces anything.
- **Atomicity.** Each executable is written beside its target, synced, then
  renamed over it: a reader sees the old file or the new one, never a partial
  one. If the run stops partway, rerun the same command with a new `--backup`.
  Executables that already match are skipped, and the rest still match
  `--previous`.
- **Back up the state too.** `--backup` holds executables only. Before the new
  build first starts (and before `bench migrate`), with the unit stopped, copy
  the state: `cp -a /var/lib/superbench/state
  /var/lib/superbench-upgrade/<previous-revision>-state`. A rollback across a
  state schema change needs it.
- **Rollback.** Only the executables roll back by themselves. An upgrade that
  changes the state schema is **one-way once the new build has started**, or
  once `bench migrate` has run: the older benchd refuses the newer state
  (v0.0.2 on schema 31: `unsupported state schema 31 (expected 30)`; v0.0.3 on
  schema 32: `unsupported state schema 32 (expected 31)`). Rolling
  such an upgrade back means restoring the state backup, which discards every
  change since it was taken, while the data volume and quota ledger keep theirs.
  So restore it only when nothing has run on the new build (no create, lease,
  run, checkpoint, release, stop or reclaim); otherwise roll forward. To roll
  back:
  1. `systemctl stop superbench.service`.
  2. If the schema changed, put the backup back:
     `mv /var/lib/superbench/state /var/lib/superbench-upgrade/<new-revision>-state`
     then `cp -a /var/lib/superbench-upgrade/<previous-revision>-state
     /var/lib/superbench/state`.
  3. Build a rollback `--bin-dir`. The new installer needs all six executables
     in it, but `--backup` holds only those it replaced, so the backup alone as
     `--bin-dir` fails with `FileNotFoundError` whenever the upgrade left any
     executable unchanged (from v0.0.2, `bench-sftp` was installed new; from
     v0.0.9, `bench-web`; across schema 32, any executable whose bytes did not change). Take each executable
     from the backup when it is there and from the new build otherwise (those are
     byte-identical in both builds), with each one's line from the matching
     `SHA256SUMS`:

     ```sh
     B=/var/lib/superbench-upgrade/<previous-revision>
     R=/var/lib/superbench-upgrade/<previous-revision>-rollback
     install -d -m 0700 "$R"
     for n in bench benchd bench-quota bench-payload bench-sftp bench-web; do
       if [ -e "$B/$n" ]; then from=$B; else from=/absolute/build/bin; fi
       cp "$from/$n" "$R/$n"
       grep "  $n\$" "$from/SHA256SUMS" >> "$R/SHA256SUMS"
     done
     ```
  4. Run the **new** revision's `install.py` with `--bin-dir "$R"`,
     `--sums "$R/SHA256SUMS"`, `--previous /absolute/build/bin/SHA256SUMS` and a
     new `--backup`. It puts the old executables back and keeps any installed
     executable that is identical in both builds; a later roll forward finds it
     already in place. Use the new installer: v0.0.2's
     compares `benchd.env` and refuses an edited one (see From v0.0.2).
  5. If the older build does not know an activation key the newer one added
     (across schema 32, `remote_watchers`, even when `false`), remove that key
     from `/etc/superbench/activation.json` first: an unknown key refuses
     startup.
  6. `systemctl start superbench.service`.

  Once any bench has been reclaimed (or a reclaim started), a build without
  reclaim refuses to start: it cannot read the state's `reclaiming` and
  `reclaimed` records. Roll forward instead.
- **Other flags.** `--upgrade` combines with the flags of the original install
  (`--prepare`, `--identity`, `--activation`, `--storage`). They keep their own
  rules, and only the executables get upgrade semantics.

**From v0.0.2.** The v0.0.2 installer compared `benchd.env` with its packaged
copy, so on a host whose operator added a uid (`BENCHD_OPERATOR_UIDS=0,993`)
`--upgrade` refused with `existing file differs; refusing replacement:
/etc/superbench/benchd.env`, and the file had to be swapped out and restored by
hand. Use the newer revision's `deploy/linux/install.py`, which reads the file
instead of comparing it: leave the edited `benchd.env` in place, stop the unit
and run the `--upgrade` command above. The installer moves no file and does not
merge the packaged defaults in (unset settings keep `superbench-start`'s
defaults). If you restored the file by hand after an earlier upgrade, check it
holds the uids you expect before starting the service. If the installer refuses
the file, the message names the line; correct it and rerun.

**From v0.0.2: migrate the state before the first start.** This is required on
every activated host, whether or not you will turn remote access on. This
revision adds state schema 31, the first schema change since v0.0.1 (v0.0.1 and
v0.0.2 are both at 30), and a daemon with any activation switch on never
migrates: after the binaries are replaced it refuses to start with
`activated paths need state migrated by a start without them: unsupported state
schema 30 (expected 31)`; the revision after it is at schema 32 and says `(expected 32)`, and a
host on v0.0.2 that goes straight to it migrates 30 through 32 in this one step. Every host on the registered launch has all its
switches on, so every such host stops here until its state is migrated. With
the unit still stopped after the `--upgrade` run, back up the state (see Back
up the state too, above), migrate as the service account, then start:

```sh
cp -a /var/lib/superbench/state /var/lib/superbench-upgrade/<previous-revision>-state
sudo -u superbench /usr/local/bin/bench migrate \
  --state /var/lib/superbench/state --data /srv/superbench-data
# {"migration":"complete"}
systemctl start superbench.service
```

`bench migrate` runs the same migration as a start of benchd with every switch
off, but it opens no socket, so nothing can reach the host while the state is
migrated. Keep the unit stopped until it finishes, so no benchd reads the state
while it changes. The step
is additive (it gives each leased row a lease ID and generation and adds the
remote-access tables); a host that was never activated also migrates on its own
at its next start. Leave `activation.json` as it is: turning `remote_access` on
is a separate choice ([Activation](#activation)). After this step the upgrade is
one-way; see Rollback above.

**From v0.0.3: migrate the state to schema 32 before the first start.** This is required on every
activated host, whether or not you will turn `remote_watchers` on. This revision adds state schema
32 (v0.0.3 is at 31), and an activated benchd never migrates: after the binaries are replaced it
refuses to start with `activated paths need state migrated by a start without them: unsupported
state schema 31 (expected 32)`. Do the steps in this order:

1. Stop the unit: `systemctl stop superbench.service`.
2. Back up the state: `cp -a /var/lib/superbench/state
   /var/lib/superbench-upgrade/<previous-revision>-state`.
3. Install the new executables with `install.py --upgrade`, as above. Install `bench-payload` and
   `benchd` together: the session frame is now version 2 and an older `bench-payload` refuses it.
4. Migrate as the service account:

```sh
sudo -u superbench /usr/local/bin/bench migrate \
  --state /var/lib/superbench/state --data /srv/superbench-data
# {"migration":"complete"}
```

5. Start the unit: `systemctl start superbench.service`. If web is on, start it again too:
   `systemctl start superbench-web.service` (its unit `Requires=` benchd's, so stopping
   `superbench.service` in step 1 stopped it as well).

The step is additive (it adds the grant and watch scope tables, and the mode, access, grant and principal
columns on the certificate and session audit tables) and opens no socket. Workspace labels live in
the workspace record, so they need no table. Leave
`activation.json` as it is: turning `remote_watchers` on is a separate choice ([Activation](#activation)).

**Rollback across schema 32.** After `bench migrate` or the first start on schema 32 the upgrade is
one-way: v0.0.3 refuses the state with `unsupported state schema 32 (expected 31)`. To go back, follow the numbered **Rollback** procedure
under [Upgrade the executables](#upgrade-the-executables) (stop the unit, put the pre-32 state backup
from step 2 back, rebuild the `--bin-dir` and run the new installer with the v0.0.3 executables, start
the unit). **Before you start v0.0.3, remove the `remote_watchers` key from
`/etc/superbench/activation.json`**, or put back the copy you kept from before you added it. v0.0.3
refuses any key it does not know, even `"remote_watchers": false`, and does not start with
`invalid activation file: unknown key remote_watchers`. `/etc/superbench/remote-policy.json` can
stay: v0.0.3 never reads it. Everything recorded since the backup is lost, and that includes
every grant and every watch audit row, because the older schema has no table for them. Restore it
only when nothing has run on the new build; otherwise roll forward.

**From v0.0.8: migrate the state to schema 33 before the first start.** This is required on every
activated host. This revision adds state schema 33, the bench event log (v0.0.8 is at 32), and an
activated benchd never migrates: after the binaries are replaced it refuses to start with
`activated paths need state migrated by a start without them: unsupported state schema 32 (expected
33)`. Do the steps in this order:

1. Stop the unit: `systemctl stop superbench.service`.
2. Back up the state: `cp -a /var/lib/superbench/state
   /var/lib/superbench-upgrade/<previous-revision>-state`.
3. Install the new executables with `install.py --upgrade`, as above.
4. Migrate as the service account:

```sh
sudo -u superbench /usr/local/bin/bench migrate \
  --state /var/lib/superbench/state --data /srv/superbench-data
# {"migration":"complete"}
```

5. Start the unit: `systemctl start superbench.service`.
6. Check that history began: `bench events <key>` for any existing bench shows a `history_started`
   event.

The step is additive (it adds the event tables and one `history_started` event per existing bench)
and opens no socket. A host that was never activated also migrates on its own at its next start.

**Rollback across schema 33.** After `bench migrate` or the first start on schema 33, v0.0.8 refuses
the state with `unsupported state schema 33 (expected 32)`. The downgrade is lossless for every bench
change: with the unit stopped, remove the event tables and set the version back, as the service
account:

```sh
sudo -u superbench sqlite3 /var/lib/superbench/state/bench.db \
  'DROP TABLE bench_events; DROP TABLE bench_event_trims; PRAGMA user_version=32;'
```

Then reinstall the v0.0.8 executables as under **Rollback** above and start the unit. Only the event
history is lost; running `bench migrate` on v0.0.9 later starts it again with a new
`history_started` event per bench.

**From v0.0.9: migrate the state to schema 35 before the first start.** This is required on every
activated host. This revision adds state schemas 34 and 35: the web session audit, the `attach` session
kind, web watch scopes and the relay connection audit (v0.0.9 is at 33). An activated benchd never
migrates: after the binaries are replaced it refuses to start with `activated paths need state
migrated by a start without them: unsupported state schema 33 (expected 35)`. Do the steps in this order:

1. Stop the unit: `systemctl stop superbench.service`.
2. Back up the state: `cp -a /var/lib/superbench/state
   /var/lib/superbench-upgrade/<previous-revision>-state`.
3. Install the new executables with `install.py --upgrade`, as above. On the
   live root this also installs `bench-web`, its unit and the `superbench-web`
   account, and writes the account's uid into `benchd.env` (see
   [SuperBench web](#superbench-web)). It does not enable or start the web unit.
4. Migrate as the service account:

```sh
sudo -u superbench /usr/local/bin/bench migrate \
  --state /var/lib/superbench/state --data /srv/superbench-data
# {"migration":"complete"}
```

5. Start the unit: `systemctl start superbench.service`. If web is on, start it again too:
   `systemctl start superbench-web.service` (its unit `Requires=` benchd's, so stopping
   `superbench.service` in step 1 stopped it as well).

The step is additive (a web session table, a relay connection table, one watch-scope column, one web-session column, and the
session table rebuilt to allow `attach`) and opens no socket. Web read access stays off until the activation file and the
remote policy turn it on. A host that was never activated also migrates on its own at its next
start.

**Rollback across schemas 35 and 34.** After `bench migrate` or the first start on schema 35, v0.0.9
refuses the state with `unsupported state schema 35 (expected 33)`. Before the rollback, remove what
v0.0.9 refuses as unknown: any `web*` key (including `web_relay`) from `/etc/superbench/activation.json`, and from
`/etc/superbench/remote-policy.json` any `web` block, any `web_client_id` or `web_client_ids`,
`authorization_endpoint` or `token_endpoint` field, any `"kind": "relay"` key and any `host` grant. If you turned web on,
stop and disable it first: `systemctl disable --now superbench-web.service`. Then, with the unit
stopped, as the service account, take schema 35 down to 34 first:

```sh
sudo -u superbench sqlite3 /var/lib/superbench/state/bench.db \
  'ALTER TABLE remote_web_sessions DROP COLUMN via; DROP TABLE remote_relay_connections; PRAGMA user_version=34;'
```

and then 34 down to 33:

```sh
sudo -u superbench sqlite3 /var/lib/superbench/state/bench.db \
  'DROP TABLE remote_web_sessions; ALTER TABLE remote_watch_scopes DROP COLUMN web_session; PRAGMA user_version=33;'
```

The downgrade is lossless for every bench change; only the relay connection and web session audit
rows are lost (and, from the web session rows, which path opened each). The rebuilt session table, which also allows `attach`, stays. Then reinstall the
v0.0.9 executables as under **Rollback** above and start the unit. The rollback keeps this
revision's `bench-web`, its unit, the `superbench-web` account and `BENCHD_WEB_RELAY_UID`: v0.0.9's
benchd ignores all four, and a later roll forward finds them in place. v0.0.9's `install.py`,
however, refuses `BENCHD_WEB_RELAY_UID` in `benchd.env` as an unknown setting: before rerunning the
v0.0.9 installer, remove that line (a later roll forward writes it again). To go on to v0.0.8, follow **Rollback across schema 33**
above as well.

### Indexed storage

`--storage` sets up the storage the Fresh payload layout needs. The payload
helper's `bench-quota bootstrap-payload` only accepts a storage policy that selects
the indexed operation journal, `"OperationJournal": "indexed-v2"`, with a ledger
that `bench-quota initialize-indexed` created on an empty filesystem. With any
other policy every Fresh `create` stops at `materializing` with `operation_failed`.
`--storage`:

1. checks that `/srv/superbench-data` is the root of a mounted XFS filesystem
   with enforced project quotas, and empty on a first install, before it writes
   anything ([above](#mount-the-data-volume-persistently));
2. writes root-owned `/etc/superbench/storage.json` (mode 0644) from the budgets
   file, the `superbench` account's numeric IDs, the data root, the ledger
   `/var/lib/superbench-quota/ledger` and `"OperationJournal": "indexed-v2"`;
3. masks the service (a `/dev/null` link in place of its unit file) and runs
   `bench-quota initialize-indexed` once, as direct root. That command only
   initializes: it refuses unless the service is masked and stopped, nothing
   runs as either SuperBench account, the data filesystem is empty with no quota
   projects, and the ledger does not exist yet;
4. checks that the helper can open the journal (`bench-quota operation-info`),
   which it can only once `initialize-indexed` has written its ready record,
   then installs the unit file in place of the mask and reloads systemd.

`operation-info` records no operation and changes no allocation, but it is not
read-only. Like every journal access, it opens `ledger.format-v2`, the
operation lock and the journal database for writing, and takes the exclusive
lock. A caller sandboxed with `ProtectSystem=strict` therefore needs
`ReadWritePaths=/var/lib/superbench-quota`, which the shipped unit grants.
Without it, the call fails with `read-only file system`.

The ready record pins the helper's storage authority: the storage policy, the
ledger header and its directory, the quota owner anchor, the data root's inode,
owner and mode, and the mount's filesystem UUID, type, root (`/`), target and
`prjquota`. It does not pin the mount ID, propagation peer group or the data
volume's device number, which differ between mount namespaces or can change at
boot. So the record written by the installer in the host's mount namespace also
verifies in the private namespace systemd gives the unit (`PrivateTmp`,
`ProtectHome`, `ProtectSystem`), and it survives a reboot that mounts the same
filesystem again. A different filesystem, a bind of a subdirectory, a stacked
mount, a mount without enforced project quotas or with `nouuid` refuses. Keep the
ledger on the host's persistent state filesystem, as the installer does: the record
also pins that directory's device and inode.

Run it as part of the first install, before `configure-host` and before the
service ever starts. Rerunning the same command is safe: a host whose ledger is
already initialized (its ready record is present) skips step 3, and a run that
stopped after step 3 finishes step 4. If `initialize-indexed` fails before it
writes anything, the service stays masked without its unit file; fix the reported
cause and rerun the same command. If it stopped partway, see
[Recover a partial initialization](#recover-a-partial-initialization). The
installer refuses, before it changes anything, when:

- `/etc/superbench/storage.json` exists without the indexed journal, or
  `/var/lib/superbench-quota` holds a legacy ledger (`assignments.json`, `lock`,
  `operations`). In-place conversion is not supported;
- `/var/lib/superbench-quota` holds an indexed ledger without its ready record
  (`ledger.format-v2` lacks its second line). An interrupted initialization is
  never adopted or retried, and the service stays masked;
- `/etc/superbench/storage.json` exists but differs from what these budgets and
  accounts produce;
- the unit file is already installed from an earlier run without `--storage`;
- `SUDO_UID` is set: `initialize-indexed` refuses `sudo` callers.

#### Recover a partial initialization

`initialize-indexed` writes, in order: the format intent
(`/var/lib/superbench-quota/ledger.format-v2`, one line), the ledger directory,
its `operations.lock` and `assignments.json`, the quota owner anchor
`/srv/superbench-data/.superbench-quota-owner.json`, the journal database, and
last the ready line appended to `ledger.format-v2`. Only that line makes the
journal usable. If the command stopped before it, nothing has been allocated and
no workspace exists, but the records cannot be adopted or completed. With the
service still masked (do not unmask or start it):

1. back up `/var/lib/superbench-quota` and the error output;
2. remove `/var/lib/superbench-quota/ledger` and
   `/var/lib/superbench-quota/ledger.format-v2`, leaving the directory itself;
3. recreate the data filesystem with project quotas, as below. The first install
   needs an empty filesystem with no quota projects;
4. rerun the same installer command, `--storage` included. It keeps the
   identical `storage.json` and the mask, initializes again and then unmasks.

To recreate the filesystem, unmount it first: `mkfs.xfs` must never run on a
mounted device. Format the device the volume is mounted from: the fixed loop
device (above) or the dedicated partition, never an image file through another
loop device:

```sh
findmnt -n -o SOURCE /srv/superbench-data              # e.g. /dev/loop7, the fixed loop device
umount /srv/superbench-data
mkfs.xfs -f /dev/loop7                                 # the same device
blkid -s UUID -o value /dev/loop7                      # the new UUID
# put the new UUID in the fstab line, then: systemctl daemon-reload
mount /srv/superbench-data
xfs_quota -x -c 'state -p' /srv/superbench-data        # accounting and enforcement ON
```

Never format a loop device that another service uses.

benchd also checks the journal at start: with `fresh_payload` on, it refuses to
start unless the helper's `operation-info` opens the indexed journal.

#### Reinitialize the indexed ledger

A ready record written by an earlier SuperBench revision pinned the data mount's
mount ID, which is different inside the service unit's private namespace and
after a reboot, or the state filesystem's device number, which btrfs and LVM can
change at boot. The second fails with `the ledger was initialized by an earlier
SuperBench revision that pinned the state filesystem's device number`, and the
installer refuses it the same way. With it, benchd refuses to start with `fresh_payload` on, and
`bench-quota operation-info` fails with `quota operation journal authority
changed: the ready record pins a storage authority that ... no longer match`. The
record is never adopted or rewritten. Reinitializing recreates the data
filesystem and so deletes every workspace tree on the volume (benchd's workspace
records in `/var/lib/superbench` stay; see [Current gaps](#current-gaps)): do it only on a host
whose work is disposable or already checkpointed and released, and otherwise keep
the earlier revision installed. To reinitialize the storage as a first install:

1. keep `fresh_payload` off, then stop and disable the service and confirm no
   `superbench` or `superbench-payload` process remains;
2. back up `/etc/superbench`, `/var/lib/superbench` and `/var/lib/superbench-quota`;
3. remove `/var/lib/superbench-quota/ledger` and
   `/var/lib/superbench-quota/ledger.format-v2`, leaving the directory itself;
4. remove the installed unit file `/etc/systemd/system/superbench.service` and
   run `systemctl daemon-reload`, so the installer masks the service and
   initializes again instead of refusing an installed unit;
5. unmount the data volume (`umount /srv/superbench-data`), then recreate the
   data filesystem as in
   [Recover a partial initialization](#recover-a-partial-initialization) and
   mount it again: its quota owner anchor belongs to the removed ledger, and
   `mkfs.xfs` must never run on a mounted filesystem;
6. rerun the same installer command, `--storage` included, from the new revision.
   Its executables differ from the installed ones, so add `--upgrade`, with the
   installed build's `SHA256SUMS` as `--previous`, the new build's as `--sums`
   and a new `--backup` directory
   ([Upgrade the executables](#upgrade-the-executables)). Leave out
   `--activation` if you have edited `/etc/superbench/activation.json`;
7. rerun `bench configure-host` as the service account, with the same options as
   in the first install (below), before the first start: the new filesystem has
   none of the fixed shared store and mirror projects or their directories, and
   `configure-host` applies them;
8. start the service with every switch off, then turn on the switches
   ([Activation](#activation)).

The same refusal on a host initialized by the current revision means the storage
really changed: another filesystem is mounted, or the policy, ledger or anchor
differs. Do not reinitialize a host whose data you still need; restore the
original volume and files instead.

**An existing host with a legacy ledger** cannot turn on `fresh_payload`; benchd
refuses to start with it (see [Activation](#activation)). Either keep the switch
off, or rebuild the host's storage: checkpoint and release the work you want to
keep, stop and disable the service, keep a backup of `/etc/superbench`,
`/var/lib/superbench` and `/var/lib/superbench-quota`, then remove the installed
files, the state, the ledger and the storage policy, recreate the data
filesystem (old quota projects on it also refuse initialization) and install
again with `--storage`. Do not delete a ledger to get past a refusal on a host
whose data you still need.

On an indexed host the helper still applies the two fixed shared projects for
`configure-host` and admission, but it refuses an unscoped bench allocation or
release: every bench effect needs its operation's identity. Preserve reserve
space; do not recursively chown the volume. Configure fresh state as the
service account:

```sh
sudo -u superbench /usr/local/bin/bench configure-host \
  --state /var/lib/superbench/state --data /srv/superbench-data \
  --quota-helper /usr/local/libexec/bench-quota \
  --min-data-free 1073741824 --min-state-free 536870912
```

Edit root-owned `/etc/superbench/benchd.env`. It is operator configuration:
the installer creates it once and afterwards only validates it, so your edits
survive reruns and `--upgrade` (see [Upgrade the executables](#upgrade-the-executables)):

```ini
BENCHD_OPERATOR_UIDS=0
BENCHD_READER_UIDS=
BENCHD_MAX_ACTIVE=8
BENCHD_RETENTION_INTERVAL=1m
BENCHD_MIRROR_TIMEOUT=2m
```

Add the actual Node process UID to the comma-separated operator allowlist when
it is authorized to mutate benches. Separately give that process filesystem
access through the service group. The socket parent is 0750 and socket 0660;
group membership alone grants no API authority. The daemon UID is not implicitly
an operator. Keep daemon state private. Supply repository credentials through the
approved service-account credential mechanism, never a worker prompt, repository,
tracked environment file or Node handoff.

The rehearsal operator starts the service explicitly:

```sh
systemctl enable --now superbench.service
/usr/local/bin/bench host-status --socket /run/superbench/benchd.sock
systemctl status superbench.service
journalctl -u superbench.service --no-pager
```

Clients receive only the static error their protocol defines, such as
`operation_failed`. benchd writes the cause of every failed operation, and of
every outcome it could not record, to its journal as one line:

```text
operation failed: api=v2 operation="create" request_id="fresh1-create" key="fresh-1" phase="materializing" code=operation_failed cause="fixed-helper operation failed: exit status 1: \"bench-quota: …\""
```

`phase` is the workspace phase the response reports (`-` when there is none). The
cause is the error chain, at most 1 KiB, with the quota helper's own refusal line
and with repository URL credentials and queries removed. A line never holds the
request body, lease tokens, command arguments or run output. Find one with
`journalctl -u superbench.service --grep 'operation failed'`.

The installed wrapper discovers the delegated cgroup from the running service.
Keep `Delegate=yes` and the reviewed managed helper boundary. Do not change the
unit's privilege restrictions independently of the helper installation. Require
an actual Linux managed host-status response; service activity alone is not
managed readiness or proof that a previous execution has stopped.

### Activation

benchd reads the default-off v2 switches only from
`/etc/superbench/activation.json`. No request, environment variable, `benchd.env`
entry or command-line flag can set them. The file is a JSON object with the exact
version, any of nine switches, each a literal `true` or `false`, and two
settings:

```json
{
  "version": "superbench.activation.v1",
  "fresh_payload": false,
  "finite_io": false,
  "receipt_lookup": false,
  "cancellation": false,
  "registration_observation": false,
  "remote_access": false,
  "remote_watchers": false,
  "remote_keys": false,
  "remote_oidc": false
}
```

| Switch | Turns on |
| --- | --- |
| `fresh_payload` | Fresh payload layout for new and recovered workspaces, through the payload helper |
| `finite_io` | The finite-I/O profile on v2 `run` and receipt lookup ([finite I/O](finite-io.md)) |
| `receipt_lookup` | `POST /v2/receipts/lookup` ([receipt lookup](receipt-lookup.md)) |
| `cancellation` | v2 `cancel` and the operation reconciler ([cancellation](operation-cancellation.md)) |
| `registration_observation` | `POST /v2/registrations/observe` |
| `remote_access` | The certificate-only SSH listener on `remote_fleet_address`, the `/v2/remote/*` socket routes and `bench-sftp` sessions (the "Remote access" docs page). Off, benchd opens no TCP listener. |
| `remote_watchers` | Read-only watchers: the `/v2/remote/grants` and `/v2/remote/watch` socket routes, watch grants and 15-minute read certificates ([Remote access](#remote-watchers-policy)). Requires `remote_access`. Off, those routes answer `watchers_off` and no policy file is read for them; benchd still fences leftover watch scopes, which reads `remote_watch_scopes` at every start with `remote_access` on and around every archive and reclaim while `<state>/remote` exists. |
| `remote_keys` | The operator key list: `keys` entries in `/etc/superbench/remote-policy.json` and the `credential` SSH user, which gives a listed key its own watcher or writer certificate with no access to the socket; and `bench workspace remote-policy` ([Remote access](#remote-keys-policy)). Requires `remote_access`; a read also needs `remote_watchers`. Needs no schema change and no `bench migrate`. |
| `remote_oidc` | OIDC issuers: `issuers` entries in `/etc/superbench/remote-policy.json` and the door's `oidc read` or `oidc write` command, which gives any key (listed or not) a certificate for a valid token from a trusted issuer ([Remote access](#remote-oidc-policy)). Requires `remote_access`; a read also needs `remote_watchers`. Needs no schema change and no `bench migrate`. |
| `remote_access_public` | A second, public SSH listener on `remote_public_address`, with per-source failure limits and its own caps. It shares the CA, host key, grants and leases with the fleet listener (see "Public listener" on the Remote access docs page). Requires `remote_access`. Off, there is one listener and no source table. Put it behind your own firewall. |

| Setting | Means |
| --- | --- |
| `fresh_reclaim_idle_hours` | How long a released Fresh bench stays idle before benchd reclaims it: a whole number of hours, `0` (never: reclaim by hand) or `1` to `8760`, for example `"fresh_reclaim_idle_hours": 72`. Omitted, it is `24`. It applies only while `fresh_payload` is on, and is refused without it. |
| `remote_fleet_address` | The one address the remote listener binds: an `ip:port` string such as `"100.64.0.7:2222"`, a specific address with a nonzero port, no zone, never a wildcard. Required with `remote_access` and refused without it. |
| `remote_public_address` | The public listener's address: an `ip:port` string such as `"203.0.113.5:2222"`, with the same rules as `remote_fleet_address`, and different from it (the IPv4-mapped form counts as the same). Required with `remote_access_public` and refused without it. |

An omitted switch is off. An unknown, duplicated or non-boolean key, a
`fresh_reclaim_idle_hours` that is not a whole number from 0 to 8760, a missing or
different version, or trailing data refuses startup. `receipt_lookup` and
`cancellation` also move the socket to the private connection classes. Any of
`receipt_lookup`, `cancellation` and `registration_observation` makes each
connection carry one response (`Connection: close`); `registration_observation`
does this even on its own.

Some switches depend on others. benchd checks these at start, before it opens
the socket, and refuses a file that breaks one:

| Switch | Requires | Why |
| --- | --- | --- |
| `fresh_payload` | `cancellation` | Fresh materialization runs inside the operation scope that only the cancellation path claims. Without it every v2 `create` or `recover` would record a durable `materializing` workspace and then fail. |
| `fresh_payload` | the installed payload policy and service identity | benchd resolves `/etc/superbench/service-identity.json` (with `--identity`, above) for its own uid at start, for the same reason. |
| `fresh_payload` | a ready indexed quota operation journal | benchd reads `/etc/superbench/storage.json` at start and refuses unless it sets `"OperationJournal": "indexed-v2"` and the helper's `operation-info` opens that journal, which needs the ready record of a finished `initialize-indexed` ([Indexed storage](#indexed-storage)). The payload helper refuses anything else, so every Fresh create would stop at `materializing`. |
| `finite_io` | `fresh_payload` | A finite run executes only on a Fresh payload tree. |
| `registration_observation` | `fresh_payload` | Observation reads only a Fresh payload tree. |
| `fresh_reclaim_idle_hours` | `fresh_payload` | Only Fresh benches are reclaimed. Present without it, the file is refused. |
| `remote_access` | `fresh_payload` and `remote_fleet_address` | Sessions run in the Fresh payload layout. The address is refused without `remote_access`. |
| `remote_watchers` | `remote_access` | Watchers use the remote listener and the CA. Refused without it. |
| `remote_keys` | `remote_access` | The credential user is on the remote listener. The file is refused with `remote_keys requires remote_access`. |
| `remote_oidc` | `remote_access` | OIDC runs on the remote listener. The file is refused with `remote_oidc requires remote_access`. |
| `remote_access_public` | `remote_access` and `remote_public_address` | The public listener shares the fleet listener's CA and host key. The file is refused without `remote_access`, or without the address. The address is refused without `remote_access_public`, and when it equals `remote_fleet_address`. |
| `web_relay` | `remote_access`, `remote_watchers`, `remote_keys` and `remote_oidc` | The workspace front's relay keys use the remote listener and need both sign-in sources. Each missing one is refused with `web_relay requires <switch>`. It needs no `web_address` or relay uid and may be on with or without `web`. |
| `receipt_lookup`, `cancellation` | nothing | |

So the registered launch, which needs all five, sets every switch to `true`, and
`receipt_lookup` or `cancellation` may run alone.

**Remote access: deploy requirements.** With `remote_access` on, benchd checks these at start,
before it opens the CA, the host key or the listener, and exits if one is missing:

- the kernel has `mount_setattr` (Linux 5.12 or later). benchd probes the call itself; only a
  kernel that does not know it (`ENOSYS`) is refused;
- `/var/tmp` is a directory, not a symlink;
- `/dev/shm` exists as a directory;
- the data root (`--data`) and the state root (`--state`) are not `/tmp`, `/var/tmp` or
  `/dev/shm`, nor under one of them. The comparison is by path, as written in the unit.

Sessions mount a private tmpfs over each of `/tmp`, `/var/tmp` and `/dev/shm`, so a root under one
would vanish inside every session. The error names the requirement, for example
`remote access deploy requirement not met: /var/tmp must be a directory, not a symlink`; benchd
exits with it, and systemd's restart loop keeps refusing until the host is fixed or
`remote_access` is turned off. With `remote_access` off nothing is checked. `bench-sftp` is a new
installed executable, `/usr/local/libexec/bench-sftp`; the installer places it with the others.
Any other remote-access failure at start, such as an address that cannot be bound, also stops
benchd rather than leaving it up without the door.
The fleet address itself need not exist yet: benchd binds it with `IP_FREEBIND` /
`IPV6_FREEBIND`, so it starts and listens on that exact address even before the tailnet brings it
up, and serves it from the moment it arrives. The unit needs no ordering on the tailnet. A bind
error for any other reason, such as the address already in use, still stops benchd.

<a id="remote-watchers-policy"></a>
**Watchers and the coordinator ceiling file.** With `remote_watchers` on, benchd reads
`/etc/superbench/remote-policy.json` at start. It is optional: a missing file means no suite
coordinator, and only an operator can add grants. When present it must be a single-link regular
file of at most 64 KiB, owned by root:root with mode 0644 (not group- or world-writable), under root-owned
directories, with the same checks as `activation.json`; otherwise benchd refuses to start. Edit it,
then run `bench workspace remote-policy --socket /run/superbench/benchd.sock reload`, which applies it without a
restart (a restart also does; before this release a changed ceiling needed one). With `remote_watchers`, `remote_keys` and `remote_oidc` all off the
file is never opened. Give every suite coordinator an entry: a suite node whose uid is in
`BENCHD_OPERATOR_UIDS` and has no entry grants as an operator, with no expiry required, no labels
checked, and every grant listed and removable.

<a id="watchers-host-requirement"></a>
**Watchers need the data root reachable at one place only.** A watcher's session covers
`/srv/superbench-data` with an empty tmpfs and mounts only its own bench, read-only, back under it;
every other mount benchd's mount namespace has stays visible to the session. So no other mount may
show the data root, or any part of it, at a path outside `/srv/superbench-data`, writable or not:
not a bind mount of the data root or of a directory above it, not the same volume mounted a second
time, and not an ostree host's `/sysroot` (Fedora CoreOS and IoT keep the physical root there, and
`/var` is a bind of a directory under it). Through such a mount a watcher, which runs as the payload
account that owns every bench, could write its bench and read or write every other one. With
`remote_watchers` on, benchd reads its own `/proc/self/mountinfo` at start; when another mount of the
data root's filesystem shows the data root outside it, or the table cannot be read, benchd serves
writers but no watcher, and logs one line naming that mount:
`remote access: watchers refused, writers still served: /mnt/data is another mount of the data
root's filesystem and shows /srv/superbench-data outside it; remove it to serve watchers`. The grant
and watch routes then answer `watchers_off`. The managed layout (its own XFS volume at
`/srv/superbench-data`, and the unit's own `ReadWritePaths` and `PrivateTmp` mounts) passes.
The check runs only at start: a mount made later reaches every later watcher session, so after
changing mounts, restart benchd. It compares device numbers, so it does not detect a view of the
data under another device (a bindfs or other FUSE mount, an overlayfs with the data root or a
directory above it in a layer, an NFS or virtiofs re-export, a loop or snapshot mount of the
volume); such a view is forbidden all the same.

```json
{
  "version": "superbench.remote-policy.v1",
  "coordinators": [
    {"name": "pipeline", "uid": 994, "ceiling": ["board=*", "card=card_ABC123"], "max_grant_hours": 24}
  ]
}
```

- `name` is lowercase letters, digits and `-`, up to 32 characters, and unique. `uid` is the
  coordinator's uid on benchd's socket, unique, greater than 0.
- `ceiling` is 1 to 32 label selectors, `key=value` or `key=*` for any value. A coordinator may
  grant watching only on workspaces whose labels it set itself and that match a selector, on key and
  value.
- `max_grant_hours` is optional: 1 to 168, default 24. A coordinator's grant must expire within it.
- Unknown keys are refused. The `keys` list is unused unless `remote_keys` is on, and `issuers` unless `remote_oidc` is on (below).
- Coordinator grants bind by `name`. Renaming a coordinator, or changing its uid, re-scopes its label
  grants; a bench-scope grant it made fails closed. Operator grants are unaffected.

<a id="remote-keys-policy"></a>
**The operator key list.** With `remote_keys` on (it requires `remote_access`; a read request also
needs `remote_watchers`), benchd reads the same `/etc/superbench/remote-policy.json` at start, with
the same checks: root:root, mode 0644, a single-link regular file of at most 64 KiB under root-owned
directories. A refused file stops benchd from starting. The file takes an optional `keys` array beside
`coordinators`:

```json
{
  "version": "superbench.remote-policy.v1",
  "coordinators": [],
  "keys": [
    {"name": "alice-laptop", "principal": "alice", "public_key": "ssh-ed25519 AAAA...",
     "grants": [{"mode": "read", "scope": "label:team=web"}]}
  ]
}
```

- `name` is lowercase letters, digits and `-`, up to 32 characters, unique. `principal` is 1 to 128
  characters (letters, digits and `._@:+-`, starting with a letter or digit). `public_key` is one
  bare `ssh-ed25519` or `ecdsa-sha2-nistp256` line, and no two entries share a key. At most 128
  keys and 32 grants per key.
- A grant is `{"mode": "read" | "write", "scope": "bench:<id>" | "label:<key>=<value>"}` and never
  expires. A `write` grant needs a principal that is a valid lease holder name
  (`A-Za-z0-9_.:/-` only), and the key can write only while the lease is held with that principal
  as holder.
- With `remote_keys` off, `keys` is unused: nobody is listed.
- **Apply a change without a restart:** `bench workspace remote-policy --socket
  /run/superbench/benchd.sock reload` re-reads the file with the same checks, and `show` prints what is
  in force. A refused file keeps the running policy, but **a missing file is not refused**: it reloads as an
  empty policy, drops every coordinator and key, and the next sweep cuts their sessions and
  certificates. Edit the file in place; never move it away before a reload.
  To empty it on purpose, write `{"version": "superbench.remote-policy.v1", "coordinators": []}`.
  A reload cuts, within about a second, the
  sessions and certificates issued under a removed or changed key's grants; a certificate issued
  under an operator's `remote-grant` is not cut by it. A removed writer's leftover processes end when
  its lease is ended by `release` or `stop`.
- The credential door has no per-key rate limit, only at most 8 concurrent connections of 30 seconds
  each. Every issued certificate writes an audit row (OIDC ones too: principal, grant, fingerprint, mode, never the token); refused requests are not audited.
- This release adds **no schema change and no `bench migrate`**: upgrade the
  executables as usual, add `remote_keys` and the `keys` entries, and restart.

**Rollback to v0.0.4.** v0.0.4 refuses both the activation key `remote_keys` and the policy file's
`keys` array (`unknown key`), and does not start. So, in this order: stop the unit, remove
`remote_keys` from `/etc/superbench/activation.json` and the `keys` array from
`/etc/superbench/remote-policy.json` (or put back the copies from before you added them), then
reinstall the v0.0.4 executables with `install.py --upgrade` as under
[Upgrade the executables](#upgrade-the-executables), then start the unit. The state needs no restore:
the schema is unchanged.

<a id="remote-oidc-policy"></a>
**OIDC issuers.** With `remote_oidc` on (it requires `remote_access`; a read request also needs
`remote_watchers`), benchd reads the same `/etc/superbench/remote-policy.json` at start, with the same
checks, and the optional `issuers` array beside `coordinators` and `keys`. Any key, listed or not,
may then run `oidc read|write WORKSPACE` at the `credential` user with a token on standard input
and gets a certificate for that key. The whole model is in
the "Remote access" docs page (section "OIDC issuers"); this is the
operator's reference.

```json
{
  "version": "superbench.remote-policy.v1",
  "coordinators": [],
  "issuers": [
    {"name": "idp", "issuer": "https://id.example.com",
     "audience": "https://h-0f3a9c.hosts.example",
     "jwks_uri": "https://id.example.com/keys",
     "max_token_seconds": 900,
     "rules": [
       {"match": {"groups": "bench-writers"},
        "grants": [{"mode": "write", "scope": "label:team=web"}]}
     ]}
  ]
}
```

| Field | Rule |
| --- | --- |
| `name` | Required. Lowercase letters, digits and `-`, up to 32, unique. The principal is `<name>:<sub>`. |
| `issuer` | Required. An `https://` URL, compared exactly with the token's `iss`, unique. |
| `audience` | Required. 1 to 256 printable ASCII characters; the token's `aud` must equal it or contain it. Use a different one per bench host, and have the issuer put one audience in each token: a token listing several hosts works once at each. |
| `jwks_uri` or `jwks` | Exactly one. `jwks_uri` is an `https://` URL; `jwks` is an inline JWK Set of 1 to 16 keys, checked at load. |
| `max_token_seconds` | Optional, 60 to 3600, default 900: the largest `exp - iat` accepted. |
| `rules` | Optional, 0 to 64. Each is a `match` (1 to 8 claim names with string values; `iss`, `aud`, `exp`, `nbf`, `iat`, `jti` not allowed) and 1 to 32 `grants`, as for `keys`. A claim matches when it equals the string or is an array containing it; all entries must hold. |

At most 8 issuers. An unknown, duplicate or missing field refuses the file.

- **Reload.** `bench workspace remote-policy --socket /run/superbench/benchd.sock reload` applies a
  changed `issuers` array (a refused file keeps the running policy; a missing file is an empty policy,
  as above). Within about a second it cuts the sessions and certificates issued under a removed or
  edited rule or issuer. Edit the file in place.
- **`show`.** `remote-policy show` lists each issuer: name, issuer, audience, key source
  (`jwks_uri` or `inline (N keys)`), `max_token_seconds`, each rule with its ID, match and grants,
  and the state of its key set: when it was last fetched, how many keys, and the class of the last
  error. Nothing in it is secret.
- **Rights are bounded by the certificate:** at most 15 minutes for read, 30 for write; a token is
  single use; a write also needs the lease held for the principal. Issuer grants live in memory and
  are dropped when benchd restarts, so callers ask again.
- **Replay memory is lost on restart:** a token can be accepted once more within its lifetime after a
  restart. It holds at most 32 live tokens per principal (past that, that principal alone is refused
  `unavailable`, logged `rate`) and 4,096 in all.
- **Principals are plain strings.** A key-list principal `idp:alice` and issuer `idp`'s subject
  `alice` are the same principal for operator grants, leases and audit rows. Choose issuer names
  that no key-list principal or lease holder starts with (as `<name>:`) unless they are meant to be
  the same person.
- **The policy file must not be group- or world-writable.** Whoever can write it, or the issuer's key
  set, decides who may log in. benchd refuses a file that is.
- **benchd needs outbound HTTPS to the `jwks_uri`** (system root certificates, no proxy, no
  redirects, 5 seconds, 64 KiB). On a host with no outbound network, use inline `jwks` and reload to
  rotate. The keys are fetched on the first token, never at start, so an unreachable issuer does not
  stop benchd; its tokens are refused `unavailable` once the last good set is 24 hours old.
- **The fleet listener has no per-source limit.** An unlisted key can hold one of the 8 door slots
  for up to 30 seconds without sending a token. Keep the fleet listener on a private address. The
  public listener does have per-source limits (see "Public listener" on the Remote access docs page).
- **Leave `remote_oidc` off until a rule or grant needs it.** With it on and an issuer configured,
  any key reaches the door's `oidc` command even when no rule gives anything (bounded by the 8
  slots of 30 seconds, and one key-set fetch per issuer every 30 seconds). With it off, an unlisted
  key is refused at authentication.
- This release adds **no schema change and no `bench migrate`**: upgrade the executables, add
  `remote_oidc` and the `issuers` entries, and restart.

**Rollback to v0.0.5.** v0.0.5 refuses both the activation key `remote_oidc` and the policy file's
`issuers` array (`unknown key`), and does not start. So, in this order: stop the unit, remove
`remote_oidc` from `/etc/superbench/activation.json` and the `issuers` array from
`/etc/superbench/remote-policy.json`, reinstall the v0.0.5 executables with `install.py --upgrade` as
under [Upgrade the executables](#upgrade-the-executables), then start the unit. The state needs no
restore: the schema is unchanged.

**Rollback to v0.0.6.** v0.0.6 refuses the activation keys `remote_access_public` and
`remote_public_address` (`unknown key`), and does not start. So, in this order: stop the unit, remove
both keys from `/etc/superbench/activation.json`, reinstall the v0.0.6 executables with
`install.py --upgrade` as under [Upgrade the executables](#upgrade-the-executables), then start the
unit. The state needs no restore: this release adds no schema change, and the source table lives in
memory only.

**Schema 31.** Remote access comes with state schema 31, and the upgrade to it is required on
every activated host, with remote access on or off: run `bench migrate` with the unit stopped
before the first start, as [From v0.0.2](#upgrade-the-executables) describes. Once the state is
current, adding `remote_access` and `remote_fleet_address` needs only a restart.

**Schema 32.** Watchers come with state schema 32, which adds the grant and watch scope tables and
the mode, access, grant and principal columns on the certificate and session audit tables (labels
live in the workspace record). The upgrade to it is a one-time migration on **every activated host, even with every
flag off**: an activated benchd never migrates, so without it benchd refuses to start. With every
flag off on a host that never had remote access, nothing new runs but `create --label` (it only
records labels) and one `stat` of `<state>/remote` per archive and reclaim; the cost is the one
migration step. With `remote_watchers` off, benchd still fences any leftover watch scopes, one read
of `remote_watch_scopes` each time: at start whenever `remote_access` is on, and around every
archive and reclaim (idle reclaim included) whenever `<state>/remote` exists, that is whenever remote
access is or was enabled. See
[From v0.0.3](#upgrade-the-executables). Once the state is current, adding `remote_watchers` needs
only a restart.

While `fresh_payload` is on, benchd refuses a v1 `create` or `recover` before any
bench effect (no creation intent, allocation or bench record), with `409 conflict`
and the message `scalar benches cannot be created while fresh_payload is active;
use the workspace API`. The request's receipt is still recorded, so retrying the
same `request_id` replays the same 409. The indexed journal that `fresh_payload`
needs refuses the unscoped bench allocation a scalar create makes, so the create
would otherwise fail after recording its intent. Other v1
operations on existing scalar benches are unchanged. Separately, v1 has no
capacity code: a v1 create that would take the volume past its reservations (every
bench reserves its full `BenchBytes`) returns `operation_failed`, and only the
journal line says `capacity_exhausted`.

When the file exists, benchd refuses to start unless it is a single-link regular
file of at most 4 KiB, owned by root and not group- or world-writable, and every
directory from `/` to `/etc/superbench` is owned by root without group or world
write. Symlinks are never followed. A missing file, or a missing
`/etc/superbench`, keeps every switch off whatever those directories look like,
and the daemon behaves exactly as without this feature. benchd runs as the
`superbench` account, so it must be able to search `/etc/superbench` (the
installer creates it with mode 0755). If it cannot, benchd cannot tell whether
the file exists and refuses to start. At start
benchd logs one line with the effective switches, for example
`activation: fresh_payload=false finite_io=false receipt_lookup=false cancellation=false registration_observation=false fresh_reclaim_idle=0s remote_access=false remote_fleet_address=- remote_watchers=false remote_keys=false remote_oidc=false remote_access_public=false remote_public_address=-`
(with `fresh_payload` on and the setting omitted, `fresh_reclaim_idle=24h0m0s`).

**Existing non-Fresh workspaces.** `fresh_payload` changes only new v2 `create`
and `recover`. A v2 workspace that completed in the non-Fresh layout before the
switch went on (for example one created with `cancellation` on and
`fresh_payload` off) keeps that layout and can still be leased while Fresh is on:
lease, setup, run, checkpoint, release and stop work as before. This is
intended, so that work in flight is not stranded, but that workspace gets none of
the Fresh guarantees: its commands run as the `superbench` account rather than
the payload account, without the payload helper, and finite I/O and registration
observation do not apply to it. It is never converted in place. To move the work
to the Fresh layout, checkpoint and release it, then create a new workspace from
the checkpointed branches. An incomplete non-Fresh workspace is not adopted
either (see [Current gaps](#current-gaps)).

**Cancellation and receipt lookup are API-only.** The `bench` CLI has no cancel
or receipt-lookup command: both exist for the coordinator, which sends them over
the socket. An operator who needs one uses an HTTP client on
`/run/superbench/benchd.sock`: `POST /v2/operations` with `"operation":"cancel"`
for [cancellation](operation-cancellation.md), or `POST /v2/receipts/lookup`
for [receipt lookup](receipt-lookup.md). Each names the original request ID and
the typed digest of the original request, so keep the exact original request
(the CLI's `--request-id` sets the ID). Cancelling a request ID that was never
dispatched still records the cancellation, so that ID cannot be used afterwards.

An activated daemon never migrates its state. After installing or upgrading
benchd, and before starting it with any switch on, bring the state current with
the unit stopped: `sudo -u superbench /usr/local/bin/bench migrate --state
/var/lib/superbench/state --data /srv/superbench-data`. Otherwise benchd refuses
with `activated paths need state migrated by a start without them` before it
opens the socket. A start with every switch off also migrates, but it opens the
socket with every switch off: while it runs, a connected AgentPod Node could have
a v1 `create` admitted, which `fresh_payload` normally refuses. If you use it,
stop the Node first. Restart the service to apply any change. Turning a switch off later stops
new work on that path; it does not erase obligations already recorded.

### Shared package store

A managed install (fresh with `--prepare`, or `--upgrade` on the live root) also places
`/usr/lib/sysusers.d/superbench-cache.conf` and creates the `superbench-cache` account from
it: a no-login system account with home `/nonexistent`, its own group with no members, and no sudo
rule. It owns the shared read-only package store Fresh workspaces install from
([caches](caches.md#the-shared-read-only-store)); the payload helper drops to it only to fetch a
committed lockfile into the store, with scripts off. An existing `superbench-cache` that is not
such an account, or that shares the daemon's, payload's or web's uid, refuses before anything is
written. If the account cannot be created, the installer prints `warning: the superbench-cache
account could not be created or is not ours …` and installs everything else; Fresh workspaces then
keep their own caches. Fix the account and rerun the same command.

The store itself is off until the storage policy gives it a budget. With the service running or
not, as root:

1. Add `"PayloadStoreBytes"` and `"PayloadStoreInodes"` (both; whole KiB and a positive count) to
   `/etc/superbench/storage.json`, keeping its mode (0644) and owner (root). They are not part of
   the ledger's pinned binding or the helper's storage authority, so no existing allocation or
   operation record changes.
2. Run `/usr/local/libexec/bench-quota apply shared payload-store`. It allocates
   `/srv/superbench-data/payload-store` as XFS project 102 with those caps, root-owned and empty;
   the first fetch hands it to `superbench-cache` (mode 2750, group `superbench-payload`).

Without the budgets `apply shared payload-store` refuses and nothing changes. Once allocated, the
store's ledger row pins its caps: changing them later is an explicit migration, as for the other
shared caps. A rerun of `install.py --storage` compares the policy it would write, so give it the
same budgets file, the store's included.

### SuperBench web

`bench-web` serves SuperBench web, the read-only bench pages, on `web_address`. A managed
install (fresh with `--prepare`, or `--upgrade` on the live root) places:

| Path | What it is |
| --- | --- |
| `/usr/local/bin/bench-web` | The server. |
| `/etc/systemd/system/superbench-web.service` | Its unit: `User=superbench-web`, `SupplementaryGroups=superbench`, after and requiring `superbench.service`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `NoNewPrivileges=yes`, no capabilities, `ReadOnlyPaths=/etc/superbench`, `StateDirectory=superbench-web` (mode 0700, for `web_acme`'s certificates). |
| `/etc/systemd/system/superbench-web.service.d/bind-port.conf` | Only when the activation file sets `web_acme` or a `web_address` port below 1024: grants `CAP_NET_BIND_SERVICE` and nothing else (`CapabilityBoundingSet=` and `AmbientCapabilities=`). Removed by the installer otherwise. |
| `/usr/lib/sysusers.d/superbench-web.conf` | The `superbench-web` system account (nologin, its own group), a member of `superbench` so it can reach the socket. |

The installer creates the account after the `superbench` account and writes its uid, and only
its uid, into `/etc/superbench/benchd.env` as `BENCHD_WEB_RELAY_UID`: appended to an operator's
file that lacks it, filled in when empty, kept when it already matches. benchd reads it from the
environment (`--web-relay-uid`), and answers `/v2/web/*` for that uid alone. An existing
`superbench-web` account that is not a nologin system account with its own group, or a
`benchd.env` naming another uid, refuses before anything is written. If the account cannot be
created, the installer prints `warning: the superbench-web account could not be created … web
cannot be turned on` and leaves the setting empty; everything else is installed, and benchd with
`web` on refuses to start with `web requires --web-relay-uid (BENCHD_WEB_RELAY_UID)`. Fix the
account and rerun the same command.

**Off costs nothing.** The unit is installed, never enabled or started by the installer. Even
started, with `web` off `bench-web` logs `web is off` and exits 0.

**Choosing how browsers reach it.** Every address off loopback needs `web_public_url`, the
`https://` DNS name browsers use (never an IP address): the sign-in return address
(`<web_public_url>/callback`, which you register with each issuer), the same-origin checks and the
`bench web-login` link all use it. Pick one of:

- **Private network or tailnet, your own certificate.** `web_address` is the private or tailnet
  address, with `web_tls_cert` and `web_tls_key` for the name in `web_public_url`.
- **Public hostname, its own certificate.** Point an `A`/`AAAA` record at the host (for example
  `<host>.example.org`), allow inbound 443, and set `web_acme` with
  `web_address` on port 443. `bench-web` gets a Let's Encrypt certificate for that one name through
  the TLS-ALPN-01 challenge on port 443 (no port 80 listener) and keeps it in
  `/var/lib/superbench-web/acme`. No TLS files. A public `web_address` also needs
  `remote_access_public`.
- **Behind your reverse proxy or tunnel.** `web_address` on loopback (plain HTTP), `web_public_url`
  the proxy's name. `bench-web` then takes the viewer's address from the right-most
  `X-Forwarded-For` entry, only from a loopback connection; configure the proxy to append it. The
  strongest setup puts a sign-in gate at the edge (the proxy's or tunnel's access check) in front.

Every response then carries `Strict-Transport-Security: max-age=31536000`. Key links
(`bench web-login`) work only for viewers on loopback, private, link-local or tailnet addresses;
viewers on public addresses sign in with an issuer.

**Turning web on.**

1. Unless you use `web_acme` or a loopback `web_address`, bring a certificate and key for the
   `web_public_url` name (the installer creates none). The key must be readable by
   `superbench-web` and no one else:

   ```sh
   install -d -o root -g root -m 0755 /etc/superbench/web
   install -o root -g superbench-web -m 0640 /path/to/web.key /etc/superbench/web/tls.key
   install -o root -g root -m 0644 /path/to/web.crt /etc/superbench/web/tls.crt
   ```

   Keep them under `/etc/superbench/` (read-only in the unit) or at another path outside
   `/home`, `/root`, `/run/user`, `/tmp` and `/var/tmp`: the unit hides the first three and gives
   `bench-web` its own `/tmp` and `/var/tmp`. Copy a key out of a root-only certificate store
   rather than linking to it.
2. With both units stopped, add the keys to `/etc/superbench/activation.json`. `web` needs
   `remote_access`, `remote_watchers`, and `remote_keys` or `remote_oidc`; a public address also
   needs `remote_access_public`. On a tailnet with your own files:

   ```json
   "web": true,
   "web_address": "100.64.0.7:8443",
   "web_public_url": "https://bench.example.org:8443",
   "web_tls_cert": "/etc/superbench/web/tls.crt",
   "web_tls_key": "/etc/superbench/web/tls.key"
   ```

   On a public hostname with its own certificate:

   ```json
   "web": true,
   "web_address": "203.0.113.5:443",
   "web_public_url": "https://<host>.example.org",
   "web_acme": true,
   "web_acme_email": "ops@example.org"
   ```

   Behind a proxy: `"web_address": "127.0.0.1:8080"` and `"web_public_url":
   "https://bench.example.org"`.

   Then set the `web` block of `/etc/superbench/remote-policy.json` and, for OIDC sign-in, each
   issuer's `web_client_id`, `authorization_endpoint` and `token_endpoint`.
3. With `web_acme` or a `web_address` port below 1024, have the installer write the port drop-in
   (it grants `CAP_NET_BIND_SERVICE` alone, and removes the drop-in when neither applies):

   ```sh
   python3 deploy/linux/install.py --root / --managed --web-capability
   ```

   `--prepare` and `--upgrade` on the live root do the same from the activation file they find.
4. Check `BENCHD_WEB_RELAY_UID` in `benchd.env` is `id -u superbench-web`, and that uid is in
   neither `BENCHD_OPERATOR_UIDS` nor `BENCHD_READER_UIDS` (benchd refuses that).
5. `systemctl start superbench.service`, then `systemctl enable --now superbench-web.service`.
   `journalctl -u superbench-web` shows `bench-web: serving on …`.

To turn web off, `systemctl disable --now superbench-web.service` and set `web` to `false` (and
remove the other `web_*` settings) before restarting benchd; then run the installer with
`--web-capability` again to remove the port drop-in.

### Adding a host to a workspace front

A workspace front reaches the host over the tailnet with its own key; see
the "Workspace fronts" section of the remote access page in the docs site. The host needs no `bench-web` of
its own for this.

**Order.** Upgrade the host first, to a build that knows relays, and only then add the relay
entry. An older `benchd` refuses a policy file holding a `"kind": "relay"` entry and keeps the
policy that is running, and an older start on a file that holds one cannot use it. The same goes for
`web_client_ids`: write it only after the upgrade.

1. Upgrade the host as above, migrate to schema 35 and start it. Check `bench doctor`.
2. Get the front's public key (one `ssh-ed25519` line) and the front's OIDC client id from whoever
   runs the front.
3. In `/etc/superbench/remote-policy.json` add the relay to `keys`:

   ```json
   {"kind": "relay", "name": "front-1", "public_key": "ssh-ed25519 AAAA... front"}
   ```

   and, for each issuer that signs people in at the front, list the client ids with the host's
   own page first: `"web_client_ids": ["<host page id>", "<front id>"]` (an issuer with only a
   `web_client_id` keeps working; replace it with the list). A host with no page of its own and no
   web issuer fields needs no change here beyond the relay entry, but the front can sign people in
   only through issuers that carry `web_client_ids`, `authorization_endpoint` and `token_endpoint`.
4. In `/etc/superbench/activation.json` set `"web_relay": true`. It needs `remote_access`,
   `remote_watchers`, `remote_keys` and `remote_oidc`; it needs no `web` setting. A relay is
   accepted on the fleet listener only, so the front must be on the tailnet.
5. With the unit stopped, edit both files, then `systemctl start superbench.service`. A host that
   already runs with the switches on can apply a changed policy file with
   `bench workspace remote-policy --socket /run/superbench/benchd.sock reload`; the switch itself
   needs the restart.
6. Add the host's address and host key fingerprint to the front, and confirm the front lists it.
   The connection is recorded in the `remote_relay_connections` table (`remote-status` does not
   list it). Web sessions opened through the front appear in `remote-status` under
   `web_sessions` with `via` set to `relay:<name>`. People sign in at the front through an issuer
   only: a `bench web-login` link works on the host's own page, never through a front.

To remove a front, delete its relay entry and reload: its connections close within a second. To
turn the path off, set `web_relay` to `false` and restart.

## 2. Configure the AgentPod Node

Use an enrolled Linux Node with the intended station and current control pair.
Install its matching `agentpod-bench-worker-linux-amd64` or
`agentpod-bench-worker-linux-arm64` artifact for the host architecture. Record
SHA-256 digests of the **installed bytes** of both worker and running Node.
The coordinator implementation digest refers to the Node executable, not benchd.

Add the following key to the Node's existing private JSON configuration, retaining
its enrollment and other settings:

```json
{"proposedCheckpointRegistry":"/absolute/private/coordinator-registry.json"}
```

On Linux, the default Node configuration is
`$XDG_CONFIG_HOME/agentpod-node/config.json`, or
`$HOME/.config/agentpod-node/config.json` when XDG_CONFIG_HOME is unset, for the
actual Node service account. This is a JSON setting, not an environment switch.
Empty or omitted disables this adapter. Restart the Node to apply configuration.

The registry is a strict JSON object with these fields; there are no extra keys:

| Field | Value |
| --- | --- |
| `version` | `agentpod.private-coordinator-registry.v1` |
| `node_id`, `host_id` | Actual enrolled Node and configured host identities |
| `socket` | `/run/superbench/benchd.sock` for the installation above |
| `data_root` | `/srv/superbench-data` for the installation above |
| `state_root` | Private Node coordinator journal directory, **not benchd's SQLite directory** |
| `intent_root` | Separate private Node adapter intent directory |
| `context_parent` | Separate private Node worker-context directory |
| `worker_path`, `worker_sha256` | Physical installed worker executable and its exact SHA-256 |
| `coordinator_implementation_sha256` | SHA-256 of the actual Node executable |
| `profiles` | One to sixteen explicit local profiles described below |

Use physical absolute paths, private directory mode 0700 and file mode 0600;
symlinks are refused. The three private Node directories must be distinct and
outside `data_root`. Do not reuse SuperBench state or expose these directories to
payloads. The registry is at most 64 KiB. Hash its exact final bytes only after
writing it; that digest is the Hub target's `registry_sha256`.

Each local profile contains `id`, `tenant_id`, `board_id`, `agent_id`,
`station_id`, `checkpoint_repository`, `repositories`, `arguments` and
`environment`. Use actual assigned IDs. Repositories are sorted by logical
`name`; each contains `name`, private clone identity `repository`, `base` and
`object_format` (`sha1` or `sha256`). The checkpoint repository must name a member.
`arguments` is the trusted harness command with an absolute executable as its
first entry; it is not the separate worker executable. Environment keys are
limited to `PATH`, `LANG`, `LC_ALL`, `TZ`, `TERM`. No credentials belong here.

A registry pin does not confer authority. The Node still verifies current
occupancy, managed host state, installed executables and the exact request.
Changing a binary or registry requires corresponding reviewed pins and restart;
do not substitute guessed digests to obtain a readiness response.

## 3. Configure the AgentPod Hub

Only after the accepted decision's enablement gates have been met, configure:

```ini
PROPOSED_CHECKPOINT_COORDINATOR=true
PROPOSED_CHECKPOINT_COORDINATOR_PROFILE_FILE=/absolute/private/checkpoint-profiles.json
```

Only literal `true` enables selection. The profile file and parent must be
physical, owned by root or the Hub service user, and inaccessible to others
(0700 parent, 0600 file). The file is at most 64 KiB and has this envelope:

```json
{"version":"agentpod.checkpoint-profiles.v1","profiles":[]}
```

The empty array is a shape illustration and is **not valid configuration**: supply
one to sixteen strict profiles. Each contains all of:

- `version`: `agentpod.checkpoint-profile.v1`;
- `organizationId`, `sourceTenantId`, `sourceOrigin`, `sourceAudience`;
- `reporterPrincipalId`, `ownerPrincipalId`, `occupantPrincipalId`;
- `agentKey`, `profileKey`, positive `occupancyEpoch`;
- `target`, `repositories`, `checkpointRepository`.

The source origin and audience are exact HTTPS origins without trailing slashes,
paths, queries or fragments. The source tenant is SuperPipeline's tenant;
`target.tenant_id` is AgentPod's local tenant. Map both to the same issuer
organization rather than assuming their identifier strings are interchangeable.
Owner, occupant, station and epoch must describe the actual current control pair.

`target` contains `tenant_id`, `board_id`, `agent_id`, `station_id`, `node_id`,
`host_id`, `registry_sha256`, `coordinator_implementation_sha256`,
`execution_mode` = `linux-cgroup-v2`, `bench_protocol` = `superbench.v2`,
`worker_version` = `agentpod.superbench-worker.v2`, and `worker_sha256`.
Match the Node registry and installed artifacts exactly.

Each Hub repository mapping has `name`, `repositorySHA256`, `provider` (`forge`
or `github`), `repository` (`owner/repo`) and `objectFormat`. Sort by name.
`repositorySHA256` hashes the exact private clone identity in the Node registry;
the public provider/repository allowlist must describe that same repository.
`checkpointRepository` must match the Node and stage policy. Never publish the
private clone identity as checkpoint evidence.

Use the Hub's existing organization-plane issuer configuration and Hub-only
service credential. The selected reporter must be the actual issuer service
principal, authorized for the exact organization and SuperPipeline audience,
with `checkpoints:submit` and `checkpoints:read` and the required product
entitlement. Provisioning remains an operator gate; a profile does not create a
grant. Never copy the reporter credential to the Node, worker or payload.

Restart the Hub after changing or repairing the profile file. It takes an
immutable per-path snapshot, including a failed load. A malformed profile disables
dedicated selection and logs a closed refusal code once; unrelated ordinary
agents continue. Checkpoint-required work must not fall back to generic ACP.
See AgentPod's [checkpoint reporting guide](https://github.com/SuperJackfruitLabs/agentpod/blob/main/docs/contributor/bench-checkpoint-reporting.md).

## 4. Opt in one SuperPipeline board stage

Keep the existing issuer/tenant mapping valid. In the isolated rehearsal
deployment, set all three switches to literal `true`:

```ini
PROPOSED_CHECKPOINT_POLICY=true
PROPOSED_CHECKPOINT_SOURCE=true
PROPOSED_CHECKPOINT_SETTLEMENT=true
```

The switches are independent; none provisions credentials or enables another.
An issuer-authenticated workspace owner/admin applies a policy to the intended
stage through `PATCH /v1/boards/:id/stages/:stageKey`. Agents cannot select their
own reporter. Do not change policy while the stage has active work.

Example request body, with placeholders replaced by actual enrolled identities:

```json
{
  "checkpointPolicy": {
    "version": "superpipeline.checkpoint-policy.v1",
    "kind": "superbench",
    "allowUnchanged": false,
    "repositories": [
      {"name":"app","provider":"forge","repository":"example/app"}
    ],
    "checkpointRepository": "app",
    "reporterPrincipalId": "ACTUAL_ISSUER_SERVICE_PRINCIPAL",
    "nodeId": "ACTUAL_NODE_ID",
    "executors": [{"agentId":"ACTUAL_AGENT_ID","stationId":"ACTUAL_STATION_ID"}]
  }
}
```

Use the complete sorted repository vector matching Hub and Node. A code-producing
stage uses `allowUnchanged:false`; permit unchanged output only through an
explicit verification-stage decision. Never create empty commits to simulate a
change. Leave ordinary stages policy-free; omit `checkpointPolicy` from ordinary
contexts rather than emitting `checkpointPolicy:null`.

The dedicated AgentPod adapter negotiates `superpipeline.checkpoint-claim.v1`
and checkpoint-only selection. It retains source admission before execution and
settles through the service-only checkpoint routes. Generic run completion does
not satisfy a policy-required run. The service endpoints are, under
`/v1/boards/:boardId/runs/:runId`, POST/GET `checkpoint-source`, POST
`checkpoint-settlements` and GET `checkpoint`. Do not manually forge their bodies
to get a card through the gate.

## 5. Rehearsal evidence and stop conditions

The rehearsal owner records the selected source revisions, installed binary and
registry digests, managed host status, current enrollment/control pair, effective
flags and exact stage policy before choosing a real card. The repeatable rehearsal
must observe create, lease, actual harness execution, stopped/fenced writers,
checkpoint with remote confirmation, release and authenticated settlement against
the same claim. Source admission, a checksum or a parked ledger row alone is not
that proof. Report each integration gap instead of weakening a refusal.

On uncertain launch, missing receipt, changed owner, failed checkpoint or lost
reply, retain the exact journals and leases for reconciliation. Do not repeat the
child, delete state, expire a lease by elapsed time, or reset work to force success.
On shutdown, systemd kills the service cgroup; inspect durable recovery before
assuming release. Disabling flags prevents new dedicated work but does not erase
existing obligations. No production tag or deployment is part of this guide.
