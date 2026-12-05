---
title: How SuperBench deploys
description: A merge to main deploys the staging host; a release tag deploys the bench host and then the workspace front. What the upgrade script does, which leases must survive it, how it rolls back, its exit codes, where its logs are and the manual fallback.
status: wet paint
---

SuperBench's own hosts are deployed by its CI. Every deploy, to staging or to the
release's live host, goes through one script, `upgrade.sh`, which ships at the top of the release
archive next to the six commands and `deploy/linux/`. A host therefore runs the upgrade code of
the build it installs.

## Two paths

**A merge to main deploys staging.** The `staging` workflow calls the staging host's door, a
forced-command key that accepts only a commit on main, with that commit. The host builds the
commit's release archive the way a release builds it, labelled with the last tag and the short
commit, runs the `upgrade.sh` from that archive on it, and then moves the staging workspace front
to the new `bench-web`. If the front does not come back healthy, the previous `bench-web` goes
back and the deploy fails.

**A `v<x.y.z>` tag on main deploys the release.** The `Release` workflow checks that the tag's
commit is on main and that main's CI passed for it, builds and attests the archive and its
`SHA256SUMS`, and serves them as a pre-release. Then:

1. **The bench host.** The release door runs the tag's own release script, which makes one
   forced call to the bench host. There, `superbench-upgrade v<x.y.z>` downloads the
   tag's archive and `SHA256SUMS`, refuses unless they match, takes `upgrade.sh` out of the
   archive and runs it.
2. **The release.** Only when the upgrade exits `0` is the release published. The upgrade's own
   checks are the gate: `benchd`'s `/healthz`, the host self-check and the leases. Otherwise the
   release goes back to a draft. On exit `1` the upgrade has already rolled the host back and it
   runs the previous build; on `3` the rollback failed and the host needs a person; on `255` ssh
   could not connect, or the connection dropped, and the host's own log says how the upgrade
   ended.
3. **The workspace front.** When the `Release` run succeeds, the `front` workflow calls the
   front host's door with the tag. It moves the front to the release's `bench-web`, checked
   against `SHA256SUMS`, waits for `/healthz` and the sign-in redirect, and puts the previous
   `bench-web` back if they do not come. The `front` run then fails. By then the release is
   published and the bench host keeps it; only the front is still on the previous `bench-web`.

To retry the front, re-run the failed `front` run. A release run started by hand from the
Actions tab (to finish a draft an earlier run left) does not move the front: run the `front`
workflow by hand from main with the tag, which must be a published release, not a draft or a
pre-release.

The `front` job runs in the same GitHub environment as the release's deploy job, which holds the front host's
address, its key and its pinned host key; the repository variable `FRONT_DEPLOY` turns it on.

## What the upgrade does

`upgrade.sh <dir>` runs as root on the bench host, where `<dir>` holds
`superbench_linux_amd64.tar.gz` and `SHA256SUMS`. In order:

1. Checks the archive against its line in `SHA256SUMS` and unpacks it. Nothing on the host has
   changed yet; a mismatch, or a `benchd` that does not answer, refuses here.
2. Records the sums of the installed executables, whether `superbench-web` is active, and the
   leases `benchd` lists, as late as possible.
3. Stops `benchd`, backs up the state directory and every file in `/etc/superbench`.
4. Installs the new executables with the archive's own installer in `--upgrade` mode.
5. Runs `bench migrate` as the `superbench` user, starts `benchd` and waits for `/healthz`.
6. Runs the host self-check: `benchd` is active, `bench` reports the new build, and `benchd`
   answers its host status.
7. Checks the leases (below).
8. Restarts `superbench-web` if it was active before.

The same build again does nothing harmful: when the installed executables already are this build,
nothing is stopped or backed up. The host must still be healthy, and a stopped `benchd` (left by a
run that died halfway) is migrated and started first.

## Leases survive the upgrade

Leases in SuperBench have no automatic expiry, so an upgrade must not lose one. Every lease
`benchd` lists just before the stop must be listed after the start, held by the same holder. A
lease that is gone, or held by someone else, fails the upgrade, and it rolls back.

The one exception is `benchd`'s own `initialization` lease. `benchd` takes it while it prepares a
workspace and ends it by itself, so its disappearing is not a lost lease.

## Rollback

Any failure after the stop, a signal included, rolls back: the previous executables, the
pre-upgrade state directory and the files in `/etc/superbench` go back, `benchd` starts, and the
script waits for it to be healthy. That covers a migration that ran before the failure, so the
state and the executables always match.

A `superbench-web` that does not restart at the very end also rolls the whole upgrade back,
`benchd` included, though `benchd` itself was healthy. The page must come back with the host.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Upgraded, or the host already runs this build and is healthy. |
| `1` | Not upgraded. Either it refused before `benchd` stopped and nothing changed, or it rolled back to the previous build, which is running and healthy. |
| `2` | Usage: wrong arguments, or not root. |
| `3` | The rollback failed, or a rerun of the same build left `benchd` unhealthy. The host needs a person; the working files stay in `/var/tmp/superbench-upgrade.*`. |

`release.sh` and the bench host's `superbench-upgrade` pass this code through, so the release
workflow fails on `1` and `3` alike. `release.sh` exits `2` on a tag that is not `v<x.y.z>` and
`1` when its targets file is missing or malformed; ssh exits `255` when it cannot connect.

## Logs and backups

On the bench host:

- **The upgrade log.** `/var/backups/superbench-deploy-<UTC ts>.log`, mode `0600`, a new file
  each run. It holds every step and the output of every command. The first line the script prints
  names it; after a failed step, the last lines of the failing command follow on stdout as
  `upgrade: | <line>`. The last line printed is `upgrade: done <old> -> <new>`,
  `upgrade: rolled back to <old>` or `upgrade: ROLLBACK FAILED`.
- **The release door's log.** For a tag, `superbench-upgrade` also writes everything to
  `/var/lib/superbench-deploy/<tag>.log`, beside the downloaded archive.
- **Backups.** The state directory goes to `/var/backups/superbench-deploy-<UTC ts>`, each file in
  `/etc/superbench` to `<file>.pre-deploy-<ts>`, and the replaced executables to
  `/var/lib/superbench-upgrade/deploy-<ts>`. The newest five sets and the newest twenty logs are
  kept.

On the staging host, the whole deploy, build included, goes to
`/var/tmp/superbench-deploy/<UTC ts>-<short sha>.log`.

The CI job's log shows the same lines as they happen. A dropped connection does not stop an
upgrade halfway: it runs to its end, and the host's logs have the rest.

## Manual fallback

When CI cannot reach a host, the pilot guide's
[Upgrade the executables](https://github.com/SuperJackfruitLabs/superbench/blob/main/docs/pilot-installation.md#upgrade-the-executables)
does the same by hand: stop the service, then run the installer from the archive's
`deploy/linux/` with `--upgrade`, `--previous`, `--sums` and `--backup`, migrate, and start it
again. It neither checks the leases nor rolls back by itself. As root on the bench host, the same
script CI uses also runs by hand: `superbench-upgrade v<x.y.z>`.
