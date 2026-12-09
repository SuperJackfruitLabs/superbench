# Phase 1: single-host core

The feasibility spike is complete. Implementation starts with the single-host
Phase 1 core. Phase 0 operational alerts and board rules remain separate work;
no destructive cleanup is authorized by this implementation plan.

## Sequence and acceptance

1. **Durable creation intent (implemented locally).** Persist and fsync the task,
   repository, branch, target path and pinned source SHA before creating a
   worktree. A retry registers only that exact clean checkout. Preserve and reject
   dirty, changed, unjournaled or conflicting checkouts. Retain intents alongside
   state; reviewed archive/reap is implemented; approved automatic log retention is implemented; broader collection remains future work. Creation never resets or deletes conflicting files.
2. **Transactional service storage (implemented, verification below).** SQLite
   versioned schema and legacy import now replace JSON outside bench data; keep journal semantics and state-failure
   regressions. Status is read-only. Partial mirror clones use staged atomic publication and
   bounded abandoned directories; conflicting worktrees remain preserved.
3. **Supervised execution and fencing (implemented for delegated Linux cgroups).**
   Durable run/start/stop state, atomic cgroup placement and descendant fencing
   precede checkpoint/release. Supervisor crash, detached children, cancellation
   and full-state behavior are exercised on Linux. Cross-uid isolation remains pending; delegated service installation is verified; cooperative shell leases are not fenced.
4. **Host storage management (implemented, validation below).** Fixed-policy quota
   helper, reservation ledger, free-space admission, shared caches, frozen pnpm/npm
   setup, atomic mirror publication, acquisition-time remote-tracking refresh and bounded/reserved logs. A staged Linux service installer is now verified separately. Byte and inode limits are enforced and verified.
   Explicit, automatic acquisition and initial creation/recovery setup are implemented
   on Linux; laptop preparation and broader cache/journal collection remain pending.
5. **benchd and local CLI (API and reviewed archive/reap implemented).** Kernel peer uid
   authorization, bounded durable request receipts, strict pinned treaty vectors,
   redacted status and crash reconciliation. See [service verification](service.md).
   Service installation has a verified Linux payload; checkpoint-verified
   archive/reap and approved automatic log retention are verified separately.
   Grouped v2 operations and `bench workspace` now expose the aggregate lifecycle;
   see [workspace API verification](workspace-api.md). Suite consumers remain future
   opt-in integration and the grouped contract remains proposed treaty data.
6. **Suite pilot.** Charter ownership change and treaty API/event contracts before
   adapters; one opt-in board and a clean-checkout verification path. No production
   tag or deployment is part of this local implementation turn.

Phase 2 adds visibility and locality. Phase 3 adds additional hosts and stronger
isolation. Neither is needed to start the Phase 1 core.


## Full implementation scope

The active objective includes every phase in sketchbook's SuperBench proposal.
A core checkpoint does not constitute completion of a phase or the product.

| Phase | Required outcome | Current evidence |
|---|---|---|
| 0 | Host disk alert, reviewed cleanup dry-run, code-stage branch/checkpoint rules | Pilot host collector and capacity warning verified live; Developer Experience checkpoint rules merged in Estate PR #162; seven further code-stage settings applied and read back exactly after Estate PR #164. Notification delivery/recovery, real handoff enforcement and operator-reviewed cleanup remain unverified |
| 1 | Standalone CLI and host service; durable state/leases; checkpoints/recovery; quotas, shared mirrors/stores; verified archive/reap | CLI, journals, SQLite, fenced Linux execution and host storage tested; installer, archive/reap, reviewed log/history collection and approved automatic log retention verified; explicit/automatic setup and creation/recovery warm-up verified on Linux; aggregate lifecycle exposed through v2 API and CLI and reviewed stopped-initialization repair verified on Linux; same-host original task-ref transfer with present or missing checkouts verified; missing-source archive/reap verified separately; laptop preparation, cross-host transfer, broader collection and integration pending |
| 2 | Suite adapters, card panel, locality scoring, witness events; read-only web, file/diff/log/timeline views, terminal attach and MCP | Partial: read-only web (`bench-web`) with changes, timeline, files, logs and a live terminal, and `bench attach`, are released; suite adapters, card panel, locality scoring, witness events and MCP pending; charter/treaty contracts precede consumers |
| 3 | Remote editor launch/browser IDE; second-host recovery drill; per-bench isolation; Salaam layout and execution-host integration | Pending |

For each checkpoint: run required checks, commit in this repository, verify remote
PR state before pushing, and record concrete verification and remaining limits.
Production tags remain operator-only. Cleanup requires a reviewed dry-run list;
keep that approval distinct from permission to implement the product.

## Published checkpoints

The first sixteen implementation PRs are merged into `main`. The entries below
record their original verification and dependency order; references to stacked
PRs describe their publication history.

- `c874bf6`: initial CLI, journaled clean-worktree adoption, failure experiments
  and full phase checklist. Local checks and Forge push CI passed.
- `ea47c2f`: versioned SQLite state, legacy import, rollback and read-only status;
  local race tests, Linux failure tests and Forge CI passed; PR #1 is merged.
- `c1def55`: supervised Linux execution; local checks, staged cgroup tests and Forge
  CI passed; PR #2 is stacked on #1.
- Current storage slice: quota helper, admission, frozen setup, atomic mirrors and
  log budgets; local and staged verification recorded in docs/storage.md.
  `32b3859`, stacked PR #3.
- Local daemon slice: strict local API, authenticated Unix peers, durable receipts
  and remote CLI. Treaty and charter are proposed separately; service PR #4
  passed local and Forge CI plus staged Linux recovery tests. History and
  automatic retention remained pending at that checkpoint.
- Linux service installation: staged payload, private stable account, delegated
  execution and fixed sudo helper verified with a disposable systemd unit.
  No production service was installed or started.
- Reviewed archive/reap: exact file manifests and durable retry intents; managed
  reservations retire only after zero XFS usage. Retained logs, receipts and
  journals still require their own reviewed collection lifecycle.
- Inode quotas: explicit per-project/host counts, direct-root legacy migration,
  pinned state metadata and target revalidation before managed acquisition.
  Actual XFS zero-byte-file limits, migration, overcommit and retirement are verified.

- Approved automatic log retention: explicit policy/initial-batch approval,
  bounded periodic daemon collection, exact persisted batch recovery and a
  disabling gate. Local/Linux required checks, actual cgroup/daemon drills and
  a disposable systemd installation passed. No installed policy was enabled.

- Explicit repository setup: bounded `.bench/config.toml`, durable once receipts,
  per-attempt each hooks and pre-effect invalidation when configuration changes.
  Required local/Linux checks, actual daemon/cgroup setup and execution failure
  drills passed. Automatic acquisition hooks remained pending at that checkpoint;
  see [setup](setup.md) for the subsequent implementation.

- Automatic acquisition preparation: setup-to-command/cooperative handoff holds
  one lease, protects all stage logs and revokes continuation after a successful
  stop. Local/Linux required checks and actual daemon/cgroup failure drills
  passed; creation warm-up and remaining Phase 1 scope stay pending.

- Acquisition mirror refresh: normal lease/run/setup validates the registered
  checkout/mirror and refreshes remote-tracking branches while preserving local
  work. Mirror operations have a configurable deadline; failed refresh grants
  no ordinary acquisition, and local repair stays network-independent.

- Initial creation/recovery preparation: registration reserves ownership before
  setup, success checkpoints/releases, and failure retains evidence and its lease.
  Actual Linux canonical cases, CLI/old-service compatibility and interrupted
  request replay protection passed; see [creation](creation.md).

- Archive grace: a persisted seven-day default deadline binds reviewed v2 plans;
  early reap and caller-shortened deadlines are refused before effects. Schema-8
  SIGKILL intent recovery and managed XFS retirement regressions passed. Read-only
  enforcement is verified in the following checkpoint; automatic completion archive
  remains pending.

- Read-only archives: a durable exact-tree permission intent precedes mode changes;
  pending transitions block acquisition/planning and resume only known changes.
  Reviewed v3 deletion reopens only approved directories. Linux/macOS race checks,
  real SIGKILL/restart, unprivileged write refusal and XFS retirement passed; see
  [archive permissions](archive-permissions-output.txt).

- Repository cache settings: typed sharing flags select fixed shared or
  checkout-local pnpm/npm/Bun/Playwright/Go paths across setup and supervised
  commands. Actual pnpm, daemon handoff, once invalidation, unprivileged service
  and XFS private-cache cap checks passed; see [caches](caches.md).

- Repository quota requests: creation pins a byte request from its source commit;
  managed hosts enforce it within the root ceiling without resizing existing
  allocations. State schema 11 and ledger format 2 preserve old allocations and
  refuse old binaries after upgrade. Request drift blocks new work while repair,
  checkpoint and release remain available. See [quota requests](quotas.md) for
  compatibility and verification.

- Repository archive policy: explicit `branch-merged` policy and recorded
  unmerged-to-merged checkpoint evidence gate the same durable read-only archive
  transition. A bounded daemon loop and local sweep command inspect candidates;
  missing history, uncertain merge state and held/dirty work remain preserved.
  Reviewed reap is still separate. See [automatic archive](automatic-archive.md).

- Multi-repository checkpoint foundation: a pinned complete-vector manifest,
  durable generation journal, member tag pins and a final remote metadata seal
  preserve recovery selection across partial pushes. Group creation, execution,
  lease, release and archive integration were pending at this checkpoint and
  have landed since: grouped v2 operations and `bench workspace` take 1 to 32
  members (item 5 above); see [checkpoint generations](checkpoint-generations.md).

- Git control handoff: managed Git commands use durable cgroup identities and
  recovery before new ownership. Command-local policy suppresses client hooks
  after payload fencing, while user work can run hooks inside its payload.
  Schema 13 prevents older binaries from ignoring live control intents; see
  [Git control operations](git-control.md).

- Aggregate admission foundation: the strict Go v2 request parser checks the
  mandatory schema/corpus pinned to treaty `2d2761be201c00c53f25b039a9703192983e5199`
  (first merged in treaty #33; the reclaim operation in treaty #49). It validates request shape only; the service still
  exposes v1. A separate workspace planner selects every member's immutable
  source and quota declaration before any task checkout is created. Matching
  declarations select one total allocation; conflicting declarations refuse
  rather than summing member budgets. A failed later source returns no partial
  plan. Mirror preparation and source observation share a bounded member context.
  SQLite file opening is extracted without changing locking or migration policy.
  Review also aligned URL port bounds and local file URL acceptance with the
  canonical validator while preserving literal repository identities.
  Durable aggregate creation, quota allocation, setup, leases, checkpoints,
  recovery, archive and v2 service/CLI responses remain to be integrated.
  Native `sh scripts/check.sh` passed, including vet, race tests, installer
  tests and all three builds. Two-repository Git tests cover source selection,
  a failing second source, total-budget conflicts and no checkout effects.

- Aggregate creation storage: the engine can keep its host lock across several
  sequential durable transactions. Each successful commit survives a later
  callback or persistence failure; managed Git recovery still runs under the
  lock before opening state. Record validation and schema-13 migration move to
  a dedicated adapter with the existing downgrade and active-writer guards.
  A gated materializer creates only the pinned member vector and preserves
  completed members when a later checkout fails. Retrying uses the original
  commits even if remote tips have moved. It refuses dirty, conflicting,
  symlinked or unfamiliar paths and bounds the operation's control context.
  The gate still needed the durable aggregate lifecycle adapter: at this
  checkpoint these internal components exposed no multi-repository CLI or service
  operation. Grouped v2 operations and `bench workspace` expose them now.
  macOS and Linux required checks and all eight live Git control/cgroup
  regression groups passed. Independent review confirmed branch namespace and
  occupied-worktree conflicts refuse before the first checkout; see
  [verification evidence](workspace-state-output.txt).

- Durable aggregate staging: schema 14 records the complete repository vector,
  one initialization owner and one total allocation. `StageWorkspaceContext`
  commits the pinned sources and lease before requesting the workspace quota,
  and commits the allocation before materializing any member. Partial checkout
  and persistence failures preserve the committed owner and sources for retry;
  a repeated creation identity cannot select newer remote tips or take over
  another request. Immutable-transition checks prevent identity, source-vector,
  lease-token and assigned-allocation changes through ordinary store callbacks.
  Scalar operations refuse aggregate records, scalar status refuses incomplete
  projections, and automatic scalar archive skips them. Historical scalar state
  can still pass read-only compatibility preflight and migrate normally.
  Successful staging remains `initializing` with its lease held. Preparation,
  aggregate execution/checkpoint/recovery/release/archive, readiness and the v2
  service/CLI producer remain pending; staging is not a completed create API.
  Its context bounds source selection and checkout Git commands, with cancellation
  checks between commits. Existing host-lock waits and privileged quota-helper
  execution are not interruptible by that context.
  Required native/Linux checks, the real shared XFS quota drill and live Git
  fencing regressions passed; see [staging evidence](workspace-staging-output.txt).

Aggregate initialization now connects staging to supervised member preparation
and remotely confirmed genesis readiness. Schema 15 retains per-member input
proofs, running-member identity, whole pending/complete generations and all held
stage evidence. See [aggregate preparation](aggregate-preparation.md) for the
execution/stop/retry ordering and remaining lifecycle scope.
Required native/Linux checks and live XFS/cgroup warm initialization passed;
see [verification evidence](aggregate-preparation-output.txt).

Ordinary aggregate acquisition and execution now refresh registered mirrors,
revoke previous acquisition proofs, prepare all members and run a selected member
or root payload under one fenced owner. Complete-vector checkpoint and release
retain failed stage evidence and atomically release history with ownership.
Schema 16 permits stopped repair release without treating historical preparation
as current. See [aggregate execution](aggregate-execution.md) for the internal
API, ordering and remaining public integration work.

Exact-seal aggregate recovery now rebuilds the selected historical vector into
a fresh identity and distinct task refs, with immutable source provenance, a
new allocation and fresh preparation receipts. It preserves source ownership,
files and pending generations, then confirms a new genesis before readiness.
See [aggregate recovery](aggregate-recovery.md). Reusing original task refs still
requires stopped-writer and worktree-ownership reconciliation; the public v2
producer remains pending.

Aggregate archive/reap now records whole-vector permission and reviewed deletion
intents, preserving all source provenance and remote checkpoint refs. Automatic
completion requires every member policy and integration proof, including prior
unmerged observations for changed members. See [aggregate archive](aggregate-archive.md) and its
[verification evidence](aggregate-archive-output.txt).

Grouped v2 service/client/CLI now project closed, bounded and redacted results,
with independently authorized grants, exact historical receipt replay and missing
creation-receipt reconciliation. Setup and lease handoff verify complete current
preparation; setup repeats that check inside final release. Live runners can seal
their exact fenced execution after administrative stop without restoring
continuation or triggering automatic completion. See [workspace API](workspace-api.md)
for managed verification. Local reviewed [history reconciliation](history-reconciliation.md)
now records unknown post-fence outcomes without reviving execution, fabricating
setup success or changing command receipts. Native/Linux checks and the managed
daemon-crash, old-binary refusal and lifecycle regressions passed; see
[history repair evidence](history-reconciliation-output.txt). Stopped initialization
now has a separate explicitly approved repair epoch: original create/recover
replay cannot obtain or execute its fresh grant. Pending checkpoint vectors,
once receipts and retained unknown history survive takeover; see
[initialization repair](initialization-repair.md). Native/Linux required checks, the managed recovery drill and existing API,
aggregate lifecycle and Git-control regressions passed; see
[verification evidence](initialization-repair-output.txt).

Reviewed original task-ref transfer now permanently excludes an approved source
before detaching its exact existing checkouts and initializing a fresh destination
on the same branches. Source bytes and once receipts remain preserved; destination
preparation, quota and genesis are fresh. Later destination commits do not prevent
reviewed archive/reap of the detached source's immutable seal and registrations.
Native/Linux required checks and live transfer, repair, API, aggregate and Git-control
regressions passed; see [transfer verification evidence](workspace-transfer-output.txt).
See [original task-ref transfer](workspace-transfer.md). This checkpoint requires
present source checkouts within one host state/data pair. Missing-checkout
reconciliation now passes native/Linux required checks and managed recovery,
existing handoff, repair, API, aggregate lifecycle and Git-control regressions; see
[missing-checkout recovery](workspace-missing-transfer.md) and its
[verification evidence](workspace-missing-transfer-output.txt). Separate reviewed
[missing-source archive/reap](workspace-missing-archive.md)
now handles present and absent roots, protected Git retention, durable removal
intent and zero-usage quota retirement; see its
[verification evidence](workspace-missing-archive-output.txt). Cross-host recovery,
including independently verified fencing and rollback-resistant return quarantine,
remains required work.

## Remaining retention work

Reviewed log collection and history are implemented in [retention.md](retention.md),
including protected held/failed evidence and durable interruption recovery.
Approved automatic log policy execution is implemented in [automatic-retention.md](automatic-retention.md); broader collection remains pending. Use a reviewed candidate plan and verify the same files/ownership
before collection; never treat age as proof that a writer stopped. Shared cache
collection remains pending. [Unpublished clone staging](mirror-clones.md) has
its own reviewed lifecycle with original managed writer provenance. Required
native/Linux checks and the managed controller-kill collection drill
[passed](mirror-clones-output.txt); broader collection remains pending.

Receipt collection must not make an old request ID executable again. Existing
v1 opaque IDs need durable tombstones when their response payload is retired.
Sustainable bounded receipt collection needs a producer-first treaty extension
with a bounded retry/freshness contract and a persisted monotonic watermark;
changing the retry window must never expire a bench lease or release a writer.
Do not implement collection by simply deleting completed receipt rows.


## Phase 1 acceptance still to prove

The original proposal remains the acceptance source; the checkpoints above do
not replace its scope. Before calling Phase 1 complete, explicitly verify the
standalone laptop preparation path (supervised hooks currently require Linux),
the remaining complete multi-repository CLI/service lifecycle, missing-checkout
and cross-host original task-ref recovery, automatic completion/archive lifecycle
and broader collection, and the
AgentPod acquisition/prompt/checkpoint pilot on an opt-in board. The review of
charter/treaty boundaries must precede suite consumers. Source-level progress or
passing single-host drills alone is not evidence that those outcomes are done.

## Phase 2 design preview

The [bench browser mockup](mockups/README.md) starts the requested design work
for host inventory, checkpoint and handoff timelines, files, saved diffs and
logs. Its data is illustrative and its terminal/takeover controls are unavailable.
It makes no service calls and does not enable a viewer or change Phase 1's
acceptance gates. Browser rendering and visual review remain pending; static
markup references and script syntax have been checked.
