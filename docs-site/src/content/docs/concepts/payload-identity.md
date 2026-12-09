---
title: Payload identity and the fixed helpers
description: The two fixed-policy privileged helpers, bench-quota and bench-payload, and the separate payload account that Fresh workspaces run as, behind the default-off fresh_payload switch.
status: wet paint
---

SuperBench's daemon runs unprivileged. The few things that need root go through two small,
**fixed-policy** helpers that take logical requests, never arbitrary paths, limits or commands. On a
managed host the only sudo rule permits exactly these two executables.

## bench-quota: the quota helper

`bench-quota` (installed as `/usr/local/libexec/bench-quota`) applies and retires XFS project
quotas for benches, the shared store and the shared mirrors. It reads the root-owned policy
`/etc/superbench/storage.json`; paths, byte and inode ceilings and worker ownership all come from
that policy, never from the caller. It uses fixed absolute XFS tools and a fixed environment. A
policy override (`--policy`) is accepted only from a direct root caller, never through sudo.

Its retirement authority is narrow: it removes only an empty logical bench directory, after XFS
reports zero blocks and zero inodes for that allocation. It never deletes files recursively and is
not a tree-deletion interface. See [Quotas, mirrors and stores](/concepts/quotas-and-stores/).

## bench-payload: the payload helper

`bench-payload` (installed as `/usr/local/libexec/bench-payload` on managed hosts) is the boundary for running a task's payload as a separate **payload user**. It is
a dedicated helper, never a daemon:

- It must be a **static** Linux executable (built with cgo off); the installer refuses one with a
  dynamic interpreter or shared-library dependency. On other platforms it refuses with
  `unsupported`.
- It accepts **no command-line arguments**; sudo permits it only with the explicit empty argument
  string. It reads one bounded request frame from standard input.
- It validates its fixed policy, the caller, the cgroup scope and the private payload layout, then
  drops credentials and executes. A credential drop may be irreversible, so on any error it exits
  rather than retrying or restoring privileges, and it prints only a closed refusal code.
- The payload's environment is rebuilt, not inherited: a fixed `PATH`, `HOME` and `TMPDIR` from the
  validated private payload layout, git's global and system configuration turned off, and only a
  small allowlist of locale and CI variables. Daemon credentials, loader hooks, shell startup
  programs and sudo metadata do not pass through.

## When the payload account is used

This is the caveat that travels with the payload identity: **the payload account is off by
default, and when it is on it is one account for every bench on the host.** The managed installer
creates the `superbench-payload` account and, with `--identity`, writes the payload policy and
service registry the helper verifies. Nothing uses them until an operator sets `fresh_payload` in
`/etc/superbench/activation.json` (`internal/activation`). With it on:

- Every grouped workspace created from then on is a **Fresh** workspace: its tree belongs to the
  payload account, mode 0700, and benchd never reads it itself. Initialization, setup, runs, Git,
  checkpoint and release reach it only through `bench-payload`, as the payload account.
- A workspace created before the switch keeps its own layout and its old execution model, and a
  new single-repository `bench create` is refused.
- Some steps refuse a Fresh workspace before touching it: archive, reap, transfer, cross-host
  export, and setup from a lockfile or with `[caches]` (see
  [Repository settings](/reference/repository-settings/#on-a-fresh-workspace)).

With the switch off, supervised commands run with the launching account's authority, inside a
fenced cgroup. That is the boundary described in [Supervised runs and setup](/concepts/supervised-runs/):
lifecycle fencing for trusted commands. With it on, the boundary is the payload account, shared by
every bench, plus the cgroup; [Two benches on one host](/start/security-model/#two-benches-on-one-host)
says what does and does not keep two benches apart. Neither is per-bench uid, mount or network
isolation for supervised runs.

## Session mode and bench-sftp

When [remote access](/concepts/remote-access/) is on, the payload helper also has a session mode
that starts a remote SSH session as the payload user, in a private mount namespace that shows only
its bench, with its own PID, IPC and temporary directories. `bench-sftp`, installed as
`/usr/local/libexec/bench-sftp`, serves SFTP for those sessions and is confined to the bench's
workspace root. Both are part of remote access, which is off by default and requires `fresh_payload`. A session
gets the private namespaces; a supervised run does not.

The session request frame is version 2 and carries one more fixed field, `access`, set only by
`benchd` and never an argument or an environment variable: `write` for a lease holder, `read` for a
[watcher](/concepts/remote-access/#watchers). A frame without it, or with any other value, is
refused. For `read`, the helper mounts the bench read-only and verifies the mount is read-only
before it runs anything, sets the session's home and temporary directory to its private `/tmp`, and
adds `GIT_OPTIONAL_LOCKS=0`. Install `bench-payload` and `benchd` from the same release together: an
older helper refuses the version 2 frame.
