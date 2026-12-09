---
title: Status
description: What SuperBench's latest release, an experimental single-host release, does, what is partial and what is not built, from the repository's changelog and implementation plan.
status: wet paint
---

The release these docs describe is named in the banner at the top of every page: SuperBench's
latest release, the newest one stamped in the repository's
[CHANGELOG.md](https://github.com/SuperJackfruitLabs/superbench/blob/main/CHANGELOG.md), which
lists what each release changed. Every release is an experimental single-host release, not
production software, and the changelog calls the product a prototype: nothing in it has been
proven beyond what the repository's docs describe. The latest GitHub release carries one archive
for Linux amd64 holding `bench`, `benchd`, `bench-quota`, `bench-payload`, `bench-sftp` and
`bench-web`, with the installer, `SHA256SUMS` and a build-provenance attestation;
[Install](/start/install/) shows how to verify and stage it. There is no build for macOS or arm64,
no package, no promise of compatibility between releases and no support commitment.

This page follows the phase table in the repository's
[`docs/implementation.md`](https://github.com/SuperJackfruitLabs/superbench/blob/main/docs/implementation.md),
which is the source of truth; when the two disagree, that file wins and this page is out of date.

"Verified" below means what the repository records: tests in its check suite, or a dated drill
whose output is committed under `docs/`. Several drills ran on disposable Linux hosts, not on a
host anyone relies on. Passing single-host drills are not evidence that a whole phase is done.

## The phases

| Phase | Outcome it requires | Where it stands |
| --- | --- | --- |
| 0 | Host disk alert, a reviewed cleanup dry-run, branch and checkpoint rules for code stages | Partial. A host collector and capacity warning were checked; notification delivery and recovery, real handoff enforcement and an operator-reviewed cleanup remain unverified. |
| 1 | Standalone CLI and host service; durable state and leases; checkpoints and recovery; quotas, shared mirrors and stores; verified archive and reap | In progress. Most of the single-host core is built and tested (below). The acceptance still to prove is listed under [Phase 1 acceptance still to prove](#phase-1-acceptance-still-to-prove). |
| 2 | Suite adapters, a card panel, locality scoring, witness events; a read-only web view, terminal attach and MCP | Partial. A read-only web view with a [live terminal](/concepts/live-terminal/) and `bench attach` are built; suite adapters, the card panel, locality scoring, witness events and MCP are not. Contracts come before consumers. |
| 3 | Remote editor launch or browser IDE; a second-host recovery drill; per-bench isolation (none yet); Salaam layout and execution-host integration | Not built. [Remote access](/concepts/remote-access/) gives a lease holder an SSH session in its bench, which is a step toward it, not the phase. |

## Works in the latest release, with tests or recorded drills

- **Create, lease, checkpoint and release a bench**, with cooperative leases and remote-confirmed
  checkpoints. See [Leases](/concepts/leases/) and
  [Checkpoints](/concepts/checkpoints/).
- **Durable state**: versioned SQLite outside bench data, with creation intents journaled before a
  worktree is made, so an interrupted create can be retried with the same arguments.
- **Supervised runs on Linux**, fenced in a delegated cgroup-v2 scope before checkpoint and
  release. See [Supervised runs and setup](/concepts/supervised-runs/).
- **Managed storage on Linux XFS**: per-bench and shared byte and inode caps through a fixed-policy
  helper, free-space admission, shared mirrors refreshed at acquisition, shared or checkout-local
  caches and bounded run logs. See [Quotas, mirrors and stores](/concepts/quotas-and-stores/).
- **Repository setup hooks** (`.bench/config.toml`), run before work and at creation.
- **The local daemon**, `benchd`, with kernel peer-credential authorization, durable request
  receipts and restart reconciliation. See [The local API](/api/overview/).
- **Grouped workspaces** (several repositories in one bench) through the v2 API and
  `bench workspace`, including complete-vector checkpoints and distinct-ref recovery.
- **Archive and reviewed reap**, with a persisted grace period and an exact approved manifest. See
  [Archive and reap](/concepts/archive-and-reap/).
- **Reviewed log and history collection**, and an automatic log retention policy that stays off
  until an operator approves it.
- **A staged Linux service installer**, checked with a disposable systemd unit. Each release
  publishes the executables it installs, and releases since v0.0.12 carry the installer and
  `upgrade.sh` in the same archive. It is not a
  supported installation: use it on a disposable or staging host.
- **Grouped workspaces under a separate payload account**, behind the default-off `fresh_payload`
  switch. A workspace's tree then belongs to the payload account, and benchd reaches it only
  through the fixed payload helper: setup, runs, Git, checkpoint and release. Released benches are
  reclaimed by `bench workspace reclaim` or the idle sweep. See
  [Payload identity and the fixed helpers](/concepts/payload-identity/).
- **Remote access**, off by default: a certificate-only SSH door for a lease holder, read-only
  watchers, operator keys and OIDC issuers. See [Remote access](/concepts/remote-access/).
- **A read-only web view**, `bench-web`, off by default: signed-in pages for the bench list, a
  bench's changes, timeline, files and logs, and a [live terminal](/concepts/live-terminal/).

## Partial

- **Recovery.** Recovering a bench from its remote-confirmed task branch into a separate, empty
  state and data pair works. Recovery into existing state, missing-checkout and cross-host
  original-ref recovery are not complete, and a second-host recovery drill is Phase 3 work.
- **Payload identity.** The installer creates the separate payload account, and the
  `fresh_payload` switch routes every grouped workspace created while it is on through it, but the switch is off by
  default and every bench on a host shares that one account. What keeps two benches apart is in
  the [Security model](/start/security-model/#two-benches-on-one-host). Benches made by the older
  single-repository `bench create` never use it, and with the switch on a new one is refused.
- **Fresh workspaces.** A Fresh workspace refuses archive, reap, transfer and cross-host export.
  Its setup keeps its caches in the bench itself, with no shared store yet, so each one downloads
  its own dependencies (see
  [Repository settings](/reference/repository-settings/#on-a-fresh-workspace)). A failed Fresh
  bootstrap is recovered by direct-root maintenance. See
  [Fresh allocations and recovery](/concepts/fresh-allocations/).
- **Laptop preparation.** Supervised setup needs Linux. A cooperative path for macOS and Linux
  exists, but it does not fence processes.
- **Moving a bench between hosts.** A reviewed administrative handoff exists. It is unsigned, adds
  no network coordination, and needs both operators to verify each other independently.
- **Contracts.** The v2 grouped request and response shapes are proposed contract data, not
  accepted contracts with consumers.

## Phase 1 acceptance still to prove

The repository's implementation plan lists these before Phase 1 can be called complete. Passing
single-host drills alone is not evidence that they are done.

- The standalone laptop preparation path (supervised hooks currently require Linux).
- The remaining complete multi-repository CLI and service lifecycle.
- Missing-checkout and cross-host original task-ref recovery.
- The automatic completion and archive lifecycle, and broader collection.
- The acquisition, prompt and checkpoint pilot on an opt-in board, after the contract boundaries
  are reviewed.

## Not built

- A supported installation: packages, builds for other platforms, an upgrade promise or support.
- Automatic lease expiry. By design, time alone never ends a lease.
- Suite integrations: adapters, a card panel, locality scoring, witness events and MCP.
- A uid of its own for each bench. Every bench on a host runs as the same payload account, so
  nothing per bench is isolated by uid.
- More than one host working together.
- Collection of shared caches, mirrors and request receipts.
- The suite pilot on an opt-in board.
