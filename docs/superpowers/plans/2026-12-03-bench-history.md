# Bench history — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `benchd` keeps an event log for every bench (leases, checkpoints, phases, archive refusals), written in the same transaction as each change, readable with `bench events <key>`, released alone as v0.0.9.

**Architecture:** A new package `internal/benchhistory` owns the `bench_events` table (state schema 33), a minimal per-bench snapshot, the before/after difference that turns a state change into events, the archive-refusal fold, the per-bench cap and the paged read. `benchstate.Update` takes a snapshot before the callback and records after the write, in the caller's transaction. `autoarchive` records refusals in their own short transaction. `cmd/bench` gains one route to a read command.

**Tech Stack:** Go 1.26.4, SQLite through the existing `statestore` adapter, Astro docs site.

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-design.md`, section 0 "Bench history" and "The work, in order" step 1.

## Global Constraints

- Every event for a state change is inserted in the same transaction as that change. A rolled-back change records nothing; no event exists without its change.
- An `Update` whose callback changes nothing records nothing.
- No lease token, ID token, private key, environment value or file content in any column. Holder strings and lease IDs are already non-secret (lease IDs are opaque per acquisition; the token is `Lease.Token` and is never read by this package).
- Times: RFC 3339 with nanoseconds, UTC — the same `now` that `Update` already computes for `IdleSince`. Order is by `id`, never by time.
- `MaxEventsPerBench = 10000`. `MaxReasonBytes = 512`. Page limit 1–1000, default 100.
- State schema becomes 33 (`benchstate.SchemaVersion`). `remoteschema.SchemaVersion` stays 32. Upgrades from 30, 31 and 32 reach 33; a fresh state reaches 33.
- Package line budget (architecture test, tests included): ≤ 4000 per package, ≤ 1000 per file. `internal/benchstate`, `internal/bench` and `cmd/bench` start at 3995, 4000 and 4000: Task 1 makes room; `internal/bench` is not touched at all.
- New internal imports must be added to the allowed map in `internal/architecture/architecture_test.go`.
- Shipped code and docs never name local agents, hosts or teams; the product word is "workspace".
- One commit per step that says commit; never amend. Tests run on the staging host in the CI image, as for M1–M6 (not on the laptop): package tests and `go vet` before each commit; `python3 scripts/check-ci.py` before the final review.

## Decisions (rulings; the spec leaves these open or the code forced them)

1. **Name.** `bench history` already exists (run history). The command is `bench events [--limit N] [--before ID] <key>`, local (reads the state directory, like `bench history`). The socket operation for the web moves to the read-operations plan, with the treaty change it needs (protocol v2 shapes are pinned from treaty). Cost if wrong: one more route later.
2. **Kinds.** Fixed set: `history_started`, `created`, `recovered`, `setup_completed` (phase → `prepared`), `ready` (→ `ready`), `archived` (→ `archived`, or legacy `ArchivedAt` set), `reclaimed` (→ `reclaimed`), `reaped` (→ `reaped`, or legacy `ReapedAt` set), `phase_changed` (any other phase change; detail `{"from","to"}`), `leased`, `lease_renewed`, `stop_requested`, `released`, `checkpoint_recorded`, `checkpoint_confirmed`, `archive_refused`. Setup *failures* stay in setup receipts and run history, which the Timeline already reads. Bench rows are never deleted, so there is no `deleted`; `reaped` is the end.
3. **`registration.go` is not a recording point.** It only assigns registration IDs during migration. Only `benchstate.Update` records state changes.
4. **Snapshot.** `benchstate.Capture` does not copy legacy benches' leases, so `benchhistory` keeps its own small snapshot of every bench.
5. **Refusals** are recorded by `autoarchive.Manager.Tick` for results with `Status == "blocked"`, in their own write session, so both `benchd`'s sweep and `bench archive-run` record them. A failure to record is joined into the tick's error, never hides the archive result.
6. **Fold.** A refusal updates the bench's latest event when that event is `archive_refused` with the same generation and the same reason (`count+1`, `last_at`); otherwise it inserts a new row (`count=1`, `last_at=at`).
7. **Cap.** After recording for a key, rows beyond 10 000 are deleted oldest first and their number is added to `bench_event_trims.dropped`; a `trimmed` event is not inserted (it would itself count); `List` reports `Dropped`.
8. **Making room (Task 1):** `cmd/bench/mirror_clones.go` and its test move to `internal/mirrorclonescli`; black-box `benchstate` tests move to a test-only package `internal/benchstateit`, as M5/M6 did for `remoteaccessit` and `remotesshit`.

## Review Focus

1. A state database still at schema 32, read by the new binary before `benchd` has migrated it (`bench status` right after the binary swap), reads as before — `TestSchema32ReadsBeforeMigration` (Task 3).
2. The many `Update` calls that change nothing (sweeps, checks) record nothing — `TestUnchangedUpdateRecordsNothing` (Task 3).
3. A lease replaced by a new lease in one transaction (ID changes, never nil in between) records `released` for the old holder before `leased` for the new — `TestLeaseReplacedRecordsReleaseThenLease` (Task 2).
4. A refusal reason longer than 512 bytes, or with invalid UTF-8, is stored cut at a rune boundary ≤ 512 bytes and still folds with the next identical refusal — `TestRefusalReasonBounded` (Task 4).
5. A bench at exactly 10 000 events gaining 3 more keeps 10 000 rows, the newest ones, and reports `Dropped == 3` — `TestCapKeepsNewest` (Task 2).

---

### Task 1: Make room

**Files:**
- Move: `cmd/bench/mirror_clones.go`, `cmd/bench/mirror_clones_test.go` → `internal/mirrorclonescli/cli.go`, `internal/mirrorclonescli/cli_test.go`
- Modify: `cmd/bench/main.go:44`
- Move: black-box files from `internal/benchstate/*_test.go` → `internal/benchstateit/`
- Modify: `internal/architecture/architecture_test.go`

**Interfaces:**
- Produces: `mirrorclonescli.Run(ctx context.Context, args []string, stdout, stderr io.Writer) error` (the former `mirrorClonesContext`); `cmd/bench` keeps the signal context and calls it.

- [ ] **Step 1:** Move the mirror clones CLI as above, package `mirrorclonescli`, exporting only `Run`. `cmd/bench/main.go:44` calls it. Add `internal/mirrorclonescli` to the allowed map with exactly the imports it uses (`internal/bench`, `internal/mirroradmin`, `internal/mirrorstage`) and add it to `cmd/bench`'s list.
- [ ] **Step 2:** Move whole `internal/benchstate` test files that compile against the exported API only into `internal/benchstateit` (package `benchstateit`, test files only), until `internal/benchstate` is at most 3850 lines. Do not edit test bodies beyond the package qualifier.
- [ ] **Step 3:** Verify: `go vet ./... && go test ./cmd/bench/ ./internal/mirrorclonescli/ ./internal/benchstate/ ./internal/benchstateit/ ./internal/architecture/` — all PASS, and the same tests run as before (count them with `-v | grep -c '^--- PASS'` before and after; equal).
- [ ] **Step 4:** Commit: `refactor: move mirror clones CLI and black-box benchstate tests out to make room`.

### Task 2: `internal/benchhistory`

**Files:**
- Create: `internal/benchhistory/schema.go`, `record.go`, `list.go`, and tests `schema_test.go`, `record_test.go`, `list_test.go`
- Modify: `internal/architecture/architecture_test.go` (allowed map: `internal/benchhistory` → `internal/model` only)

**Interfaces:**
- Produces:
  - `const SchemaVersion = 33`, `MaxEventsPerBench = 10000`, `MaxReasonBytes = 512`
  - `func Upgrade33(tx *sql.Tx, now string) error` — creates the tables, inserts one `history_started` per existing `benches` row (generation from `$.Workspace.Generation`, 0 when absent), sets `PRAGMA user_version=33`. Refuses (error) if `bench_events` already exists.
  - `type Snapshot map[string]Bench`; `type Bench struct{ Phase, WorkspaceID string; Generation uint32; Recovered bool; RecoveredFrom model.WorkspaceRecovery; Lease *model.Lease; Pending, Checkpoint *model.WorkspaceCheckpoint; LegacyCheckpoint, ArchivedAt, ReapedAt string }` (leases and checkpoints deep-copied)
  - `func Take(records map[string]*model.Bench) Snapshot`
  - `func Record(tx *sql.Tx, before Snapshot, after map[string]*model.Bench, now string) error`
  - `func RecordRefusal(tx *sql.Tx, key string, generation uint32, reason, now string) error`
  - `type Event struct{ ID int64; Key string; Generation uint32; At, Kind, LeaseID string; LeaseGeneration uint64; Holder string; Detail json.RawMessage; Count int64; LastAt string }` with JSON tags in snake_case
  - `type Page struct{ Events []Event; Next int64; Dropped int64 }` (`Next` is the `--before` value for the next page, 0 when none)
  - `func List(db interface{ QueryRow(string, ...any) *sql.Row; Query(string, ...any) (*sql.Rows, error) }, key string, before int64, limit int) (Page, error)`

Schema (exact):

```sql
CREATE TABLE bench_events(id INTEGER PRIMARY KEY AUTOINCREMENT,key TEXT NOT NULL,generation INTEGER NOT NULL,at TEXT NOT NULL,kind TEXT NOT NULL CHECK(kind IN ('history_started','created','recovered','setup_completed','ready','archived','reclaimed','reaped','phase_changed','leased','lease_renewed','stop_requested','released','checkpoint_recorded','checkpoint_confirmed','archive_refused')),lease_id TEXT NOT NULL DEFAULT '',lease_generation INTEGER NOT NULL DEFAULT 0,holder TEXT NOT NULL DEFAULT '',detail TEXT NOT NULL DEFAULT '{}',count INTEGER NOT NULL DEFAULT 1,last_at TEXT NOT NULL DEFAULT '');
CREATE INDEX bench_events_key ON bench_events(key,id);
CREATE TABLE bench_event_trims(key TEXT PRIMARY KEY,dropped INTEGER NOT NULL);
```

Derivation in `Record`, per key in sorted key order, events in this order:
1. Key absent before (or present with a different `WorkspaceID`/`Generation`): `recovered` when `Workspace.RecoveredFrom != nil` (detail `{"workspace_id","generation","from_bench_id","commit"}`), else `created` (detail `{"workspace_id","generation","previous"}`).
2. Phase changed: the named kind for the new phase, else `phase_changed {"from","to"}`. Legacy benches: `archived` when `ArchivedAt` goes from empty to set, `reaped` likewise for `ReapedAt`.
3. Lease: nil→set `leased`; set→nil `released` (old ID, generation, holder); ID changed: `released` then `leased`; same ID, higher `Generation`: `lease_renewed`; `StopRequested` false→true: `stop_requested`. Lease columns carry the lease the event is about.
4. Checkpoint: new `Pending` (different `GenerationID`) → `checkpoint_recorded {"generation_id","members":[{"name","commit"}]}`; new `Checkpoint` (different `GenerationID` or `Seal`) → `checkpoint_confirmed` same detail; legacy `Checkpoint` string changed → `checkpoint_confirmed {"commit"}`.
Then apply the cap for every key that got an event.

- [ ] **Step 1: Write failing tests** in `record_test.go` (an in-memory SQLite via `statestore.Open(":memory:", false)` or the helper other packages' tests use; build `model.Bench` values directly):
  - `TestCreatedThenSetupThenReady`: three successive `Record` calls produce kinds `created`, `setup_completed`, `ready` with generation and `at` equal to the passed `now`.
  - `TestRecoveredInsteadOfCreated`: `RecoveredFrom` set → one `recovered` row, no `created`.
  - `TestLeaseKinds`: nil→lease `leased` (holder, lease_id); generation 1→2 `lease_renewed`; stop flag `stop_requested`; lease→nil `released` with the old holder.
  - `TestLeaseReplacedRecordsReleaseThenLease` (Review Focus 3).
  - `TestCheckpointRecordedThenConfirmed`: pending set → `checkpoint_recorded` with both members; pending cleared and checkpoint set → `checkpoint_confirmed`.
  - `TestUnknownPhasePairIsPhaseChanged`: `ready`→`reclaiming` → `phase_changed {"from":"ready","to":"reclaiming"}`.
  - `TestNoTokenInAnyColumn`: property test, 500 random transitions over leases with token `"tok-SECRET-<n>"`; no column of any row contains `SECRET`.
  - `TestRefusalFolds`: three identical `RecordRefusal` → one row `count=3`, `at` first, `last_at` last; a different reason → a second row; a `Record` producing `archived` in between → next refusal is a new row.
  - `TestCapKeepsNewest` (Review Focus 5).
  - In `schema_test.go`: `TestUpgrade33MarksExistingBenches` (two `benches` rows → two `history_started`, version 33); `TestUpgrade33RefusesExistingTable`.
  - In `list_test.go`: `TestListPagesNewestFirst` (25 events, limit 10 → ids descending, `Next` = last id; following page continues; last page `Next == 0`); `TestListLimitBounds` (0 and 1001 → error); `TestListUnknownKeyEmpty`.
- [ ] **Step 2: Run** `go test ./internal/benchhistory/` — FAIL (undefined).
- [ ] **Step 3: Implement** the interfaces above. `Detail` is marshalled from small fixed structs per kind, never from maps of arbitrary record fields.
- [ ] **Step 4: Run** `go vet ./internal/benchhistory/ && go test ./internal/benchhistory/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `benchhistory: event log table, derivation, refusal fold, cap and paged read`.

### Task 3: Record every state change

**Files:**
- Modify: `internal/benchstate/update.go` (snapshot + record), `internal/benchstate/records.go:20` (`SchemaVersion = 33`), `internal/benchstate/migration.go` (reach 33)
- Modify: tests that assert schema 32 literally (`git grep -n "user_version.*32\|, 32)" -- '*_test.go'`); tests using the constant need nothing
- Test: `internal/benchstateit/history_test.go`
- Modify: `internal/architecture/architecture_test.go` (`internal/benchstate` may import `internal/benchhistory`)

**Interfaces:**
- Consumes: `benchhistory.Take`, `benchhistory.Record`, `benchhistory.Upgrade33` (Task 2).

- [ ] **Step 1: Write failing tests** in `internal/benchstateit/history_test.go`, driving a real state directory through `benchstate.Migrate` and `benchstate.Update` the way the existing migration tests do:
  - `TestUpdateRecordsInSameTransaction`: an `Update` that takes a lease → one `leased` row; an `Update` whose callback changes the lease then returns an error → no new row and the lease unchanged.
  - `TestUnchangedUpdateRecordsNothing` (Review Focus 2): 50 `Update` calls with a no-op callback → row count unchanged.
  - `TestMigrateFrom30_31_32ReachesHistory`: each version's fixture state migrates to 33 with one `history_started` per bench.
  - `TestFreshStateReaches33`.
  - `TestSchema32ReadsBeforeMigration` (Review Focus 1): a schema-32 fixture read with `benchstate.LoadKinds`/`Load` as `bench status` does → same records as before this change, no error.
- [ ] **Step 2: Run** `go test ./internal/benchstateit/` — FAIL.
- [ ] **Step 3: Implement.** In `Update`: `prior := benchhistory.Take(records)` beside `Capture`; after the write loop, `benchhistory.Record(tx, prior, records, now)` (use the existing `now`; compute it before the callback if needed so both uses share it). In `Migrate`: versions 30 and 31 run `remoteschema.Upgrade` then `benchhistory.Upgrade33`; version 32 runs `benchhistory.Upgrade33`; the fresh path's final `remoteschema.Upgrade(tx, 30)` is followed by `benchhistory.Upgrade33`. Keep `internal/benchstate` ≤ 4000 lines.
- [ ] **Step 4: Run** `go vet ./... && go test ./internal/benchstate/ ./internal/benchstateit/ ./internal/bench/ ./internal/remoteschema/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `benchstate: record bench events with every state change (schema 33)`.

### Task 4: Record archive refusals

**Files:**
- Modify: `internal/autoarchive/manager.go` (`Tick`, both the workspace and the legacy branch)
- Test: `internal/autoarchive/history_test.go`
- Modify: `internal/architecture/architecture_test.go` (`internal/autoarchive` may import `internal/benchhistory`, `internal/benchstate`, `internal/statestore`)

**Interfaces:**
- Consumes: `benchhistory.RecordRefusal` (Task 2); `statestore.Within(state, nil, fn)` and `Session.Update`; `benchstate.CheckVersion`.

- [ ] **Step 1: Write failing tests:**
  - `TestBlockedArchiveRecordsRefusal`: a bench whose archive is refused, ticked three times → one `archive_refused` row, `count == 3`, detail reason equals the result's `Error` (bounded).
  - `TestRefusalReasonBounded` (Review Focus 4): a 2 000-byte reason with a multi-byte rune across byte 512 → stored reason ≤ 512 bytes, valid UTF-8; the next identical refusal folds.
  - `TestRecordFailureDoesNotHideResult`: state not at schema 33 → the tick's `Report` still lists the bench as `blocked`, and the returned error mentions recording.
- [ ] **Step 2: Run** `go test ./internal/autoarchive/` — FAIL.
- [ ] **Step 3: Implement:** after each result with `Status == "blocked"`, record the refusal (key, the bench's workspace generation or 0, `result.Error`, `time.Now().UTC().Format(time.RFC3339Nano)`) in one `Within`/`Update` session that first runs `benchstate.CheckVersion`. `RecordRefusal` does the bounding (Task 2 owns it; add the test there too if the cut lives there).
- [ ] **Step 4: Run** `go vet ./internal/autoarchive/ && go test ./internal/autoarchive/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `autoarchive: record refused archive attempts as bench events`.

### Task 5: `bench events` and docs

**Files:**
- Modify: `cmd/bench/main.go` (flag `--before`, route `events`)
- Test: `cmd/bench/events_test.go`
- Modify: `docs-site/src/content/docs/reference/bench.md`; `docs/superpowers/specs/2026-12-03-superbench-web-design.md` section 0 (record rulings 1–3 of this plan: command name, local read, kinds)

**Interfaces:**
- Consumes: `benchhistory.List` (Task 2) through the store's read path (`statestore.Read` on `s.State`), like `bench history`.

- [ ] **Step 1: Write failing test** `TestEventsCommandPrintsPage`: a state with three events → `bench events --state S --data D --limit 2 key` prints JSON `{"events":[…2 newest…],"next":<id>,"dropped":0}`; `--before <next>` prints the oldest; an unknown key prints `{"events":[],"next":0,"dropped":0}`; a schema-32 state prints an error naming `bench migrate`.
- [ ] **Step 2: Run** `go test ./cmd/bench/ -run TestEventsCommand` — FAIL.
- [ ] **Step 3: Implement** the route and the `--before` int64 flag (default 0, meaning newest). `events` joins the commands that take a key. Keep `cmd/bench` ≤ 4000 lines.
- [ ] **Step 4: Docs:** a `bench events` entry in the CLI reference (what is recorded, `--limit`, `--before`, "history starts at the upgrade to 0.0.9", refusals folded with a count); update spec section 0.
- [ ] **Step 5: Run** `go vet ./... && go test ./cmd/bench/ ./internal/architecture/` and the docs-site build (`cd docs-site && npm ci && npm run build`, on the staging host) — PASS.
- [ ] **Step 6: Commit:** `bench events: read a bench's history; document it`.

### Task 6: Prove, release, deploy

- [ ] **Step 1:** `python3 scripts/check-ci.py` on the staging host in the CI image — PASS. Final whole-branch review.
- [ ] **Step 2:** Check PR state (skill `pr-state`), push, open the forge PR with `tea --login forge`, wait for CI, merge per staging authority.
- [ ] **Step 3: Staging.** Build a main build with `scripts/release.sh v0.0.8-main.<sha>` and install it on staging with `deploy/linux/install.py --managed --upgrade --previous --sums --backup`, in this order: stop the unit, back up the state with `cp -a`, install, run `sudo -u superbench bench migrate --state ... --data ...` (an activated benchd never migrates and refuses schema 32), start the unit. Check: `PRAGMA user_version` is 33; every existing bench has one `history_started`; create a throwaway workspace, lease, checkpoint, release → `bench events` shows `created`, `setup_completed`, `ready`, `leased`, `checkpoint_recorded`, `checkpoint_confirmed`, `released` in that order; reclaim it → `reclaimed`; `fleet bench doctor` all PASS.
- [ ] **Step 4: Release.** Release prep for v0.0.9 (agent `release-prep`). The operator pushes the tag, or asks for it.
- [ ] **Step 5: Production.** Upgrade the production bench host to v0.0.9 the way v0.0.8 was (scratchpad upgrade script pattern, `deploy/` shipped via `git archive v0.0.9 deploy`), only with the operator's go-ahead, and with the explicit sequence: stop the unit, `cp -a` backup of the state, install, `bench migrate` as the service user, start the unit (see pilot-installation, From v0.0.8). Check schema 33, `history_started` per bench, doctor all PASS, settings unchanged.
