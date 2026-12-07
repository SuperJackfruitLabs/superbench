---
title: How SuperBench deploys
description: A merge to main deploys the staging host; a release tag deploys the bench host and then the workspace front. What the upgrade script does, which leases must survive it, how it rolls back, its exit codes, where its logs are, how to turn deploys on and the manual fallback.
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

**A `v<x.y.z>` tag on main deploys the release** (tag deploys are on; how they were switched on
is under [Turning deploys on](#turning-deploys-on)).
The `Release` workflow checks that the tag's commit is on main and that main's CI passed for it,
builds and attests the archive and its `SHA256SUMS`, and serves them as a pre-release. Then:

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
   changed yet; a mismatch, or a `benchd` that does not answer, refuses here. So do a downgrade
   (a plain `x.y.z` build older than the installed one; staging's `<tag>-main.<commit>` builds
   are not ordered) and a release that changes a packaged file (below).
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
run that died halfway) is migrated and started first. `superbench-web` starts again only if that
run found it active: it leaves a mark, `/var/lib/superbench-upgrade/web-was-active`, from the stop
until it ends.

## A release that changes a packaged file

The installer's `--upgrade` mode replaces only the six executables. A release that also changes
another file the installer places (the `superbench` or `superbench-web` unit, the
`superbench-start` wrapper, the sudo rule, or the sysusers or tmpfiles entries) is not deployed by
CI. Before it stops `benchd`, the upgrade compares those files with the archive's, using the
installer's own list, and refuses (exit `1`, nothing changed) with one line per file:

```
upgrade: refused: /etc/systemd/system/superbench.service differs; upgrade by hand
```

Staging then refuses every merge, and a tag goes back to a draft, until the host is upgraded by
hand. As root on the host:

1. Unpack the release archive into a new directory and review the changed files in its
   `deploy/linux/` against the installed ones (`diff -u`).
2. Follow the pilot guide's
   [Upgrade the executables](https://github.com/SuperJackfruitLabs/superbench/blob/main/docs/pilot-installation.md#upgrade-the-executables)
   with that archive's installer and `--upgrade`, after copying each reviewed file from the
   archive's `deploy/linux/` over its installed path (same mode), and run what a changed file needs: `systemd-sysusers` for sysusers, `systemd-tmpfiles --create`
   for tmpfiles, `systemctl daemon-reload` for a unit.
3. Rerun the deploy. The upgrade now finds the same build, checks the host and succeeds.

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

## Turning deploys on

Each path is off until its settings are in place, and tag deploys stay off until a separate
one-line change. Host names, keys and pinned host keys live only in the repository's settings,
never in the repository.

**Staging**, at repository level:

| Name | Kind | What |
| --- | --- | --- |
| `STAGING_HOST` | variable | The staging host's address. |
| `STAGING_SSH_KEY` | secret | The private key its door accepts. |
| `STAGING_KNOWN_HOSTS` | secret | Its pinned host key. |
| `STAGING_DEPLOY` | variable | `on` turns the `staging` workflow on. |

**Tag deploys**, in the GitHub environment that the release's deploy job and the `front` job run
in (`.github/workflows/front.yml` names it):

| Name | Kind | What |
| --- | --- | --- |
| `PROD_HOST` | variable | The host whose release door reaches the bench host. |
| `PROD_SSH_KEY`, `PROD_KNOWN_HOSTS` | secrets | Its door's key and pinned host key. |
| `FRONT_HOST` | variable | The workspace front's host. |
| `FRONT_SSH_KEY`, `FRONT_KNOWN_HOSTS` | secrets | Its door's key and pinned host key. |

The environment's deployment branch policy must allow both the `v*` tags (the release's deploy
job runs on the tag) and `main` (the `front` workflow runs there).

**In order:**

1. Set up the doors on the hosts, then the staging settings, and turn staging on.
2. Watch a few merges deploy, then run the rollback drill: deploy a throwaway commit whose
   upgrade fails on purpose, and check that staging ends on the previous build, healthy, with its
   leases held.
3. Check the bench host by hand: the six executables are installed where the installer puts
   them, `python3` and `sudo` are present, and `bench workspace status --socket
   /run/superbench/benchd.sock` answers as root.
4. Set the tag-deploy settings, then make the one change that turns tag deploys on, in
   `.github/release-config.json`:

   ```json
   "deploy_from_release": true,
   "deploy": { "ssh_command": "superbench" }
   ```

   and set the repository variable `FRONT_DEPLOY` to `on` at the same time, so the front follows
   the bench host. Until then a tag publishes the release and moves no host.
