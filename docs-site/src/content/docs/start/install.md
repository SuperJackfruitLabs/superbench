---
title: Install
description: Download SuperBench's latest release from GitHub, verify it and stage the Linux service for review. An experimental single-host release for Linux amd64, on a disposable or staging host.
status: wet paint
---

The release these docs describe is SuperBench's latest, named in the banner above. It is an
experimental single-host release, not production software: install it on a disposable or staging
Linux host, for trusted repositories only. It is not a supported installation, and there is no
promise of compatibility between releases. Read [Status](/start/status/), the
[Security model](/start/security-model/) and [Limits](/start/limits/) first. What each release
changed, and any upgrade step it needs, is in the repository's
[CHANGELOG.md](https://github.com/SuperJackfruitLabs/superbench/blob/main/CHANGELOG.md).

## What the release contains

Each [GitHub release](https://github.com/SuperJackfruitLabs/superbench/releases/latest) has two
files:

| File | What it is |
| --- | --- |
| `superbench_linux_amd64.tar.gz` | The six commands the managed installer needs (`bench`, `benchd`, `bench-quota`, `bench-payload`, `bench-sftp` and `bench-web`), plus `upgrade.sh` and `deploy/linux/` (the installer and the files it installs). Built with CGO off, so every binary is static, and reproducible from the tag. Releases before v0.0.12 carry fewer commands and no installer. |
| `SHA256SUMS` | The archive's SHA-256 digest. |

A build-provenance attestation for the archive is published with the release. The archive is for
Linux amd64 only: there is no macOS, arm64 or Windows build, and no package for any package
manager. The installer, `deploy/linux/install.py`, is in the archive.

## Before you start

- A disposable or staging Linux amd64 host with systemd, delegated cgroup v2, Python 3, Git and
  sudo. Supervised runs and setup need the delegated cgroup.
- For managed storage (per-bench byte and inode caps), a separately mounted XFS filesystem with
  enforcing project quotas, and the XFS tools. Without it, quotas are recorded and not enforced.
- Direct root (a root login, not `sudo`) for the live installation steps.
- Trusted repositories. Leases are cooperative, and nothing in SuperBench isolates untrusted code.

## Download and verify

With the GitHub CLI, which downloads the latest release when no tag is given:

```sh
mkdir -p /absolute/build && cd /absolute/build
gh release download -R SuperJackfruitLabs/superbench \
  -p superbench_linux_amd64.tar.gz -p SHA256SUMS
sha256sum --check SHA256SUMS
gh attestation verify superbench_linux_amd64.tar.gz -R SuperJackfruitLabs/superbench
```

Or with curl, and the same `sha256sum --check SHA256SUMS`:

```sh
curl -fLO https://github.com/SuperJackfruitLabs/superbench/releases/latest/download/superbench_linux_amd64.tar.gz
curl -fLO https://github.com/SuperJackfruitLabs/superbench/releases/latest/download/SHA256SUMS
sha256sum --check SHA256SUMS
```

To install another release, name its tag: `gh release download TAG …`, or
`releases/download/TAG/…` in place of `releases/latest/download/…`.

Stop if either check fails. Then unpack the archive and confirm the version:

```sh
mkdir -p /absolute/build/bin
tar -xzf superbench_linux_amd64.tar.gz -C /absolute/build/bin
/absolute/build/bin/bench version     # bench, then the release's version without its "v"
```

## Stage the service for review

Stage the managed installation under a private directory with the installer from the same
archive. Staging writes only below that root, creates no account and starts no service:

```sh
cd /absolute/build/bin
python3 deploy/linux/install.py --bin-dir /absolute/build/bin \
  --root /absolute/private/staging --managed
```

Review the staged files, owners, modes, the systemd unit, the wrapper and the sudo rule before
applying anything. Omit `--managed` for an unmanaged host, which installs neither the payload
helper nor its sudo grant.

## Install on the host

The live installation is the repository's
[pilot installation guide](https://github.com/SuperJackfruitLabs/superbench/blob/main/docs/pilot-installation.md),
read at the release's tag, with `/absolute/build/bin` as `--bin-dir`. Read it before installing anything. In
outline:

1. Mount the dedicated XFS data volume persistently, without `nouuid`.
2. Write the reviewed byte and inode budgets to a root-owned file.
3. As direct root, run the installer with `--root /` and `--managed --prepare --identity --activation --storage`.
   It prepares the `superbench`, `superbench-payload` and `superbench-cache` accounts and the directories, writes the
   activation file with every v2 switch off, and does not enable or start the service.
4. Start the service yourself with every switch off, and turn on a switch only after the guide's
   checks for it pass.

To move a host to a newer release, follow the guide's "Upgrade the executables": the installer's
`--upgrade` with `--previous` (the `SHA256SUMS` of the release the host runs), `--sums` and
`--backup`, or the archive's `upgrade.sh`, which [How SuperBench deploys](/start/deploys/)
describes. Read each release's changelog entry first: some releases need `bench migrate` or a
change to the activation file before the first start. A ledger initialized by an earlier,
unreleased revision is refused; the message points to the guide's "Reinitialize the indexed
ledger". A successful install and matching digests are not evidence that a task works end to
end.

## What it does not do

- It runs on one host. Moving a bench to another host is a reviewed administrative step, not
  network coordination.
- It does not isolate untrusted code. Supervised runs are fenced in a cgroup, which is not a
  sandbox. The separate payload account stays off until an operator turns on `fresh_payload`, and
  then every grouped workspace created while it is on runs as that one account; see
  [two benches on one host](/start/security-model/#two-benches-on-one-host).
- Leases are cooperative and never expire on their own.
- Remote access and the web view are built and off by default; each is its own switch in the
  activation file. Suite integrations are not built.

[Status](/start/status/) lists everything that is partial or not built.
