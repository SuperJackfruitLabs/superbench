# Remote Bench Access, Milestone 3 Implementation Plan: watchers and watch grants

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A person (or their tooling) holding a watch grant gets a 15-minute read-only SSH certificate for one bench, through benchd's Unix socket (an operator directly, or the suite hub through the bench host's node with `fleet bench watch CARD`). With it they look into the bench with stock OpenSSH (`ls`, `cat`, `git log`). Writes fail at the kernel. No lease is needed. Removing the grant, or archiving or reclaiming the bench, cuts their sessions.

**Architecture:**
- **SuperBench (producer, first).**
  - Workspaces gain immutable labels set at creation (`labels` on `create`/`recover`, stored in the bench record with the creating peer uid).
  - Schema 32 adds a grant store (`remote_grants`), which M4's key list and M5's OIDC will feed, and per-connection watch scopes (`remote_watch_scopes`).
  - A root-owned `/etc/superbench/remote-policy.json` names coordinator uids and their label ceiling.
  - `remoteca` issues a second certificate kind (`read`, 15 minutes, extension `superbench-watch@superbench.dev`), bound to a grant ID.
  - The SSH door admits read certificates against the grant on every connection, every channel and the 1-second sweep. Each read session runs through `bench-payload`'s session mode with a fixed read-only access, which bind-mounts the workspace root `MS_RDONLY`.
  - New socket routes: `/v2/remote/grants` and `/v2/remote/watch`. All of it sits behind a new default-off switch, `remote_watchers`.
- **treaty** pins the new request and reply shapes and the `labels` field.
- **AgentPod (consumer, last).**
  - The bench host's node labels each bench it creates `board=<id>`, `card=<id>` when benchd advertises labels.
  - The node answers two new hub verbs, `bench.watch` and `bench.unwatch`. They add or remove the person's grant (the node's uid is a coordinator) and relay the watcher certificate.
  - The hub exposes them to workspace admins as `fleet bench watch|unwatch`.

**Tech Stack:**
- SuperBench: Go 1.26.4 (stdlib, `golang.org/x/crypto/ssh`, `github.com/pkg/sftp` as pinned by M1), SQLite state (`modernc.org/sqlite`), Linux mount API, cgroup v2, stock OpenSSH client in tests, Astro docs site.
- treaty: JSON Schema 2020-12, bun.
- AgentPod: node Go module `github.com/rakeshgangwar/agentpod/node-agent`; hub Bun, Hono, Drizzle, Postgres; `packages/contract` Zod.

**Spec:** SuperBench `docs/superpowers/specs/2026-11-24-remote-bench-access-design.md` (origin/main). Read §2 (watcher certificate), §3 (watcher sessions), §7, §8, decisions 2, 3, 7 and 8, and "Operator decisions (2026-11-24)". What M1 built: `docs/superpowers/plans/2026-11-24-remote-bench-access-m1.md` and `docs-site/src/content/docs/concepts/remote-access.md`. What M2 built: the M2 plan (commit `16ae7da`, `docs/superpowers/plans/2026-11-25-remote-bench-access-m2.md`), and in AgentPod `apps/node-agent/internal/{benchremote,benchbridge,benchworkspace}` and `apps/hub/src/services/bridge/checkpoint-*.ts`.

**Supersession (F25):** "Operator decisions (2026-11-24)" supersede spec §2's sentence that watcher certificates go to "the existing reader rules (`--reader-uids`, or a suite coordinator's scoped reader grant)". Watcher certificates are issued only under grants (Rulings 3–10); readers grant nothing remote. Where §2 and the Operator decisions differ, follow the Operator decisions.

## Global Constraints

**Charter and scope**
- The dependency points suite → SuperBench only. SuperBench enforces every guarantee itself (read-only, bench confinement, grant check, ceiling, expiry, cuts). Coordinator-shaped surfaces stay optional and off by default. CI proves standalone use. With the flags off, the suite costs nothing.
- M3 covers socket-side issuance only: an operator uid on benchd's socket, and a suite coordinator through its node. Remote callers without socket access (operator key list = M4, OIDC = M5) and the public listener (M6) are **not** built. `remote_access_public` and any `keys`/`issuers` policy key stay refused as unknown.
- The grant store built here is the one M4 and M5 feed: one grant check (`remotegrant.Grant.Covers`), with a `mode` column that already admits `write` for M4 (M3's API accepts `read` only).
- Watchers are look-only (operator ruling B):
  - Commands run (`git log`, `ls`, `cat`), and writes fail at the kernel (read-only bind).
  - No lease is needed. Watcher certificates are 15 minutes.
  - A watcher never sees another bench.
  - Releasing or stopping the lease does **not** cut watchers. Removing the grant, its expiry, a ceiling that no longer covers the bench, archiving, reclaiming or a transfer **does**.
- `--reader-uids` keeps its local-only meaning (local `status`/`remote_status`) and grants nothing remote.
- Suite side: the hub can grant watching only on its own cards' benches, within the operator ceiling. A workspace admin obtains a watcher certificate with `fleet bench watch CARD --public-key FILE`, relayed by the bench host's node. No web UI.

**SuperBench code shape**
- Package cap 4,000 lines **including tests**, file cap 1,000 (`internal/architecture/architecture_test.go`). Current totals:

  | Package | Lines | M3 budget |
  | --- | --- | --- |
  | `internal/service` | 3999 | 0 |
  | `internal/bench` | 4000 | 0 |
  | `internal/benchstate` | 3999 | net 0 |
  | `internal/payloadexec` | 3995 | +4 |
  | `cmd/bench` | 3997 | +3 |
  | `internal/workspace` | 3902 | +40 |

  New code goes in new packages or in the remote packages (`remoteca` 1208, `remotestate` 1155, `remotessh` 2920, `payloadsession` 2003, `remoteapi` 686, `remoteproto` 407, `remotecli` 272, `remoteaccess` 1722). Run `wc -l <pkg>/*.go | tail -1` after every task that touches a capped package.
- `bench-payload` stays argument-free, fixed-policy and `CGO_ENABLED=0`. Read access is a fixed field of the benchd-written frame, never an argument. Every command builds for linux/amd64 and linux/arm64.
- No new external imports.
- **One source per rule (F14).** Inside SuperBench:
  - the principal and label regexps are exported from `internal/benchlabels` only (`benchlabels.ValidPrincipal`, `Validate`), and every other package calls them;
  - ceiling matching is the one function `remotepolicy.Coordinator.InCeiling`, used by both `AddGrant` and admission.

  Across repos, the treaty schema plus its shared fixture is the single source; AgentPod validates against the vendored copies.
- **Time format (F22):** `expires_at`, `grant_expires_at` and every other new time field is RFC 3339 UTC to whole seconds, with no fraction (`2026-11-29T12:00:00Z`), in benchd, treaty and AgentPod.
- A lease token, a private key or a grant-bearing secret never appears in a certificate, log line, audit row or reply. Grants carry no secret; principals and grant IDs are public.

**Process**
- One PR per repo:
  - SuperBench `feat/remote-access-m3` on forge (`tea -l forge`);
  - treaty `superbench/remote-watch` on forge;
  - AgentPod `bench/remote-watch` on GitHub (`gh`).
- One commit per task, style `area: summary`. Check the PR is still open before every push (skill `pr-state`).
- Before every push, run that repo's CI:
  - SuperBench: `python3 scripts/check-ci.py`, plus `cd docs-site && npm ci --no-audit --no-fund && npm run build` when docs change.
  - treaty: `bun run check`.
  - AgentPod: `cd packages/contract && bun test`; `cd apps/hub && DATABASE_URL="postgres://agentpod:agentpod-dev-password@localhost:5434/agentpod" bun test`; `cd apps/node-agent && go test -race ./...`; `pnpm lint:ts`; `pnpm lint:go`.
- Merge order is producer first: SuperBench → treaty (+ release) → AgentPod (pins that treaty release).
- Shipped code and docs never name a local host, agent or team. The product word is "workspace". SuperBench docs pass `docs-site/scripts/honesty.mjs`. Names in test fixtures are fine.
- On the staging host every file, directory and container an agent makes starts with `claude-sbm3-`, including the state backup (`/var/backups/claude-sbm3-backup-<timestamp>`). Record each name when you make it, and remove only your own, by that exact recorded name (never a glob). Check `df` for ≥ 2 GiB free before the builds and runs in Tasks 6, 12 and 18.
- **Upgrades:** schema 32 needs `bench migrate` with the unit stopped on **every activated host**, after a state backup (M1 precedent, schema 31). An activated daemon never migrates by itself. This one-time migration is accepted even with every flag off (F23): spec §8 is about runtime cost, and with the flags off no new table is read and no new code path runs.
- **Releases:** only the operator pushes `v*` tags, and the guard asks before each.
  - A SuperBench tag only publishes binaries. Production install on the bench host is the documented manual upgrade, operator-approved for this goal.
  - A treaty tag publishes npm.
  - An AgentPod tag deploys the production hub and publishes node binaries.
  - Next versions follow each repo's tag series: SuperBench `v0.0.4`, treaty `v0.0.23`, AgentPod `v0.1.137`. Re-read `git tag --sort=-v:refname | head -1` at release time.

## Review Focus

1. **A grant is removed while the watcher's connection is idle** (an `ssh -N` or ControlMaster connection with no channel open). The sweep closes it within 2 s, and the next connection with the same certificate is refused. Test: Task 10 `TestGrantRemovalClosesIdleWatcher`.
2. **A watcher tries every write path**: `touch`, `rm`, `mv`, `chmod`, `git commit`, an SFTP put, rename or mkdir, and `scp` to the bench. Each fails with EROFS or an SFTP failure status. `git log` and `git status` (with `GIT_OPTIONAL_LOCKS=0`, so no index refresh is attempted) still succeed, and nothing in the bench changes. These are kernel proofs, so they run in the privileged lane only (F10); unprivileged CI proves the frame and the policy. Tests: Task 6 fixture markers `WATCH_WRITES_REFUSED_BY_KERNEL`, `WATCH_SFTP_WRITE_FAILS` and `WATCH_GIT_READS_WORK`; Task 10 `TestInstalledWatcherWritesRefused` (privileged); Task 12 drill.
3. **A bench is reclaimed and its key re-created** while a `bench:<old id>` grant, a `label:card=<id>` grant and a live certificate exist. The old certificate is refused, since it names the old bench ID. The same-creator rule binds **coordinator** label grants only: a coordinator's `label:card=<id>` grant covers the new bench only if that coordinator labelled it. An **operator** label grant covers any bench carrying the label, the re-created one included, since operators select by label host-wide (F1). Tests: Task 4 `TestLabelGrantCoversOnlySameCreator`, `TestOperatorLabelGrantCoversRecreatedBench`; Task 8 `TestWatcherOfReclaimedBenchRefused`.
4. **The ceiling no longer covers a coordinator's grant** (the policy is edited and benchd restarted, or a bench the coordinator did not create). Those certificates are refused on the next check. A coordinator adding a grant outside its ceiling, or removing an operator's grant, is `403`. Tests: Task 4 `TestCeilingIntersectsCoordinatorGrants`; Task 8 `TestCoordinatorCannotRemoveOperatorGrant`.
5. **benchd restarts while a watcher left a detached process** (`nohup sleep 600 &`). `Serve` fences every recorded watch scope before it listens, so the process is gone and the row is deleted. Test: Task 10 `TestServeFencesLeftoverWatchScopes`; Task 12 drill.

---

## Rulings

Each is the planner's call where the design leaves a choice. The operator can overturn any of them.

1. **Labels:** `create` and `recover` accept an optional `labels` object, stored in the bench record as `Workspace.Labels` with `Workspace.LabelsBy` = the creating peer uid. Labels are **not** part of `CreationID` (F4): `CreationID` is computed over the request with `Labels` cleared. The first write that carries labels wins:
   - a create or recover that reaches an existing record with labels keeps the stored labels and is not a conflict;
   - one that reaches a record without labels (a replay by the same uid, since `CreationID` includes the uid) records them.

   After that, labels never change for the bench's life. — Why: the design says "set at creation"; card benches are re-created idempotently across stages, and a probe that flips between attempts must not turn a replay into a conflict. Recording the creator lets a ceiling mean "own benches". — Cost if wrong: a mislabelled bench must be re-created to relabel it.
2. **Label syntax:** at most 8 labels. Key `^[a-z][a-z0-9_.-]{0,31}$`, value `^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`, and an empty object is refused. — Why: covers `board=brd_…`, `card=card_…` and stays safe in logs and SQL. — Cost if wrong: a consumer with other id shapes needs a widening (additive) change.
3. **Grant store:** an SQLite table `remote_grants` in benchd state (schema 32), managed only over the socket.
   - Columns: `id`, `principal`, `scope`, `mode` (`read`|`write`), `created_by`, `created_at`, `expires_at`, `removed_at`.
   - Removed rows are kept for audit and pruned like audit rows.
   - benchd holds an in-memory cache, written DB-first.
   — Why: the hub adds and removes grants at run time; M4/M5 feed the same rows; the 1-second sweep must not take an SQLite write transaction per connection. — Cost if wrong: grants written to the DB by anything other than this benchd process are not seen until restart.
4. **Grant scope:** `bench:<bench id>` (32 hex, the `Workspace.ID`) or `label:<key>=<value>`. `grant_add` also takes a bench `key`, resolved to `bench:<current id>` at add time. — Why: a reclaimed key gets a new bench ID, so a bench grant never follows a key to a new bench (decision 7). — Cost if wrong: an operator re-grants after a reclaim.
5. **Principal syntax:** `^[A-Za-z0-9][A-Za-z0-9._@:+-]{0,127}$`, compared exactly, defined once as `benchlabels.ValidPrincipal` (F14). The hub uses `agentpod:<user id>`. — Why: room for M4 key-list names and M5 `issuer:subject` mappings. — Cost if wrong: a later mapping needs escaping.
6. **Coordinator ceiling:** a root-owned `/etc/superbench/remote-policy.json`, `{"version":"superbench.remote-policy.v1","coordinators":[{"name","uid","ceiling":["board=*"],"max_grant_hours":24}]}`, read once at start.
   - A grant a coordinator made covers a bench only while the bench's labels were set by that coordinator's uid **and** match a ceiling selector (`key=value` or `key=*`). This is checked on every admission.
   - At add time, a coordinator's `label:k=v` scope must match a ceiling selector on key **and** value, or on a value wildcard if the ceiling says `k=*` (F15). Under ceiling `board=a`, `label:board=b` is refused. Both checks call the one function `InCeiling`.
   - A uid listed as a coordinator acts as that coordinator for grant and watch operations, even if it is also in `--operator-uids`. It remains an operator for workspaces and writer certificates (M2 needs that).
   - Missing file: no coordinators. A malformed file: benchd refuses to start when `remote_watchers` is on.
   — Why: the node's uid is an operator today, so a ceiling must narrow that uid specifically, and "own cards' benches" = benches it labelled. — Cost if wrong: changing a ceiling needs a benchd restart, which closes every SSH connection.
7. **Grant lifetime:** a coordinator's grants must expire within its `max_grant_hours` (1–168, default 24). An operator's may be permanent. `grant_add` is idempotent on (principal, scope, mode, created_by) among active rows: it returns the same ID and moves `expires_at` to the later of the two. The hub asks for 8 hours and re-adds on every `fleet bench watch`. — Why: stale suite grants age out by themselves. — Cost if wrong: a person watching longer than 8 h re-runs the command.
8. **Switch:** activation `remote_watchers` (bool, default false) requires `remote_access`.
   - When off, `/v2/remote/grants` and `/v2/remote/watch` answer `404` with code `watchers_off`. An unknown workspace on those routes is `404` with code `workspace_not_found` (F3). A switch problem never masks a missing bench.
   - `remoteca.Verify` refuses read certificates, the policy file is never read, and labels are still accepted on create.
   — Why: coordinator-shaped surfaces are off by default; labels must exist before watching is turned on. — Cost if wrong: none beyond one more switch in the pilot guide.
9. **Watcher certificate:**
   - Validity 15 minutes (`ValidBefore = now+15m`), backdated 1 minute for clock skew (`ValidAfter = now-1m`, M1's `ClockSkew`), so the signed window is 16 minutes. Verify refuses any time outside [valid_after, valid_before], and any window longer than 16 minutes (F20).
   - The same user and principal, `b-<bench id>`.
   - `KeyId` = the grant ID, `permit-pty`.
   - Extension `superbench-watch@superbench.dev` = `v1 read <grant id> <principal>`.
   - A certificate carries exactly one of the two extensions.
   - Renewal is the same call before expiry, which extends live connections (decision 6).
   — Why: one user syntax for both kinds; the grant ID is what revocation checks. — Cost if wrong: an extension rename is a breaking change for issued certificates only (15 minutes).
10. **Who may ask:**
    - `watcher_certificate`: operator uids (any grant), and coordinator uids (only for grants they created). The request names the principal, and a grant covering (principal, bench) must exist.
    - Readers cannot ask.
    — Why: one grant check for every issuer, matching M4/M5. — Cost if wrong: an operator wanting a quick look runs `remote-grant add` first.
11. **bench-payload read access:**
    - The session frame becomes `superbench.payload-session.v2`, with a required `Access` field, `write` or `read`. A v1 frame is refused, and v2 is refused by an old helper.
    - For `read`, `Enter` remounts the bench bind with `MS_RDONLY|MS_NOSUID|MS_NODEV` and verifies `ST_RDONLY` by `fstatfs`.
    - The environment sets `HOME` and `TMPDIR` to `/tmp` (the session's private tmpfs) and `GIT_OPTIONAL_LOCKS=0`.
    - The same three fixed argvs. `bench-sftp` is unchanged (the kernel refuses its writes).
    — Why: keeps the helper argument-free and fixed-policy (decision 3); the read-only guarantee is the kernel's. — Cost if wrong: payloadexec has a 4-line budget, so any further helper logic must go in `payloadsession`.
12. **Watch scopes:** one cgroup scope per watcher connection, created at its first session channel and recorded in `remote_watch_scopes`. It is fenced (`cgroup.kill`) and deleted:
    - when the connection ends;
    - before `archive` and `reclaim` (manual and idle) in `workspaceops`;
    - all of them when `remoteaccess.Serve` starts.
    — Why: a grant removal must kill exactly that watcher's processes, never the writer's remote execution. — Cost if wrong: a watcher's detached process outlives its connection until the next start, if `remote_access` was turned off meanwhile (documented).
13. **What a watcher sees:** the whole workspace root, read-only, including `.superbench-runtime` and `.superbench-git` (decision 8). — Why: the design names the root, and git needs `.superbench-git`. — Cost if wrong: anything an agent writes into its bench's runtime home is visible to watchers; the docs say so.
14. **Limits:** watcher sessions have their own cap, `MaxWatchSessionsPerBench = 8`, separate from the writer's 8. The host-wide `MaxConnections = 64` is shared. — Why: watchers can never starve the writer of sessions. — Cost if wrong: a busy bench's 9th watcher gets `ResourceShortage`.
15. **Suite labels:** the node sends `labels {"board": <board id>, "card": <card id>}` on `create` and `recover` only when benchd's `remote_status` reply lists `"labels"` in `features` (cached 10 minutes; `404` = no). `features` is an open array of strings: the node ignores entries it does not know (F6), so M4/M5 can add features. Before `bench.watch`, the node probes `features` for `"watchers"` and maps a refusal by its code, not by its status (F3). There is no AgentPod flag. — Why: an older or remote-off benchd must keep working unchanged. — Cost if wrong: a bench created while the probe failed has no labels and cannot be watched through the hub.
16. **Hub watch surface:** admin-only `POST /api/admin/bench/watch` and `/unwatch`.
    - The principal is `agentpod:<caller user id>`.
    - The node is the card's latest attempt's bench node, and the bench key is derived on the node exactly as `bench.reclaim` derives it.
    - The grant scope is `bench:<id>` with 8 h expiry.
    — Why: reuses the reclaim verb's proven card→bench derivation, so the hub can never name another card's bench. — Cost if wrong: non-admin board members cannot watch until a later permission model.
17. **Off path in `workspaceops`:** `fenceWatchers` returns at once when `<state>/remote` does not exist, since no CA means no watcher ever existed. Otherwise it reads `remote_watch_scopes` for the bench. — Why: with remote access never enabled, archive and reclaim take no extra session. — Cost if wrong: none.

---

## File structure (SuperBench)

| Path | Responsibility | Edges |
| --- | --- | --- |
| `internal/benchlabels` (new) | Label, selector and principal syntax (the only copy): `Validate`, `ParseSelector`, `Match`, `ValidPrincipal` | none |
| `internal/remotepolicy` (new) | `/etc/superbench/remote-policy.json`: coordinators and ceilings | `internal/activation` (fixed-file read), `internal/benchlabels` |
| `internal/remotegrant` (new) | Grant type, scope parsing, `Covers`, SQL on `*sql.Tx`, cache | `internal/benchlabels`, `internal/remotepolicy` |
| `internal/remoteschema` | Schema 32 (`Upgrade32`, `Upgrade`), new audit columns, watch-scope rows | unchanged |
| `internal/remoteca` | `IssueWatcher`, mode-aware `Verify`, `Claims.Mode/GrantID/Principal` | + `internal/benchlabels` |
| `internal/remotestate` | Watcher admission, watch scopes, grant operations with caller roles | + `internal/remotegrant`, `internal/remotepolicy` |
| `internal/remoteproto`, `internal/remoteapi`, `internal/remotecli` | `/v2/remote/grants`, `/v2/remote/watch`, status `features`; CLI | remoteapi + `internal/remotegrant`, `internal/remotepolicy` |
| `internal/remotessh` | Read connections: watch scopes, watcher session cap | unchanged |
| `internal/remotesession` | Passes `Admission.Access` into the frame | unchanged |
| `internal/payloadwire`, `internal/payloadsession`, `internal/payloadexec/session_linux.go` | Frame v2 with `Access`; read-only `Enter`; watcher environment | unchanged |
| `internal/remoteaccess` | Loads the policy, opens the grant cache, fences leftovers, wires roles | + `internal/remotegrant`, `internal/remotepolicy` |
| `internal/protocolv2`, `internal/model`, `internal/workspace`, `internal/workspaceops`, `internal/workspacepolicy`, `cmd/bench` | Labels on create/recover; watcher fences on archive/reclaim | protocolv2 + `internal/benchlabels`, workspacepolicy + `internal/benchlabels` |
| `scripts/test-remote-watch.py` (new) | Watcher drill against its own throwaway benchd instance | — |

## Which tests need what

| Lane | Runs | Tests |
| --- | --- | --- |
| Ordinary CI (`check / check`, unprivileged Linux) | every PR | Tasks 1–5 and 7–10, including fuzz seeds, the stock OpenSSH tests (`ssh`, `scp`, `sftp` required; missing fails when `CI=true`) and the off-state test. **Standalone:** no suite product is installed or contacted. |
| Privileged (`check / privileged-identity`, root on the staging host) | protected `main` pushes; by hand before merging Tasks 6 and 10 | Task 6 fixture `TestInstalledWatchSessionFixture` and Task 10 `TestInstalledWatcherWritesRefused` (tag `serviceidentityfixture`), added to `scripts/check-identity-ci.py` `TESTS` with their markers. Every kernel read-only proof lives here (F10); unprivileged CI proves the frame and the policy only. |
| Throwaway-instance drill (staging host) | Task 12, Task 18 | `scripts/test-remote-watch.py` runs its own benchd (state, data, socket, port and unit all named `claude-sbm3-drill-*`) and never restarts or reconfigures the shared staging benchd (F17). Output, with placeholders, goes to `docs/remote-watch-output.txt`. |

---

### Task 1: Workspace labels at creation (SuperBench)

**Files:**
- Create: `internal/benchlabels/labels.go`, `internal/benchlabels/labels_test.go`.
- Modify:
  - `internal/protocolv2/request.go`: `Labels map[string]string \`json:"labels,omitempty"\``; `labels` optional in the `create` and `recover` shapes; validated in `validRequest`.
  - `internal/model/workspace.go`: `Labels map[string]string \`json:",omitempty"\`` and `LabelsBy uint32 \`json:",omitempty"\``, after `Previous`.
  - `internal/workspace` (`Spec`, `RecoverySpec`, `Plan`, `recordPlan` in `stage.go`, `recovery.go:51`): carry `Labels`, `LabelsBy`. Budget: package ≤ 3942.
  - `internal/workspaceops/work.go`: `creationSpec` sets `Labels = r.Labels`, `LabelsBy = uid` (pass uid in; `recoverySpec` too). When `create` returns an existing record with the same `CreationID` that has no labels and the request has some, record them with `LabelsBy = uid`, through the `workspaceprep` update path `remotestate` already uses (`store.WorkspaceRepair()`, then `Update`); add the architecture edge if it is new. A record that already has labels is left untouched (Ruling 1).
  - `internal/workspaceops/manager.go` `CreationID`: digest the request with `Labels` set to nil, so labels never change `CreationID` (F4).
  - `internal/workspacepolicy`: `Validate` refuses invalid labels via `benchlabels.Validate`, and `LabelsBy` without labels.
  - `cmd/bench/workspace.go`: a repeatable `--label k=v` on create/recover, via `benchlabels.Flag` (budget **+2 lines**).
  - The architecture edges.
- Test: `internal/protocolv2/labels_test.go`, `internal/workspaceops/labels_test.go`.

**Interfaces:**
- Produces:
  ```go
  const MaxLabels = 8
  var ErrLabel error
  func Validate(m map[string]string) error // nil map ok; empty non-nil map, >8, bad key/value -> ErrLabel
  type Selector struct{ Key, Value string } // Value "*" matches any value of Key
  func ParseSelector(s string) (Selector, error) // "k=v" | "k=*"
  func (s Selector) String() string
  func (s Selector) Match(labels map[string]string) bool
  type Flag map[string]string // flag.Value: Set("k=v"), refuses duplicates
  const PrincipalPattern = `^[A-Za-z0-9][A-Za-z0-9._@:+-]{0,127}$`
  func ValidPrincipal(p string) bool // the only principal check in SuperBench (F14)
  ```
  - `model.Workspace.Labels` and `LabelsBy` are read by Tasks 4 and 8.
  - The wire field is `labels` on `create` and `recover` (pinned in Task 14).

- [ ] **Step 1: Write the failing tests**

```go
func TestValidateLabels(t *testing.T) // ok: {"board":"brd_x1","card":"card_ABC123"}; refused: {}, 9 labels, "Board", "1x", value "", value with space, 129-byte value
func TestSelectorMatch(t *testing.T)  // "board=*" matches {"board":"a"}, not {}; "board=a" not {"board":"b"}; ParseSelector("board"), "=a", "board=a=b" -> ErrLabel
func TestCreateAcceptsLabels(t *testing.T) // protocolv2.Parse of a create with labels -> r.Labels equal; a status with labels -> ErrInvalid
func TestCreateLabelsDuplicateKeyRefused(t *testing.T) // `"labels":{"card":"a","card":"b"}` -> ErrInvalid
func TestLabelsDoNotChangeCreationID(t *testing.T)  // F4: same create +/- labels, or with other labels -> same CreationID; no labels -> same as before M3 (golden digest from protocolv2 testdata)
func TestCreateRecordsLabelsAndCreator(t *testing.T) // workspaceops create as uid 997 -> record Workspace.Labels == req, LabelsBy == 997
func TestReplayKeepsLabels(t *testing.T)            // same create twice -> one record, labels unchanged
func TestReplayWithOtherLabelsKeepsStored(t *testing.T) // F4: existing labelled key, create again with other labels -> success (no conflict), stored labels and LabelsBy unchanged
func TestReplayAddsLabelsToUnlabelled(t *testing.T)  // F4: existing key created without labels, same uid creates again with labels -> success, labels recorded, LabelsBy == uid; labels removed on a later replay -> stored ones kept
func TestRecoverRecordsLabels(t *testing.T)
func TestFlagRefusesDuplicate(t *testing.T)          // F11: Set("card=a") then Set("card=b") -> error; Set("bad") -> error
func TestPrincipalPattern(t *testing.T)              // "agentpod:usr_1", "alice@example.com" ok; "", " a", "a b", 129 bytes, "a\n" refused
// internal/workspacepolicy
func TestPolicyRefusesLabelsByWithoutLabels(t *testing.T) // F11: LabelsBy 997 with nil Labels -> Validate error; invalid label -> error; valid -> nil
```

- [ ] **Step 2:** Run `go test ./internal/benchlabels ./internal/protocolv2 ./internal/workspaceops ./internal/workspacepolicy -run 'Label|Selector|Replay|Recover|Flag|Principal|LabelsBy' -v`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement** the signatures above. In `validRequest`, a non-nil `Labels` must pass `benchlabels.Validate`.
- [ ] **Step 4:** Run `go test -race ./internal/benchlabels ./internal/protocolv2 ./internal/workspace ./internal/workspaceops ./internal/workspacepolicy ./cmd/bench ./internal/architecture`, then one `wc` per package: `wc -l internal/workspace/*.go | tail -1`, `wc -l cmd/bench/*.go | tail -1`, `wc -l internal/protocolv2/*.go | tail -1`, `wc -l internal/workspacepolicy/*.go | tail -1`, `wc -l internal/workspaceops/*.go | tail -1`. Expected: PASS; `internal/workspace` ≤ 3942, every other total ≤ 4000.
- [ ] **Step 5: Commit** `git commit -m "workspace: immutable labels set at creation"`

---

### Task 2: State schema 32 (SuperBench)

**Files:**
- Modify:
  - `internal/remoteschema/schema.go`: `SchemaVersion = 32`; new `Upgrade32`; new `Upgrade(tx, from)`.
  - `internal/remoteschema/audit.go`: the new columns on both records.
  - `internal/benchstate/records.go:20`: `SchemaVersion = 32`.
  - `internal/benchstate/migration.go`: read the existing 30 and 31 branches first, and add 32 without reordering them (F13). The early `if version == 30 { return remoteschema.Upgrade31(tx) }` (line 39) becomes `if version == 30 || version == 31 { return remoteschema.Upgrade(tx, version) }`. The two other `Upgrade31(tx)` calls, which end the pre-30 upgrade paths (lines 152 and 209), become `remoteschema.Upgrade(tx, 30)`. The early return at `version == SchemaVersion` (now 32) stays where it is, so benchstate never calls `Upgrade` at 32. **Net 0 lines**.
- Create: `internal/remoteschema/watch.go` (watch-scope rows).
- Test: `internal/remoteschema/{migrate_test.go,schema_test.go,watch_test.go}`.

**Interfaces:**
- Produces:
  ```go
  func Upgrade(tx *sql.Tx, v int) error // 30: Upgrade31 then Upgrade32; 31: Upgrade32; 32: no-op, nil (idempotent); > 32: ErrAuthority (F13)
  func Upgrade32(tx *sql.Tx) error
  // CertificateRecord gains: Mode string ("write"|"read"), GrantID, Principal string
  // SessionRecord gains: Access string ("write"|"read"), GrantID, Principal string (spec §7 "who", F27)
  type WatchScope struct { ID, Key, BenchID, GrantID, Principal string; Serial uint64; Root, BootID, HostID string; CreatedAt time.Time }
  func InsertWatchScope(tx *sql.Tx, s WatchScope) error
  func DeleteWatchScope(tx *sql.Tx, id string) error
  func WatchScopes(r Reader, benchID string) ([]WatchScope, error) // benchID "" = all
  ```
- Upgrade32 SQL, all in the caller's transaction:
  ```sql
  ALTER TABLE remote_certificates ADD COLUMN mode TEXT NOT NULL DEFAULT 'write' CHECK(mode IN ('write','read'));
  ALTER TABLE remote_certificates ADD COLUMN grant_id TEXT NOT NULL DEFAULT '';
  ALTER TABLE remote_certificates ADD COLUMN principal TEXT NOT NULL DEFAULT '';
  ALTER TABLE remote_sessions ADD COLUMN access TEXT NOT NULL DEFAULT 'write' CHECK(access IN ('write','read'));
  ALTER TABLE remote_sessions ADD COLUMN grant_id TEXT NOT NULL DEFAULT '';
  ALTER TABLE remote_sessions ADD COLUMN principal TEXT NOT NULL DEFAULT '';
  CREATE TABLE remote_grants(id TEXT PRIMARY KEY,principal TEXT NOT NULL,scope TEXT NOT NULL,mode TEXT NOT NULL CHECK(mode IN ('read','write')),created_by TEXT NOT NULL,created_at TEXT NOT NULL,expires_at TEXT NOT NULL DEFAULT '',removed_at TEXT NOT NULL DEFAULT '');
  CREATE INDEX remote_grants_active ON remote_grants(removed_at);
  CREATE TABLE remote_watch_scopes(id TEXT PRIMARY KEY,key TEXT NOT NULL,bench_id TEXT NOT NULL,grant_id TEXT NOT NULL,principal TEXT NOT NULL,serial INTEGER NOT NULL,root TEXT NOT NULL,boot_id TEXT NOT NULL,host_id TEXT NOT NULL,created_at TEXT NOT NULL);
  CREATE INDEX remote_watch_scopes_bench ON remote_watch_scopes(bench_id);
  PRAGMA user_version=32;
  ```
  `Upgrade32` refuses (`ErrAuthority`) when `remote_grants` or `remote_watch_scopes` already exists.

- [ ] **Step 1: Write the failing tests**

```go
func TestUpgradeFromThirtyOneAddsGrantsAndWatchScopes(t *testing.T) // a v31 DB with one cert row and one session row -> user_version 32; old rows mode=='write', access=='write', grant_id==''; tables exist
func TestUpgradeFromThirtyReachesThirtyTwo(t *testing.T)            // lease identity assigned (as 31) and v32 tables present
func TestUpgradeFromLegacyReachesThirtyTwo(t *testing.T)
func TestUpgradeIsIdempotentAtThirtyTwo(t *testing.T)               // benchstate.Migrate twice: second is a no-op, rows unchanged; Upgrade(tx, 32) == nil; Upgrade(tx, 33) -> ErrAuthority
func TestUpgrade32RefusesExistingGrantTable(t *testing.T)           // -> ErrAuthority
func TestWatchScopeRows(t *testing.T)                               // insert two benches, WatchScopes("b1") len 1, WatchScopes("") len 2, delete -> 0
func TestAuditRecordsCarryMode(t *testing.T)                        // RecordCertificate{Mode:"read",GrantID,Principal} round-trips through Recent
func TestWatcherSessionRowsNameWho(t *testing.T)                    // F27: StartSession{Access:"read",GrantID,Principal} round-trips through Recent; writer rows have GrantID == "" and Principal == ""
```

- [ ] **Step 2:** Run `go test ./internal/remoteschema -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remoteschema ./internal/benchstate ./internal/remotestate ./internal/workspaceops ./internal/architecture`, then `wc -l internal/benchstate/*.go | tail -1` and `wc -l internal/remoteschema/*.go | tail -1`. Expected: PASS; each ≤ 4000.
- [ ] **Step 5: Commit** `git commit -m "state: grants and watch scopes (schema 32)"`

---

### Task 3: The `remote_watchers` switch and the remote policy file (SuperBench)

**Files:**
- Modify: `internal/activation/activation.go` (`RemoteWatchers bool`, key `remote_watchers`; an exported fixed-file reader, if `Load`'s checks are not already one).
- Create: `internal/activation/watchers_test.go`, `internal/remotepolicy/{policy.go,load_linux.go,load_other.go,policy_test.go,fuzz_test.go}`.

**Interfaces:**
- Produces (activation):
  - `Switches.RemoteWatchers`. `String()` appends ` remote_watchers=%t`.
  - `Check` refuses `"remote_watchers requires remote_access"`.
  - `func ReadFixed(path string, max int) ([]byte, error)`: the same file checks `Load` applies to `FixedPath` (regular, root-owned, not a symlink, not group or world writable, nlink 1, size ≤ max); a missing file gives `os.ErrNotExist`.
  - Each check refuses with its own error, in this order, so each refusal is visible to a test file owned by the test uid (F7): `ErrFixedSymlink`, `ErrFixedType` (not regular), `ErrFixedLinks` (nlink ≠ 1), `ErrFixedMode` (group or world writable), `ErrFixedSize`, then `ErrFixedOwner` (not root-owned). Each wraps `ErrActivation`.
- Produces (remotepolicy):
  ```go
  const FixedPath = "/etc/superbench/remote-policy.json"
  const Version = "superbench.remote-policy.v1"
  const MaxPolicy = 64 << 10
  type Coordinator struct { Name string; UID uint32; Ceiling []benchlabels.Selector; MaxGrantHours uint32 }
  type Policy struct { Coordinators []Coordinator }
  var ErrPolicy error
  func Parse(raw []byte) (Policy, error)
  func Load() (Policy, error) // LoadFrom(FixedPath)
  func LoadFrom(path string) (Policy, error) // missing file -> Policy{}, nil; the seam Task 10's off-path test uses (F8)
  func (p Policy) ByUID(uid uint32) (Coordinator, bool)
  func (p Policy) ByName(name string) (Coordinator, bool)
  func (c Coordinator) InCeiling(labels map[string]string, labelsBy uint32) bool // labelsBy == c.UID && len(labels) > 0 && any selector Match (key and value, or key=* for any value)
  // The only ceiling check (F14): admission calls it with the bench's labels; AddGrant calls it with the bench's labels for a
  // bench scope, and with InCeiling(map[string]string{k: v}, c.UID) for a label:k=v scope (F15).
  ```
- Parse rules:
  - Strict JSON, exact keys (`version`, `coordinators`; per entry `name`, `uid`, `ceiling`, `max_grant_hours`), no duplicates.
  - `name` `^[a-z][a-z0-9-]{0,31}$`; `uid` 1–4294967294.
  - Names and uids unique. 1–32 ceiling selectors; `max_grant_hours` 1–168, default 24 when absent.
  - At most 16 coordinators.
  - Any other key (for example `keys` or `issuers`) refuses until M4/M5.

- [ ] **Step 1: Write the failing tests**

```go
func TestRemoteWatchersParses(t *testing.T)            // with remote_access + fresh_payload + address -> RemoteWatchers
func TestRemoteWatchersRequiresRemoteAccess(t *testing.T)
func TestDefaultsKeepWatchersOff(t *testing.T)
func TestPolicyParses(t *testing.T)                    // one coordinator {"name":"suite","uid":997,"ceiling":["board=*"]} -> MaxGrantHours 24
func TestPolicyRefusals(t *testing.T)                  // uid 0, duplicate uid, duplicate name, "Suite", 0 or 169 hours, empty ceiling, "keys":[], unknown field, wrong version, 65 KiB
func TestInCeilingNeedsSameCreator(t *testing.T)       // labels board=a by 997 -> true; by 998 -> false; no labels -> false
func TestInCeilingMatchesKeyAndValue(t *testing.T)     // F15: ceiling ["board=a"]: {board:a} true, {board:b} false; ceiling ["board=*"]: {board:b} true
func TestLoadMissingFileIsEmpty(t *testing.T)
func TestReadFixedRefusesUnsafeFiles(t *testing.T)     // F7, Linux, every file owned by the test uid, each asserted by its own error:
//   symlink -> ErrFixedSymlink; directory and FIFO -> ErrFixedType; hard link (nlink 2) -> ErrFixedLinks;
//   mode 0620 and 0602 -> ErrFixedMode; MaxPolicy+1 bytes -> ErrFixedSize; a clean 0644 file -> ErrFixedOwner (when not root)
func FuzzParsePolicy(f *testing.F)
```

- [ ] **Step 2:** Run `go test ./internal/activation ./internal/remotepolicy -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** Add the architecture entry `"internal/remotepolicy": {"internal/activation", "internal/benchlabels"}`.
- [ ] **Step 4:** Run `go test -race ./internal/activation ./internal/remotepolicy ./cmd/benchd ./internal/architecture`, then `wc -l internal/activation/*.go | tail -1`. Expected: PASS; ≤ 4000.
- [ ] **Step 5: Commit** `git commit -m "activation: remote_watchers, and the coordinator ceiling policy file"`

---

### Task 4: The grant store (SuperBench)

**Files:**
- Create: `internal/remotegrant/{grant.go,store.go,cache.go,grant_test.go,store_test.go}`.
- Modify: the architecture edges (`"internal/remotegrant": {"internal/benchlabels", "internal/remotepolicy"}`).

**Interfaces:**
- Produces:
  ```go
  const ModeRead, ModeWrite = "read", "write"
  type Scope struct { BenchID string; Label benchlabels.Selector } // exactly one set; Label.Value never "*"
  func ParseScope(s string) (Scope, error)  // "bench:<32 hex>" | "label:<k>=<v>"
  func (s Scope) String() string
  // principals are checked with benchlabels.ValidPrincipal (Task 1); remotegrant defines no copy (F14)
  func OperatorCreator(uid uint32) string   // "operator:<uid>"
  func CoordinatorCreator(name string) string // "coordinator:<name>"
  type Grant struct { ID, Principal, Scope, Mode, CreatedBy string; CreatedAt, ExpiresAt, RemovedAt time.Time }
  type Bench struct { ID string; Labels map[string]string; LabelsBy uint32 }
  func (g Grant) Active(now time.Time) bool  // RemovedAt zero && (ExpiresAt zero || now < ExpiresAt)
  func (g Grant) Covers(b Bench, principal, mode string, now time.Time, p remotepolicy.Policy) bool
  //   Active, g.Mode == mode, g.Principal == principal, scope matches b (bench id equal, or label selector Match),
  //   and when CreatedBy is "coordinator:<n>": p.ByName(n) exists and InCeiling(b.Labels, b.LabelsBy)
  var ErrGrant, ErrNotFound error
  type Reader interface { Query(string, ...any) (*sql.Rows, error); QueryRow(string, ...any) *sql.Row }
  func Insert(tx *sql.Tx, g Grant, now time.Time) (Grant, error) // ID = model-style 32-hex nonce; idempotent on active (Principal,Scope,Mode,CreatedBy): same ID, ExpiresAt = later (zero = never wins)
  func Remove(tx *sql.Tx, id string, now time.Time) (Grant, error) // sets removed_at; already removed -> ErrNotFound
  func LoadActive(r Reader, now time.Time) ([]Grant, error)
  func Recent(r Reader, limit int) ([]Grant, error) // active and removed, newest first
  const MaxGrantRows = 10000 // Insert prunes the oldest removed or expired rows beyond it
  type Cache struct{ /* RWMutex, map by ID */ }
  func NewCache(gs []Grant) *Cache
  func (c *Cache) Put(g Grant); func (c *Cache) Drop(id string); func (c *Cache) Get(id string) (Grant, bool); func (c *Cache) All() []Grant
  ```

- [ ] **Step 1: Write the failing tests**

```go
func TestParseScope(t *testing.T) // ok: "bench:"+32hex, "label:card=card_AB12CD"; refused: "bench:XYZ", "label:card=*", "label:card", "key:x", ""
func TestCoversBench(t *testing.T)    // bench scope covers only that ID; principal mismatch, mode "write", expired, removed -> false
func TestLabelGrantCoversOnlySameCreator(t *testing.T) // Review Focus 3: coordinator label grant covers only benches with LabelsBy == coordinator uid
func TestOperatorLabelGrantCoversRecreatedBench(t *testing.T) // F1: operator label grant card=X covers bench A labelled card=X by uid 997, and its re-created successor (new ID) labelled card=X by uid 998
func TestGrantTimesWholeSecondUTC(t *testing.T) // F22: Insert with ExpiresAt 12:00:00.5 -> stored "…T12:00:00Z" (truncated); rows read back have no fraction
func TestCeilingIntersectsCoordinatorGrants(t *testing.T) // Review Focus 4: coordinator grant bench:<id> on a bench labelled board=a by the coordinator: ceiling ["board=a"] -> true, ["board=b"] -> false, coordinator removed from policy -> false
func TestInsertIsIdempotentAndExtends(t *testing.T) // same tuple twice: same ID, ExpiresAt = later; other created_by -> new ID
func TestRemoveThenInsertMakesNewID(t *testing.T)
func TestLoadActiveSkipsRemovedAndExpired(t *testing.T)
func TestInsertPrunesBeyondMax(t *testing.T)
```

- [ ] **Step 2:** Run `go test ./internal/remotegrant -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** Times are stored as RFC 3339 UTC text to whole seconds, with no fraction (F22), and `""` means zero. `Covers` calls `remotepolicy.Coordinator.InCeiling` and never matches selectors itself (F14).
- [ ] **Step 4:** Run `go test -race ./internal/remotegrant ./internal/architecture`. Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "remote: the watch grant store and its one check"`

---

### Task 5: Watcher certificates (SuperBench, security-sensitive)

**Files:**
- Modify: `internal/remoteca/certificate.go`, and the architecture edge `internal/remoteca` + `internal/benchlabels` (for `ValidPrincipal`, F14).
- Test: `internal/remoteca/{watcher_test.go,certificate_test.go,fuzz_test.go}`.

**Interfaces:**
- Produces:
  ```go
  const WatchExtensionName = "superbench-watch@superbench.dev"
  const WatcherValidity = 15 * time.Minute
  // Claims gains: Mode string ("write" | "read"), GrantID, Principal string. parseExtension sets Mode "write".
  func (a *Authority) IssueWatcher(authorizedKey string, c Claims, now time.Time) (Issued, error)
  //   requires c.Mode == "read", hex32 BenchID and GrantID, benchlabels.ValidPrincipal(Principal),
  //   empty LeaseID/ExecutionID/Generation 0. KeyId = GrantID, principal "b-"+BenchID,
  //   ValidAfter = now-ClockSkew (1 minute backdate), ValidBefore = now+15m (F20),
  //   Extensions = {"permit-pty": "", WatchExtensionName: "v1 read <grant id> <principal>"}
  ```
- `Verify` changes:
  - Exactly one of `ExtensionName` and `WatchExtensionName` must be present.
  - The window bound is per mode: write ≤ 31 minutes, read ≤ 16 minutes (15 minutes of validity plus the 1-minute backdate). Any time outside [valid_after, valid_before] is refused (F20).
  - For read: `KeyId == GrantID`, and `Claims{BenchID, Mode:"read", GrantID, Principal}`.
  - A `Verify` option is needed to refuse read certificates when watchers are off: `func (a *Authority) Verify(user string, key ssh.PublicKey, now time.Time) (Claims, *ssh.Certificate, error)` stays, and `func (a *Authority) AllowWatchers(on bool)` is set once at start (default false: read certificates are refused).

- [ ] **Step 1: Write the failing tests**

```go
func TestIssueWatcherShape(t *testing.T) // KeyId == GrantID; ValidPrincipals == ["b-"+BenchID]; ValidBefore-ValidAfter == 16*60; extensions exactly permit-pty + WatchExtensionName; no lease extension
func TestIssueWatcherRefusesClaims(t *testing.T) // Mode "write", lease fields set, bad principal, bad grant id -> ErrCertificate
func TestVerifyWatcher(t *testing.T)    // AllowWatchers(true): returns Claims{Mode:"read",...}; AllowWatchers(false): refused
func TestVerifyRefusesMixedOrStretched(t *testing.T) // both extensions; read cert with 31-min window (self-signed with the test CA); KeyId != grant id; "v1 write" value under the watch name -> ErrCertificate
func TestWriterClaimsCarryMode(t *testing.T) // IssueWriter + Verify -> Mode "write"
func TestVerifyWatcherWindowEdges(t *testing.T) // F20: issued at T: Verify at T-1m ok, T-1m-1s refused, T+15m-1s ok, T+15m refused
func FuzzVerify(f *testing.F)           // seed a watcher cert too
```

- [ ] **Step 2:** Run `go test ./internal/remoteca -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remoteca ./internal/remotessh ./internal/remoteapi ./internal/architecture` (the writer paths must still pass), then `go test ./internal/remoteca -run '^$' -fuzz FuzzVerify -fuzztime 60s` (local only), then `wc -l internal/remoteca/*.go | tail -1`. Expected: PASS, no crashers; ≤ 4000.
- [ ] **Step 5: Commit** `git commit -m "remoteca: 15-minute watcher certificates bound to a grant"`

---

### Task 6: `bench-payload` read access (SuperBench, security gate A)

**Files:**
- Modify:
  - `internal/payloadwire/session.go`: `SessionVersion = "superbench.payload-session.v2"`; `Access` field.
  - `internal/payloadsession/namespace_linux.go`: `Enter` gains `readOnly bool`.
  - `internal/payloadsession/other.go`.
  - `internal/payloadexec/session_linux.go`: **+4 lines max**.
  - `internal/remotesession/launch_linux.go`: frame `Access` from `Admission.Access`.
  - `internal/remotestate/admit.go`: `Admission.Access string`, set to `"write"` for writers (watchers in Task 8).
  - `internal/architecture/confine_test.go`.
  - `scripts/check-identity-ci.py`: `TESTS` gets the new fixture and markers.
- Create: `internal/payloadsession/watch.go` (`WatcherEnvironment`), `internal/payloadsession/watch_linux_test.go`, privileged fixture `internal/payloadsession/watch_fixture_linux_test.go` (`//go:build linux && serviceidentityfixture`).
- Test: `internal/payloadwire/session_test.go`, `session_fuzz_test.go`.

**Interfaces:**
- Produces:
  ```go
  // payloadwire
  type SessionRequest struct { Version, Key, LayoutID, PolicyDigest string; Scope Scope; Mode, Command, Term, Access string } // Access "write" | "read", required
  // payloadsession
  func Enter(p payloadpolicy.Policy, key string, bench *os.File, readOnly bool) error
  //   readOnly: the remount of the moved bench is MS_REMOUNT|MS_BIND|MS_RDONLY|MS_NOSUID|MS_NODEV, and verify() also
  //   requires fstatfs(mounted).Flags & ST_RDONLY (stRdonly); writers are unchanged (flag clear).
  func WatcherEnvironment(home, tmp string, ambient []string, read bool) (string, string, []string)
  //   read: home = tmp = "/tmp", ambient + "GIT_OPTIONAL_LOCKS=0"; write: unchanged
  ```
- In `Session()`, the only lines that change are `payloadsession.Enter(p, s.Key, b.cwd, s.Access == "read")` and one `home, tmp, ambient = payloadsession.WatcherEnvironment(home, tmp, ambient, s.Access == "read")` before `Environment(...)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestSessionRequestAccess(t *testing.T)        // Access "" or "admin" -> ErrRequest; "read" with exec/shell/sftp ok
func TestSessionV1FrameRefused(t *testing.T)        // a canonical v1 frame -> ErrFrame / ErrRequest
func TestWatcherEnvironment(t *testing.T)           // read -> "/tmp","/tmp", contains GIT_OPTIONAL_LOCKS=0; write -> inputs unchanged
func TestLaunchFrameCarriesAccess(t *testing.T)     // remotesession builds Access from Admission.Access; empty Access -> refused before sudo
func FuzzParseSessionRequest(f *testing.F)          // F26, the frame-decoding target: seeds are v2 shell/exec/sftp frames with Access write and read, plus a v1 frame;
                                                    // never panics; an accepted frame has Access in {write, read} and re-encodes to the same bytes
// confine_test.go
func TestSessionEnterPassesAccessFromFrame(t *testing.T) // session_linux.go: Enter's 4th argument is exactly `s.Access == "read"`
// privileged fixture TestInstalledWatchSessionFixture prints, each only on success:
//   WATCH_ROOT_MOUNT_READ_ONLY        (findmnt -no OPTIONS <DataRoot>/benches/<key> contains "ro"; statfs ST_RDONLY)
//   WATCH_WRITES_REFUSED_BY_KERNEL    (touch x, rm member/f, mv, chmod, mkdir, git commit --allow-empty -> EROFS / non-zero; tree digest before == after)
//   WATCH_GIT_READS_WORK              (with GIT_OPTIONAL_LOCKS=0 from the frame's environment: git -C member log -1 --format=%H prints the head; git status exits 0 and leaves no index.lock)
//   WATCH_CANNOT_REMOUNT_WRITABLE     (mount -o remount,rw and unshare -Urm mount -o remount,rw fail)
//   WATCH_SHOWS_ONLY_ITS_BENCH        (as M1's SESSION_NAMESPACE_SHOWS_ONLY_ITS_BENCH, in read mode)
//   WATCH_HOME_IS_PRIVATE_TMP         (echo $HOME == /tmp; touch $HOME/x succeeds; absent from the bench)
//   WATCH_SFTP_WRITE_FAILS            (bench-sftp put, mkdir and rename -> failure status each; get works; tree digest unchanged)
//   WRITER_SESSION_STILL_WRITABLE     (Access write: touch succeeds)
```

- [ ] **Step 2:** Run `go test ./internal/payloadwire ./internal/payloadsession ./internal/remotesession ./internal/architecture -v`. Expected: FAIL. (Unprivileged CI proves the frame and the environment only; the kernel proofs are the privileged fixture's, F10.)
- [ ] **Step 3: Implement.** No new syscall: read-only is the existing remount with `MS_RDONLY` added.
- [ ] **Step 4:** Run `go test -race ./internal/payloadwire ./internal/payloadsession ./internal/remotesession ./internal/payloadexec ./internal/remotestate ./internal/architecture` and `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./cmd/bench-payload`. Then run `wc -l internal/payloadexec/*.go | tail -1` (expected ≤ 3999) and `wc -l internal/payloadsession/*.go | tail -1` (expected ≤ 4000). On the staging host, run `df -h /` (≥ 2 GiB free), then `sudo python3 scripts/check-ci.py --privileged-only` in a `claude-sbm3-` worktree. Expected: PASS, with every M1 `SESSION_*` marker and each of `WATCH_ROOT_MOUNT_READ_ONLY`, `WATCH_WRITES_REFUSED_BY_KERNEL`, `WATCH_GIT_READS_WORK`, `WATCH_CANNOT_REMOUNT_WRITABLE`, `WATCH_SHOWS_ONLY_ITS_BENCH`, `WATCH_HOME_IS_PRIVATE_TMP`, `WATCH_SFTP_WRITE_FAILS` and `WRITER_SESSION_STILL_WRITABLE` (F26).
- [ ] **Step 5: Review gate A.** A fresh reviewer on the most capable model reads spec §3, decisions 2–3, `internal/payloadexec/session_linux.go`, `internal/payloadsession`, `internal/payloadwire/session.go` and `internal/remotesession`. They answer yes or no with file:line:
  1. Can a read frame ever produce a writable bench mount?
  2. Can the payload remount it writable (no CAP_SYS_ADMIN, no user namespaces, locked mounts)?
  3. Is `Access` taken only from the benchd-written frame, never from argv or the environment?
  4. Does a v1 frame or an unknown `Access` ever reach `exec`?
  5. Is the watcher's HOME outside the bench?

  Fix any "no" before Task 10. Record the answers in the PR description.
- [ ] **Step 6: Commit** `git commit -m "payload: a fixed read-only access in session mode"`

---

### Task 7: Remote status advertises features and labels (SuperBench)

Small and separate, because AgentPod's label probe depends only on this.

**Files:**
- Modify: `internal/remoteproto/proto.go` (`Status.Features []string`, `Status.Workspace *WorkspaceLabels`), `internal/remoteapi/handler.go` (`status`), `internal/remotestate/status.go`.
- Test: `internal/remoteapi/handler_test.go`, `internal/remoteproto/proto_test.go`.

**Interfaces:**
- Produces: a `remote_status` result that gains:
  - `"features": ["labels"]`, plus `"watchers"` when `remote_watchers` is on (always sorted);
  - with a `key`: `"workspace": {"key","bench_id","labels":{…},"labels_by":<uid>}` (`labels` is `{}` when none).

  Existing fields are unchanged. `type WorkspaceLabels struct { Key, BenchID string; Labels map[string]string; LabelsBy uint32 }`, and the Handler gains `Watchers bool`.

- [ ] **Step 1: Write the failing tests**

```go
func TestStatusAdvertisesFeatures(t *testing.T)   // Watchers false -> ["labels"]; true -> ["labels","watchers"]
func TestStatusShowsWorkspaceLabels(t *testing.T) // key of a labelled bench -> workspace.labels equal, labels_by == creator uid; unknown key -> 404 not_found (unchanged)
func TestStatusOldFieldsUnchanged(t *testing.T)   // remote, certificates, sessions decode with the M2 node's lenient reader (copy its struct shape)
```

- [ ] **Step 2:** Run `go test ./internal/remoteapi ./internal/remoteproto -run Status -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remoteapi ./internal/remoteproto ./internal/remotestate ./internal/remotecli`, then one `wc -l <pkg>/*.go | tail -1` each for `internal/remoteapi`, `internal/remoteproto` and `internal/remotestate`. Expected: PASS; each ≤ 4000.
- [ ] **Step 5: Commit** `git commit -m "remoteapi: remote status names its features and a workspace's labels"`

---

### Task 8: Watcher admission, watch scopes and fences (SuperBench)

**Files:**
- Create: `internal/remotestate/{watch.go,grants.go,watch_test.go,grants_test.go}`.
- Modify:
  - `internal/remotestate/admit.go`: `Admit` dispatches on `c.Mode`.
  - `internal/remotestate/grant.go`: `Manager` gains fields.
  - `internal/workspaceops/remote.go`: `fenceWatchers`.
  - `internal/workspaceops/manager.go`: call it in `Execute`'s `archive` case and at the top of the unexported `reclaim(ctx, key, eligible)`, which both the operator's `reclaim` and `ReclaimIdle` (the idle sweep) go through, so idle reclaim fences watchers too (F28) (+2 lines).
  - The architecture edges (`internal/remotestate` + `internal/remotegrant`, `internal/remotepolicy`).
- Test: `internal/workspaceops/remote_test.go`.

**Interfaces:**
- Consumes: `remotegrant.*` (Task 4), `remotepolicy.Policy` (Task 3), `remoteca.Claims` with `Mode` (Task 5), `remoteschema` watch rows (Task 2), `Admission.Access` (Task 6).
- Produces:
  ```go
  // Manager gains: Grants *remotegrant.Cache; Policy remotepolicy.Policy; Watchers bool
  var ErrForbidden error
  type Caller struct { UID uint32; Coordinator string } // Coordinator "" = operator
  func (m Manager) CallerFor(uid uint32, operators map[uint32]bool) (Caller, bool) // coordinator listing wins; else operator; else false
  func (m Manager) AddGrant(c Caller, principal, scope, key string, expires time.Time) (remotegrant.Grant, error)
  //   exactly one of scope/key; key -> bench:<Workspace.ID> (bench.ErrNotFound if absent);
  //   coordinator: expires required, now < expires <= now+MaxGrantHours, and the scope must be bench:<id> of a bench
  //   InCeiling(bench labels, bench LabelsBy) for it, or label:<k>=<v> with InCeiling(map{k: v}, coordinator uid) — a ceiling selector
  //   matching key and value, or k=* (F15) -> else ErrForbidden; mode "read". Never re-implements selector matching (F14).
  func (m Manager) RemoveGrant(c Caller, id string) (remotegrant.Grant, error) // coordinator: only its own -> else ErrForbidden
  func (m Manager) ListGrants(c Caller, principal, key string) ([]remotegrant.Grant, error) // coordinator: only its own; key filters to grants covering that bench
  type WatchGrant struct { Key string; Claims remoteca.Claims; WorkingDirectory string; GrantExpiresAt time.Time }
  func (m Manager) WatchGrant(c Caller, key, principal string) (WatchGrant, error)
  //   watchable(bench) && some active grant Covers(bench, principal, "read") (coordinator: CreatedBy == its creator) -> Claims{BenchID, Mode:"read", GrantID, Principal};
  //   none -> ErrForbidden; not watchable -> ErrConflict; unknown key -> bench.ErrNotFound; !m.Watchers -> ErrUnavailable
  func (m Manager) OpenWatch(a Admission, serial uint64) (Admission, error) // Scopes.Create(CgroupRoot, nonce) + InsertWatchScope; returns a with Execution = that scope (Kind "watch")
  func (m Manager) CloseWatch(scopeID string) error   // Scopes.Fence + DeleteWatchScope; unknown id -> nil
  func (m Manager) FenceWatchers(benchID string) error // every scope of the bench; benchID "" = all
  ```
- Watcher `Admit` (Mode `"read"`) refuses with `ErrRevoked` unless all of these hold:
  - `m.Watchers` is on;
  - the one bench with `Workspace.ID == c.BenchID` is watchable: `Phase == "ready"`, `Archive == nil`, `Transfer == nil`, `TransferredFrom` absent or complete, `InitializationRepair == nil`;
  - the grant `c.GrantID` is in the cache and `Covers(bench, c.Principal, "read", now, Policy)`.

  The lease is **not** consulted. On success: `Admission{Key, BenchID, LayoutID: Workspace.ID, Root: b.Path, Claims: c, Access: "read"}` with an empty Execution. `OpenWatch` fills it.
- Grant operations write the DB inside `Prep.Update`, then update the cache. A DB failure leaves the cache unchanged.
- `workspaceops.fenceWatchers(key)`: returns nil when `filepath.Join(m.Store.State, "remote")` does not exist (Ruling 17). Otherwise it resolves the bench ID from `Snapshot` and calls `remoteFor(...).FenceWatchers(id)`. A failure refuses the archive or reclaim (`ErrUnavailable`).

- [ ] **Step 1: Write the failing tests** (fake `Scopes`; fixture as in M1's `remotestate/fixture_test.go`)

```go
func TestWatchGrantNeedsCoveringGrant(t *testing.T)    // no grant -> ErrForbidden; operator bench grant -> Claims{Mode:"read",GrantID,Principal,BenchID}
func TestWatchGrantNeedsNoLease(t *testing.T)          // bench released (Lease nil) -> issued
func TestCoordinatorUsesOnlyOwnGrants(t *testing.T)    // operator grant exists, coordinator asks -> ErrForbidden
func TestCoordinatorAddGrantRules(t *testing.T)        // no expiry, expiry > MaxGrantHours, bench outside ceiling, bench labelled by another uid -> ErrForbidden; inside -> ok;
                                                       // F15: ceiling ["board=a"]: label:board=b -> ErrForbidden, label:board=a -> ok; ceiling ["board=*"]: label:board=b -> ok
func TestCoordinatorCannotRemoveOperatorGrant(t *testing.T) // Review Focus 4
func TestAdmitWatcherIgnoresLeaseChanges(t *testing.T)  // grant; release, then re-lease (new generation) -> Admit still ok
func TestAdmitWatcherRefusals(t *testing.T)             // grant removed, expired, Archive set, Phase "reclaiming", Transfer set, Watchers false, policy without the coordinator -> ErrRevoked
func TestWatcherOfReclaimedBenchRefused(t *testing.T)   // Review Focus 3: reclaim + create same key -> old claims (old bench id) ErrRevoked
func TestOpenAndCloseWatchScope(t *testing.T)           // OpenWatch -> Create once, row present, Execution.ID == row id; CloseWatch -> Fence once, row gone
func TestFenceWatchersKillsOnlyThatBench(t *testing.T)
func TestCallerForPrefersCoordinator(t *testing.T)      // uid in operators and policy -> Coordinator "suite"
// internal/workspaceops/remote_test.go
func TestArchiveAndReclaimFenceWatchers(t *testing.T)   // fake records FenceWatchers(benchID) before the store call; failure -> op refused, record unchanged
func TestFenceWatchersSkippedWithoutRemoteDir(t *testing.T) // no <state>/remote -> remoteFor never called
func TestReleaseDoesNotFenceWatchers(t *testing.T)
func TestStopAndStopAdminDoNotFenceWatchers(t *testing.T) // F28: stop and stop_admin -> FenceWatchers never called
func TestIdleReclaimFencesWatchers(t *testing.T)          // F28: ReclaimIdle on an eligible bench -> FenceWatchers(benchID) recorded before the reclaim
```

- [ ] **Step 2:** Run `go test ./internal/remotestate ./internal/workspaceops -run 'Watch|Grant|Coordinator|Caller|Fence|Archive' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remotestate ./internal/workspaceops ./internal/remotegrant ./internal/architecture`, then `wc -l internal/remotestate/*.go | tail -1` and `wc -l internal/workspaceops/*.go | tail -1`. Expected: PASS; each ≤ 4000.
- [ ] **Step 5: Commit** `git commit -m "remote: watcher admission by grant, per-connection watch scopes"`

---

### Task 9: The grant and watch socket routes, and the CLI (SuperBench)

**Files:**
- Modify: `internal/remoteproto/proto.go`, `internal/remoteapi/handler.go` (split into `grants.go` and `watch.go` if it nears 1,000 lines), `internal/client/remote.go`, `internal/remotecli/cli.go`.
- Modify: `cmd/bench/workspace.go`: the dispatch `if op == "remote-credential" || op == "remote-status"` becomes `if strings.HasPrefix(op, "remote-")`, and the usage string gains `|remote-grant|remote-watch`. **Net 0 lines**.
- Test: `internal/remoteproto/{proto_test.go,fuzz_test.go}`, `internal/remoteapi/{grants_test.go,watch_test.go}`, `internal/remotecli/cli_test.go`.

**Interfaces:**
- Produces, the contract that Task 14 pins and Task 15 consumes:
  - **`POST /v2/remote/grants`** (operators and coordinators; `404 watchers_off` when watchers are off). The body is one of:
    - `{"version":"superbench.remote.v1","operation":"grant_add","principal":P,"scope":S}`, or the same with `"key":K` instead of `scope`. Optional `"expires_at":"<RFC 3339 UTC, whole seconds, e.g. 2026-11-29T20:00:00Z>"` (F22).
    - `{…,"operation":"grant_remove","grant_id":"<32 hex>"}`
    - `{…,"operation":"grant_list"}`, with optional `principal` and `key`.

    Replies:
    - `grant_add` and `grant_remove`: `result: Grant`.
    - `grant_list`: `result: {"grants":[Grant…]}` (active only, newest first, at most 200).

    `Grant` JSON is `{"grant_id","principal","scope","mode":"read","created_by","created_at","expires_at","removed_at"}`, where empty times are `""` and every time is whole-second UTC (F22).
  - **`POST /v2/remote/watch`**: `{"version":"superbench.remote.v1","operation":"watcher_certificate","key":K,"principal":P,"public_key":"ssh-ed25519 …"}`.
    - `200` → `result: {"certificate","user","address","host_key","host_key_fingerprint","grant_id","principal","valid_before","working_directory","grant_expires_at"}`.
    - The order is: parse, Fingerprint, `WatchGrant`, `IssueWatcher`, `RecordCertificate{Mode:"read",GrantID,Principal}`, Extend, reply. A record failure is `503` with no certificate.
  - Errors use M1's envelope and static messages:
    - `400 invalid_request`;
    - `403 forbidden` (not an operator or coordinator, no covering grant, outside the ceiling, not its own grant);
    - `404 workspace_not_found` (unknown workspace), `404 not_found` (unknown grant) and `404 watchers_off` (`remote_watchers` off): distinct codes, so a switch problem never masks a missing bench (F3);
    - `409 conflict` (bench not watchable);
    - `503 unavailable`.
  - Go: `remoteproto.GrantRequest`, `remoteproto.Grant`, `remoteproto.GrantList`, `remoteproto.WatchRequest`, `remoteproto.WatchCredential`, `ParseGrantRequest`, `ParseWatchRequest`, with constants `OperationGrantAdd = "grant_add"`, `OperationGrantRemove = "grant_remove"`, `OperationGrantList = "grant_list"`, `OperationWatcher = "watcher_certificate"`. Client: `client.Grant(ctx, socket, remoteproto.GrantRequest) (json.RawMessage, error)` and `client.WatcherCertificate(ctx, socket, remoteproto.WatchRequest) (remoteproto.WatchCredential, error)`.
  - CLI:
    - `bench workspace remote-grant --socket S add --principal P (--scope SCOPE | KEY) [--expires 8h]`;
    - `… remote-grant --socket S remove GRANT_ID`;
    - `… remote-grant --socket S list [--principal P] [KEY]`;
    - `bench workspace remote-watch --socket S --principal P --public-key FILE [--certificate-out FILE] KEY`.

    Output is the result JSON.
  - `remoteapi.Handler` gains `Caller func(uid uint32) (remotestate.Caller, bool)`. Task 10 sets it to a closure over Task 8's `Manager.CallerFor(uid, operators)` (F16).

- [ ] **Step 1: Write the failing tests**

```go
func TestParseGrantRequestStrict(t *testing.T) // both scope and key, neither, write mode field, unknown field, duplicate, expires_at not UTC ("+01:00"), with a fraction ("…:00.5Z"), or not RFC 3339 -> ErrInvalid; "2026-11-29T20:00:00Z" accepted (F22)
func TestParseWatchRequestStrict(t *testing.T)
func FuzzParseGrantRequest(f *testing.F)
func FuzzParseWatchRequest(f *testing.F)
func TestGrantRoutesOffWhenWatchersOff(t *testing.T)   // 404 with code watchers_off for both paths
func TestUnknownWorkspaceIsDistinctFromOff(t *testing.T) // F3: watchers on, unknown key on /v2/remote/watch and grant_add -> 404 workspace_not_found; unknown grant_id on grant_remove -> 404 not_found
func TestReaderCannotGrantOrWatch(t *testing.T)        // reader uid -> 403; State never called
func TestOperatorGrantAddListRemove(t *testing.T)      // add (key) -> scope "bench:"+id; list shows it; remove -> removed_at set; list empty
func TestWatcherCertificateIssues(t *testing.T)        // 200; certificate parses: KeyId == grant_id, extension WatchExtensionName; user "b-"+id; working_directory == bench root; no "lease" field in body
func TestWatcherCertificateWithoutGrantForbidden(t *testing.T)
func TestWatcherRecordFailureWithholdsCertificate(t *testing.T)
func TestWatcherRenewalExtends(t *testing.T)           // two calls -> Extend twice, second later
func TestCoordinatorGrantOutsideCeilingForbidden(t *testing.T)
func TestRemoteGrantAndWatchCLI(t *testing.T)          // fake socket server; flags map to bodies exactly; --certificate-out holds certificate + "\n"
```

- [ ] **Step 2:** Run `go test ./internal/remoteproto ./internal/remoteapi ./internal/remotecli ./internal/client -run 'Grant|Watch' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remoteproto ./internal/remoteapi ./internal/remotecli ./internal/client ./cmd/bench ./internal/architecture`, then one `wc -l <pkg>/*.go | tail -1` each for `cmd/bench`, `internal/remoteapi`, `internal/remoteproto`, `internal/remotecli` and `internal/client`. Expected: PASS; each ≤ 4000.
- [ ] **Step 5: Commit** `git commit -m "remote: grant and watcher certificate routes, and the CLI"`

---

### Task 10: Read sessions through the door, wired into benchd (SuperBench)

**Files:**
- Modify:
  - `internal/remotessh/{server.go,conn.go,session.go,registry.go}`: read identity, watch scope per connection, `MaxWatchSessionsPerBench`.
  - `internal/remotessh/remotesshtest/local.go`: honour `Access`. `read` runs the command with the root bind-mounted read-only when it can (`unshare -rm` if available), else as is; the kernel proof is Task 6 and Task 12.
  - `internal/remoteaccess/access.go`.
- Create: `internal/remotessh/watch_test.go`, `internal/remoteaccess/watch_e2e_linux_test.go`, privileged `internal/remoteaccess/watch_privileged_linux_test.go` (`//go:build linux && serviceidentityfixture`, installed helper, sudo and cgroup; F10).
- Modify: `internal/remoteaccess/fixture_test.go`, `scripts/check-identity-ci.py` (`TESTS` gets `TestInstalledWatcherWritesRefused` and its markers).

**Interfaces:**
- Consumes: Tasks 3, 4, 5, 8 and 9.
- Produces:
  ```go
  // remotessh.Config gains:
  // Task 8's names (F16): remotestate.Manager satisfies it directly.
  type WatchScopes interface {
      OpenWatch(a remotestate.Admission, serial uint64) (remotestate.Admission, error)
      CloseWatch(scopeID string) error
  }
  Watch WatchScopes // nil: read certificates are refused at VerifiedPublicKeyCallback
  const MaxWatchSessionsPerBench = 8
  ```
- Behaviour:
  - A read connection opens its watch scope at its first accepted session channel, reuses it for every later channel, and calls `CloseWatch` exactly once when the connection ends (any reason, panics included).
  - Session audit rows carry `Access: "read"`, `GrantID` and `Principal` from the certificate's claims (F27).
  - The sweep re-admits read connections every second like writers. On refusal it closes the connection, terminates its processes and ends the rows with `revoked`, then calls `CloseWatch` on the scope.
  - `remoteaccess`:
    - `New` loads `remotepolicy.LoadFrom(policyPath)` only when `s.RemoteWatchers`; a load error refuses. `policyPath` is an unexported package variable, `remotepolicy.FixedPath` by default, which tests point elsewhere (F8).
    - `Serve` sets `Authority.AllowWatchers(s.RemoteWatchers)` and, when watchers are on, builds the grant cache from `remotegrant.LoadActive`.
    - It calls `FenceWatchers("")` before `net.Listen` (fail → refuse to serve).
    - It wires `Handler.Caller` as an adapter closure, `func(uid uint32) (remotestate.Caller, bool) { return m.CallerFor(uid, operators) }` (F16), plus `Handler.Watchers`, `Manager.Grants/Policy/Watchers` and `Config.Watch` (the `remotestate.Manager`).
  - `New`'s signature is unchanged, so `cmd/benchd` is untouched.

- [ ] **Step 1: Write the failing tests**

```go
// remotessh (in-process x/crypto/ssh client, fake Admit, remotesshtest.Local)
func TestReadCertificateRefusedWithoutWatch(t *testing.T)   // Config.Watch nil -> handshake fails
func TestReadConnectionOneScope(t *testing.T)               // 3 sessions on one conn -> Open once, Close once at disconnect
func TestWatchSessionLimitSeparateFromWriter(t *testing.T)  // 8 writer + 8 watcher sessions ok; 9th watcher -> ResourceShortage
func TestSweepRevokesWatcher(t *testing.T)                  // Admit flips -> closed within 2s, "sleep 60" terminated, audit "revoked", CloseWatch called
func TestWatcherSessionAuditNamesWho(t *testing.T)          // F27: a read session row has Access "read", GrantID and Principal of the certificate
// remoteaccess, stock OpenSSH, Linux (ssh/scp/sftp required when CI=true)
func TestWatcherEndToEnd(t *testing.T)            // grant via Route (operator) -> watcher cert -> ssh 'git -C <member> log -1 --format=%s; pwd' -> subject + working_directory
func TestWatcherNeedsNoLease(t *testing.T)        // bench released -> watcher ssh works
func TestReleaseDoesNotCutWatcher(t *testing.T)   // watcher 'sleep 5; echo alive' running; writer releases -> output "alive", exit 0
func TestGrantRemovalCutsOpenSession(t *testing.T) // watcher 'sleep 30' -> grant_remove -> ssh exits non-zero within 2s; same cert refused
func TestGrantRemovalClosesIdleWatcher(t *testing.T) // Review Focus 1: `ssh -N` -> grant_remove -> process exits within 2s
func TestArchiveAndReclaimCutWatcher(t *testing.T) // each: open watcher -> archive (or release + reclaim) -> cut within 2s; Fence of the watch scope recorded
func TestIdleReclaimCutsWatcher(t *testing.T)      // F28: open watcher on a released, idle-eligible bench -> ReclaimIdle -> cut within 2s; watch scope fenced
func TestStopDoesNotCutWatcher(t *testing.T)       // F28: watcher 'sleep 5; echo alive' running; writer stop, then stop_admin -> output "alive", exit 0
func TestTransferCutsLiveWatcher(t *testing.T)     // F28: open watcher (live connection, 'sleep 30') -> begin a transfer of the bench -> ssh exits within 2s; audit "revoked"
func TestWrongBenchWatcherRefused(t *testing.T)   // cert for bench A as user b-<B> -> refused; grant on A only, ask for B -> 403
func TestExpiredWatcherRefused(t *testing.T)      // IssueWatcher with now-20m -> refused; test clock past ValidBefore -> conn closed, audit "expired"
func TestWatcherCannotForward(t *testing.T)       // -L, -R, -D, agent forwarding refused exactly as for writers
func TestServeFencesLeftoverWatchScopes(t *testing.T) // Review Focus 5: a scope row from a previous process -> Serve fences it and deletes it before listening
func TestWatchersOffRefusesReadCerts(t *testing.T) // remote_access on, remote_watchers off: a read cert signed by the same CA -> refused; /v2/remote/watch -> 404 watchers_off
func TestWatchersOffIgnoresPolicyFile(t *testing.T) // F8: policyPath -> a file that would fail to parse; remote_access on, remote_watchers off -> New succeeds, Serve serves, a writer ssh 'echo ok' prints ok
func TestOffStateOpensNoPort(t *testing.T)           // M1 off-state test extended: remote_access off -> no listener, no <state>/remote
// privileged (serviceidentityfixture), installed helper, stock OpenSSH, F10: TestInstalledWatcherWritesRefused prints, each only on success:
//   WATCHER_SSH_WRITES_EROFS      (ssh 'touch x; rm member/f; mv a b; mkdir d' -> each "Read-only file system"; tree digest unchanged)
//   WATCHER_SFTP_WRITES_REFUSED   (sftp -b: put, mkdir, rename -> each fails; get works)
//   WATCHER_SCP_REFUSED           (scp local b-<id>@…:member/f -> non-zero exit; file absent)
//   WATCHER_GIT_READS_WORK        (ssh 'git -C member status; git -C member log -1' -> both exit 0, no index.lock; GIT_OPTIONAL_LOCKS=0 in env)
```

- [ ] **Step 2:** Run `go test ./internal/remotessh/... ./internal/remoteaccess -run 'Watch|Read|Grant|Archive|Reclaim|Stop|Transfer|Expired|Wrong|Fences|Off' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `python3 scripts/check-ci.py`. Expected: PASS (gofmt, vet, `go test -race ./...`, builds for both architectures, Python and web tests). Then run `go test ./internal/remotessh -run '^$' -fuzz FuzzSessionRequests -fuzztime 120s` with a read identity seed (local only), and one `wc -l <pkg>/*.go | tail -1` each for `internal/remotessh` and `internal/remoteaccess`. Expected: no crashers; each ≤ 4000. On the staging host, run `df -h /` (≥ 2 GiB), then `sudo python3 scripts/check-ci.py --privileged-only`. Expected: every `WATCHER_*` marker and `--- PASS: TestInstalledWatcherWritesRefused`.
- [ ] **Step 5: Commit** `git commit -m "remote: read-only watcher sessions through the door"`

---

### Task 11: Security review, grants and the door (gate)

**Files:** none changed. Findings go in the PR description; fixes go in follow-up commits on Tasks 4–10.

- [ ] **Step 1:** Dispatch a fresh reviewer on the most capable model with: spec §2, §3, §8 and "Operator decisions"; this plan's Rulings; `internal/remotegrant`, `internal/remotepolicy`, `internal/remoteca`, `internal/remotestate`, `internal/remoteapi`, `internal/remotessh`, `internal/remoteaccess`, and the Task 8 `workspaceops` change.
- [ ] **Step 2:** The reviewer answers each item yes or no, with file:line:
  1. Is the grant checked at auth, at channel open and by the sweep?
  2. Does a removed or expired grant, or a narrowed ceiling, refuse within one sweep?
  3. Can a read certificate ever reach a writable session, or a writer's remote execution scope?
  4. Can a coordinator obtain a certificate, or add a grant, for a bench outside its ceiling or not labelled by its uid?
  5. Can a reader uid do anything remote?
  6. Does any path issue a read certificate with `remote_watchers` off?
  7. Is every watch scope fenced on connection end, on archive and reclaim, and at start?
  8. Are tokens and private keys absent from every new row, log and reply?
  9. Is a watcher certificate's validity 15 minutes with a 1-minute backdate (a 16-minute signed window at most), and does verify, not only issue, refuse any time outside [valid_after, valid_before] and any longer window (F20)?
- [ ] **Step 3:** Fix any "no" and have the same reviewer re-check it before Task 12.

---

### Task 12: Privileged watcher drill on the staging host (SuperBench)

The drill runs its own throwaway benchd instance and never restarts or reconfigures the shared staging benchd (F17). Task 18 does the shared-host upgrade.

**Files:**
- Create: `scripts/test-remote-watch.py`, in the style of `scripts/test-remote-access.py`. It takes `--bench`, `--benchd`, `--fleet-address` and `--name-prefix` (default `claude-sbm3-drill-`).
  - It starts its own benchd as a transient unit `claude-sbm3-drill-benchd`, with state `/var/tmp/claude-sbm3-drill-state`, data `/var/tmp/claude-sbm3-drill-data`, socket `/var/tmp/claude-sbm3-drill-state/benchd.sock`, its own activation file, its own `remote-policy.json` and its own fleet port.
  - It makes its own throwaway workspaces and key pairs under `/var/tmp/claude-sbm3-drill-keys`.
  - It records every name it creates, and on exit stops its unit and removes exactly those names.
- Create: `docs/remote-watch-output.txt` (captured output). The script writes placeholders, never real values: `<bench-id>`, `<address>`, `<fingerprint>`, `<grant-id>`, `<uid>` (F18). The committed file names no host, tailnet address or local path beyond the `claude-sbm3-drill-` prefix.

- [ ] **Step 1:** The drill asserts each of the following, printing a `PASS:` line:
  - a grant plus `remote-watch` issues a certificate whose window is ≤ 16 minutes (15 minutes plus the 1-minute backdate);
  - `ssh … id -u` equals the payload uid, and `ls <data>/benches` shows only this key;
  - `git log -1` and `git status` work (no `index.lock` left), and `touch`, `rm`, `mv`, `git commit`, an `sftp` put, mkdir and rename, and an `scp` to the bench all fail, with the tree digest unchanged (F10);
  - a writer on the same bench writes a file, and the watcher's `cat` sees it;
  - releasing the lease, then `stop` and `stop_admin`, leave the watcher's `sleep 20` running;
  - `remote-grant remove` cuts a running `sleep 60` within 2 s, and its watch scope directory is gone;
  - archive cuts a watcher; reclaim cuts a watcher;
  - a certificate for another bench, an expired certificate, and a watcher certificate after the drill's own instance is restarted with `remote_watchers` off are refused;
  - a `nohup sleep 600 &` left by a watcher is gone after the drill restarts **its own** unit (`systemctl restart claude-sbm3-drill-benchd`).
- [ ] **Step 2:** On the staging host, run `df -h /` (≥ 2 GiB free, F19). The drill uses the installed `bench-payload` and `bench-sftp`, so run it after Task 18 Steps 1–4 have installed this branch's build on the host. First confirm that the installed helper's fixed policy admits the drill instance's data and state roots; if it does not, stop and report. Then run `sudo python3 scripts/test-remote-watch.py --bench /var/tmp/claude-sbm3-build/bench --benchd /var/tmp/claude-sbm3-build/benchd --fleet-address 127.0.0.1:<free port> > docs/remote-watch-output.txt`. Expected: every `PASS:` line and exit 0. The shared `superbench` unit's `ActiveEnterTimestamp` is unchanged before and after.
- [ ] **Step 3: Commit** `git commit -m "remote: privileged watcher drill and its recorded output"`

---

### Task 13: Docs, upgrade notes and CHANGELOG (SuperBench)

**Files:**
- Modify `docs-site/src/content/docs/concepts/remote-access.md`. Add a "Watchers" section:
  - the `remote_watchers` switch;
  - grants (scopes, principals, expiry, who may add them);
  - the coordinator ceiling file;
  - 15-minute read certificates;
  - read-only by the kernel;
  - no lease needed;
  - what cuts a watcher and what does not;
  - that watchers see the whole workspace root, runtime homes included;
  - that the same-creator rule binds coordinator label grants only: an operator label grant covers any bench with the label, a re-created one included (F1);
  - that watcher session rows name the principal and grant id (F27);
  - one `ssh` example.

  Also update "Not built yet" (key list, OIDC, public listener).
- Modify `docs-site/src/content/docs/reference/bench.md`: `remote-grant`, `remote-watch`, `--label`.
- Modify `docs-site/src/content/docs/concepts/payload-identity.md`: session frame v2 and read access.
- Modify `docs/pilot-installation.md`:
  - activation row `remote_watchers` ("requires `remote_access`");
  - the `/etc/superbench/remote-policy.json` format and mode (root:root 0644);
  - the **schema 32 upgrade**: stop the unit, back up state, install, `bench migrate`, then start;
  - "Rollback across schema 32" (restore the pre-32 backup and the v0.0.3 binaries; grants and watch audit rows are lost);
  - that schema 32 is a one-time migration on every activated host, even with every flag off, and that with the flags off no new table is read and no new code path runs (F23).
- Modify `CHANGELOG.md` `## Unreleased`: watchers (off by default), labels, schema 32 and `bench migrate` on every activated host, frame v2 (install `bench-payload` and `benchd` together).
- [ ] **Step 1:** Write the pages.
- [ ] **Step 2:** Run `cd docs-site && npm ci --no-audit --no-fund && npm run build`, then `python3 scripts/check-ci.py`. Expected: PASS (claims, honesty, copy, links).
- [ ] **Step 3: Commit** `git commit -m "docs: watchers, grants and the schema 32 upgrade"`

---

### Task 14: Pin labels, grants and watch (treaty)

**Files:**
- Create:
  - `schemas/superbench/remote-grant-request.v1.json`: the three operations, exact field sets as in Task 9, `additionalProperties: false`, and `oneOf` scope/key for `grant_add`.
  - `schemas/superbench/remote-grant-response.v1.json`.
  - `schemas/superbench/remote-watch-request.v1.json`.
  - `schemas/superbench/remote-watch-response.v1.json`: the ten result fields, all required. `user` `^b-[a-f0-9]{32}$`, `grant_id` `^[a-f0-9]{32}$`, times RFC 3339 UTC to whole seconds with no fraction (`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`, F22), and `grant_expires_at` may be `""`. The same time pattern applies to `expires_at` in `remote-grant-request.v1.json` and to every time in `remote-grant-response.v1.json`.
  - `schemas/superbench/remote-status-response.v1.json`: an envelope whose `result` requires `features`, an open array of unique strings, each matching `^[a-z][a-z0-9_]{0,31}$` (a pattern, not an enum, so M4/M5 can add features; F6), and allows other properties.
- Create `fixtures/superbench-api/remote-watch.json`, with valid and invalid cases for all five. Invalid cases include `scope`+`key`, `mode:"write"`, a 31-hex grant id, a user with a colon, a missing `grant_id`, and an `expires_at` with a fraction or an offset. A valid status case lists an unknown feature (`"keys"`).
- Modify:
  - `schemas/superbench/operation.v2.json`: optional `labels` on `create` and `recover`, with the Ruling 2 patterns, `minProperties: 1`, `maxProperties: 8`;
  - `fixtures/superbench-api/creation.json` (labelled cases);
  - `contracts/registry.json`, crossing `superbench.local-api` (schemas, fixture `cases`, evidence `superbench:internal/remoteproto/proto.go` only, since AgentPod pins the released treaty in Task 15 and the evidence must not name a file that does not exist yet (F5); the crossing stays `partial`);
  - `docs/2026-11-14-superbench-local-api.md` ("Watch grants and watcher certificates" and "Workspace labels").
- [ ] **Step 1:** Add the fixture first, then run `bun test`. Expected: FAIL (schemas missing).
- [ ] **Step 2:** Add the schemas and registry entries.
- [ ] **Step 3:** Run `bun run check`. Expected: exit 0, and compat reports 0 breaking changes against v0.0.22.
- [ ] **Step 4: Cross-check against the producer.** In the Task 9 worktree, write a throwaway uncommitted Go test that runs every fixture request case through `remoteproto.ParseGrantRequest`/`ParseWatchRequest`/`protocolv2.Parse`. Expected: valid cases pass, invalid ones fail.
- [ ] **Step 5: Commit** `git commit -m "contracts: SuperBench watch grants, watcher certificates and workspace labels (proposed)"`. The operator tags treaty `v0.0.23` after merge; record the revision for Task 15.

---

### Task 15: The node's benchd clients for labels, grants and watch (AgentPod node)

**Files:**
- Create: `apps/node-agent/internal/benchworkspace/remote_watch.go`, `remote_watch_test.go`.
- Modify:
  - `apps/node-agent/internal/benchworkspace/request.go`: `Labels map[string]string \`json:"labels,omitempty"\``, `labels` optional in the `create` and `recover` shapes, with Ruling 2 validation.
  - `raw_client.go`: allow-list `PathRemoteGrants` and `PathRemoteWatch`.
- Vendor: the five new schemas, the changed `operation.v2.json` and both fixtures into `testdata/`. Move `testdata/source.json` `revision` to Task 14's release, and raise `contract_test.go`'s expected file count by 6.

**Interfaces:**
- Produces:
  ```go
  const PathRemoteGrants = remoteRoot + "/grants"
  const PathRemoteWatch  = remoteRoot + "/watch"
  func (c *Client) RemoteFeatures(ctx context.Context) ([]string, error) // remote_status without key; 404 -> nil, nil
  type RemoteGrant struct { GrantID, Principal, Scope, CreatedBy string; CreatedAt, ExpiresAt time.Time }
  func (c *Client) RemoteGrantAdd(ctx context.Context, principal, key string, expires time.Time) (RemoteGrant, error)
  func (c *Client) RemoteGrantList(ctx context.Context, principal, key string) ([]RemoteGrant, error)
  func (c *Client) RemoteGrantRemove(ctx context.Context, grantID string) error
  type WatchCredential struct { Certificate, User, Address, HostKey, HostKeyFingerprint, GrantID, Principal, WorkingDirectory string; ValidBefore, GrantExpiresAt time.Time }
  func (c *Client) WatcherCertificate(ctx context.Context, key, principal, publicKey string) (WatchCredential, error)
  ```
  Errors are `*Failure{Code}`, with the M2 codes plus `watchers_off` and `workspace_not_found`, mapped from the reply's code, not its status (F3). Replies are parsed strictly against the vendored schemas. `RemoteFeatures` returns every entry and callers ignore unknown ones (F6). Times are whole-second UTC (F22); `RemoteGrantAdd` truncates `expires` to the second before sending.
- [ ] **Step 1: Write the failing tests**
  - `TestRemoteWatchCorpus`: every vendored valid reply parses, and every invalid one is `ErrInvalid`.
  - `TestRemoteWatchRequestBytesMatchSchema`
  - `TestCreateLabelsBytesMatchSchema`: a labelled create validates against the vendored `operation.v2.json`; an unlabelled create's bytes equal M2's golden bytes.
  - `TestRemoteFeaturesNotFoundIsNone`: a `404` gives `nil, nil`.
  - `TestRemoteFeaturesKeepsUnknown`: `["keys","labels"]` parses, and `labels` is found (F6).
  - `TestWatchRefusalCodesDistinct`: `404 watchers_off` and `404 workspace_not_found` give `*Failure` with those two codes (F3).
  - `TestGrantAddSendsWholeSecondUTC`: `expires` with nanoseconds and a non-UTC zone is sent as `…:00Z` (F22).
  - `TestWatcherCertificateOverSocket`: a fake socket answers 200, then 403 → a credential, then `*Failure{Code:"forbidden"}`.
- [ ] **Step 2:** Run `cd apps/node-agent && go test ./internal/benchworkspace/ -run 'Watch|Grant|Features|Labels'`. Expected: FAIL. Then `wc -l` the `benchworkspace` package's shipped files (the AgentPod cap is 4,000 shipped lines per Go package). Expected: within the cap.
- [ ] **Step 3: Implement**, following `remote.go`'s `remoteEnvelope` and `remoteField`.
- [ ] **Step 4:** Run `go test -race ./...` and `pnpm lint:go`. Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "benchworkspace: clients for benchd labels, watch grants and watcher certificates"`

---

### Task 16: The node labels its benches and answers `bench.watch` / `bench.unwatch` (AgentPod node + contract)

**Files:**
- Modify:
  - `apps/node-agent/internal/benchbridge/handler.go:200`: the `SourceSpec` gains `Labels` when the probe says so.
  - `apps/node-agent/internal/benchdispatch/source_coordinator.go:104` and the file in `apps/node-agent/internal/benchdispatch/` that defines `type SourceSpec struct` (locate it with `grep -n 'type SourceSpec struct' apps/node-agent/internal/benchdispatch/*.go` and name it in the task report, F24): `SourceSpec.Labels map[string]string \`json:"labels,omitempty"\``, copied into the `create` request, and recover likewise.
  - `apps/node-agent/cmd/agentpod-node/run.go`: register the verbs; advertise `bench.watch` only with an installed bench registry.
- Create: `apps/node-agent/internal/benchbridge/{watch.go,watch_test.go,features.go}`, `packages/contract/src/bench-watch.ts`, `packages/contract/src/bench-watch.test.ts`, and one shared fixture `packages/contract/fixtures/bench-watch.json` (valid and invalid `bench.watch`/`bench.unwatch` bodies) that both the Zod test and Go's `watch_test.go` read (F9). If `packages/contract` keeps parity fixtures in another directory, use that one and name it in the report.
- Modify: `packages/contract/src/posture.ts` (`NodeCapability` gains `"bench.watch"`), `src/index.ts`.

**Interfaces:**
- Produces (Go):
  ```go
  const VerbWatch, VerbUnwatch, WatchCapability = "bench.watch", "bench.unwatch", "bench.watch"
  type WatchRequest struct { TenantID, BoardID, StationID, CardID, Principal, PublicKey string; GrantHours int } // json snake_case; GrantHours 1..24
  type WatchReply struct { State, Code string; Credential *WatchCredentialWire; GrantExpiresAt string } // State "issued" | "refused"
  type WatchCredentialWire struct { Certificate, User, Address, HostKey, HostKeyFingerprint, WorkingDirectory, ValidBefore, GrantID, Principal string }
  type UnwatchRequest struct { TenantID, BoardID, StationID, CardID, Principal string }
  type UnwatchReply struct { State, Code string; Removed int } // "revoked" | "absent" | "refused"
  func (h *Handler) Watch(ctx context.Context, req WatchRequest) (WatchReply, error)
  func (h *Handler) Unwatch(ctx context.Context, req UnwatchRequest) (UnwatchReply, error)
  type features struct{ /* cached RemoteFeatures, 10-minute TTL, mutex */ }
  func (h *Handler) labelsSupported(ctx context.Context) bool
  ```
  - Refusal codes: `unavailable`, `unsupported`, `invalid`, `forbidden`, `not_found`, `conflict`, `watchers_off`.
  - `Watch` first probes `RemoteFeatures` for `"watchers"`: absent → `refused/watchers_off` with no grant call. benchd refusals then map by **code**, not status: `watchers_off` → `watchers_off`, `workspace_not_found` → `not_found`, `forbidden` → `forbidden`, `conflict` → `conflict` (F3).
- Produces (TS, `bench-watch.ts`): `BENCH_WATCH_VERB`, `BENCH_UNWATCH_VERB`, `BenchWatchRequest`, `BenchWatchReply`, `BenchUnwatchRequest` and `BenchUnwatchReply` (Zod, strict, the same fields as the Go types); `BenchWatchAdminRequest {cardId, publicKey, hours?: 1..24 default 8}`; `BenchWatchAdminReply {certificate, user, address, hostKey, hostKeyFingerprint, workingDirectory, validBefore, grantId, grantExpiresAt, principal}`; `BenchUnwatchAdminRequest {cardId}`; `BenchUnwatchAdminReply {removed}`.
- Rules the tests pin:
  - **Bench key and profile:** the key is derived exactly as `reclaim` derives it (`"cp_" + sha256(json([tenant, board, card]))`). The profile must match (tenant, board, station) with `Launch` registered-v1 or remote-v1, else `unsupported`.
  - **`Watch`:** `RemoteGrantAdd(principal, key, now + GrantHours h)`, then `WatcherCertificate(key, principal, publicKey)`. The private key never exists on the node: the person sends a public key.
  - **`Unwatch`:** `RemoteGrantList(principal, key)`, then `RemoteGrantRemove` for each, which gives `revoked` with the count, or `absent` when there were none.
  - **Labels:** the create and recover requests carry `{"board": BoardID, "card": CardID}` exactly when `labelsSupported` is true at the moment the spec is first journaled. A replay uses the journaled bytes.

- [ ] **Step 1: Write the failing tests** (fake benchd socket, as `reclaim_test.go`):
  - `TestWatchDerivesKeyLikeReclaim`
  - `TestWatchAddsGrantThenIssues`: the bodies come in that order, with `expires_at` = now+8h.
  - `TestWatchRefusesUnknownProfile`
  - `TestWatchMapsWatchersOff`: features without `"watchers"` → `refused/watchers_off` and no grant call; a `404 watchers_off` reply → `refused/watchers_off`.
  - `TestWatchUnknownBenchIsNotFound`: features list `watchers`, benchd answers `404 workspace_not_found` → `refused/not_found`, never `watchers_off` (F3).
  - `TestUnwatchRemovesOnlyListed`
  - `TestCreateCarriesLabelsWhenAdvertised`: features `["labels"]` → the create body has the labels.
  - `TestCreateWithoutLabelsWhenNotAdvertised`: a `404` or no `"labels"` → the bytes are identical to M2.
  - `TestLabelsProbeCached`: two prepares within 10 minutes → one status call.
  - `TestWatchFixtureParity` (Go) and `bench-watch.test.ts` (TS) read the same `bench-watch.json`: every valid case decodes on both sides, and every invalid case is refused on both (F9).
- [ ] **Step 2:** Run `go test ./internal/benchbridge/ ./internal/benchdispatch/ -run '(?i)watch|labels'` (case-insensitive, so `TestUnwatchRemovesOnlyListed`, `TestLabelsProbeCached` and the parity test all run, F9) and `cd packages/contract && bun test bench-watch`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./...`, `pnpm lint:go`, and `cd packages/contract && bun test` (`node-capabilities.test.ts` sees `bench.watch` on both sides). Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "node: label card benches and relay watcher certificates"`

---

### Task 17: The hub's watch surface and `fleet bench watch|unwatch` (AgentPod hub + fleet CLI)

**Files:**
- Create: `apps/hub/src/services/bridge/bench-watch.ts`, `bench-watch.test.ts`, `apps/hub/tests/integration/bench-watch.test.ts`, `apps/node-agent/cmd/agentpod-fleet/bench_watch.go`, `bench_watch_test.go`.
- Modify:
  - `apps/hub/src/services/bridge/index.ts`: export.
  - `apps/hub/src/routes/admin-bench.ts`: `POST /watch`, `POST /unwatch`; update the header comment.
  - `apps/node-agent/cmd/agentpod-fleet/bench.go`: `case "watch"`, `case "unwatch"`.
  - `apps/node-agent/internal/fleetcli/usage.go`: `BenchUsage`.
  - `apps/node-agent/cmd/agentpod-fleet/skill/SKILL.md`: one line.
- Docs: `docs-site/src/content/docs/use/remote-bench-stages.md` (a "Watching a card's bench" section) and `CHANGELOG.md`.

**Interfaces:**
- Consumes: Task 16's verbs and TS types.
- Produces:
  ```ts
  export interface WatchTarget { nodeId: string; tenantId: string; boardId: string; stationId: string; cardId: string }
  export async function cardWatchTarget(tenantId: string, cardId: string): Promise<WatchTarget | undefined>
  //   newest checkpoint_dispatches row of the tenant whose prepare_request identity.card_id == cardId and prepared IS NOT NULL,
  //   checked with checkedCheckpointAttempt; station = identity.station_id, node = profile.target.node_id (as bench-clearing.ts)
  export async function watchCardBench(userId: string, tenantId: string, req: BenchWatchAdminRequest, deps?): Promise<{ status: number; body: unknown }>
  export async function unwatchCardBench(userId: string, tenantId: string, req: BenchUnwatchAdminRequest, deps?): Promise<{ status: number; body: unknown }>
  export const watchPrincipal = (userId: string) => `agentpod:${userId}` // refuses (400) a user id that fails ^[A-Za-z0-9._@+-]{1,118}$
  ```
  - Before asking, the hub checks that the bench node advertises the `bench.watch` capability (the node's posture, as other bench verbs are gated). If not, it answers 409 naming the fix: `the bench host's node is too old to relay watching; run fleet nodes update` (F21).
  - Status mapping (F21):
    - no attempt for the card → 404 `no bench for this card`;
    - node offline → 503;
    - `invalid` → 400;
    - `forbidden` → 403;
    - `not_found` → 404;
    - `conflict` → 409;
    - `unsupported` → 409, naming `fleet nodes update`;
    - `watchers_off` → 409 `watching is off on this bench host`;
    - `unavailable` → 503;
    - any other refusal → 502 with the code.
  - Bodies never carry a token or a private key. The certificate is public; logs carry only the fingerprint and grant id.
  - Fleet CLI:
    - `fleet bench watch CARD --public-key FILE [--hours N] [--certificate-out FILE] [--known-hosts-out FILE]` writes the certificate (0644) and a `[addr]:port host_key` known_hosts line. It prints `ssh -i <key> -o CertificateFile=<cert> -o UserKnownHostsFile=<kh> -o StrictHostKeyChecking=yes -p <port> <user>@<addr>`, the working directory and both expiry times.
    - `fleet bench unwatch CARD` prints the removed count.
    - With no `--certificate-out`, the default is `<public key without .pub>-cert.pub`, so OpenSSH loads it beside `-i`.
- [ ] **Step 1: Write the failing tests**
  - Unit, `bench-watch.test.ts`:
    - `resolves the newest attempt's bench node for a card`
    - `sends bench.watch with the caller's principal and 8 hours by default`
    - `maps watchers_off to 409`
    - `maps invalid to 400, conflict and unsupported to 409, unavailable to 503` (unsupported's body names `fleet nodes update`)
    - `refuses with 409 before any node call when the node lacks the bench.watch capability`
    - `unwatch sends bench.unwatch for the caller's principal`
    - `never logs the certificate line`
  - Integration: `admin-only: a non-admin gets 403 from /api/admin/bench/watch`.
  - Go, `bench_watch_test.go`:
    - `TestFleetBenchWatchWritesCertAndKnownHosts`: a fake hub server; the files' contents and modes, and the printed ssh line.
    - `TestFleetBenchWatchRefusesPrivateKeyFile`: a file starting `-----BEGIN` is refused before any request.
- [ ] **Step 2:** Run `cd apps/hub && DATABASE_URL=… bun test bench-watch` and `cd apps/node-agent && go test ./cmd/agentpod-fleet/ -run Watch`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run the full AgentPod CI list from Global Constraints. Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "hub: fleet bench watch and unwatch for a card's bench"`

---

### Task 18: Staging deployment and test on workbench

Staging only: the staging bench host (benchd installed there by M1/M2), the staging hub, and the staging node on that host. Production is not touched.

**Files:** none committed beyond Task 12's output. Record each command and its result (fingerprints and grant IDs only) in the session ledger.

- [ ] **Step 1: Check the host.** Run `df -h /` (≥ 2 GiB free), `systemctl is-active superbench`, `sudo -u superbench sqlite3 /var/lib/superbench/state/<state db> 'PRAGMA user_version'` (expect 31; read the DB file name from `docs/pilot-installation.md`), and `grep -E 'remote_access|fresh_payload' /etc/superbench/activation.json`. Expected: active, 31, and both `true`.
- [ ] **Step 2: Build the branch.** Run `df -h /` again (≥ 2 GiB free, F19). In a `claude-sbm3-` worktree of `origin/feat/remote-access-m3`, build the release archive as `.github/workflows/release.yml` does (read it and `.github/release/build.sh`; do not guess). Copy it to `/var/tmp/claude-sbm3-build/`. Expected: five static linux/amd64 executables.
- [ ] **Step 3: Stop, back up, install, migrate.**
  1. `sudo systemctl stop superbench`.
  2. `sudo cp -a /var/lib/superbench/state /var/backups/claude-sbm3-backup-<timestamp>` (for example `claude-sbm3-backup-20261129T1200Z`). Record the exact name (F19).
  3. Run the new revision's `sudo python3 deploy/linux/install.py --upgrade`.
  4. `sudo -u superbench /usr/local/bin/bench migrate --state /var/lib/superbench/state --data /srv/superbench-data`.

  Expected: the backup exists, install exits 0, and migrate reports schema 32. `/etc/superbench/benchd.env` is untouched.
- [ ] **Step 4: Turn watchers on.**
  1. Find the staging node's uid: the AgentPod node unit's `User=` (`systemctl cat` on the node unit), then `id -u <user>`. Confirm it appears in `BENCHD_OPERATOR_UIDS`.
  2. Write `/etc/superbench/remote-policy.json` (root:root 0644): `{"version":"superbench.remote-policy.v1","coordinators":[{"name":"suite","uid":<node uid>,"ceiling":["board=*"],"max_grant_hours":24}]}`.
  3. Add `"remote_watchers": true` to `activation.json`, then `sudo systemctl start superbench`.

  Expected: `bench workspace remote-status --socket /run/superbench/benchd.sock` shows `features: ["labels","watchers"]`, and the log line shows `remote_watchers=true`.
- [ ] **Step 5: SuperBench lanes.** Run `df -h /` (≥ 2 GiB free), then `sudo python3 scripts/check-ci.py --privileged-only` and Task 12's drill (its own `claude-sbm3-drill-*` instance; the shared unit is not restarted). Expected: every `WATCH_*`, `WATCHER_*` and `SESSION_*` marker and every drill `PASS:`.
- [ ] **Step 6: AgentPod on staging.** Merge order: SuperBench PR, then treaty PR and release, then AgentPod PR. A merge to `main` deploys the staging hub. Install the merged AgentPod node build on the staging bench host the way the staging node runbook in `estate/` says (read it). Expected: `fleet bench doctor` is clean for the staging stage, and the node advertises `bench.watch`.
- [ ] **Step 7: Suite drill.** Send a new card through the staging bench stage (remote execution if staging has one, else one-shot with `--keep-bench`). Then:
  1. `bench workspace remote-status --socket … <bench key>` shows `labels {board, card}` with `labels_by` = the node uid.
  2. On the staging host, `ssh-keygen -t ed25519 -N "" -f /var/tmp/claude-sbm3-watch/key`, then `fleet bench watch <card> --public-key /var/tmp/claude-sbm3-watch/key.pub --known-hosts-out /var/tmp/claude-sbm3-watch/kh` (the workbench CLI is staging). Expected: a certificate and the ssh line.
  3. Using the printed line: `git -C <member> log -1 --oneline` prints, `touch x` fails with "Read-only file system", and `sftp put` fails.
  4. While the agent works (remote stage), `cat` a file it wrote. Expected: the watcher sees it.
  5. With a watcher `ssh … sleep 120` open, run `fleet bench unwatch <card>`. Expected: ssh exits within 2 s, and `remote-status` shows the session ended `revoked`.
  6. Watch again, let the card finish, and let clearing reclaim the bench. Expected: the session is cut, and the same certificate is refused.
- [ ] **Step 8: Ceiling check.** As root on the host, `bench workspace remote-grant --socket … add --principal claude-sbm3-x --scope bench:<id of a bench made by hand with no labels>` succeeds (operator). The same request sent as the node uid (`sudo -u <node user> bench …`) is `403`. Expected: both.
- [ ] **Step 9: Clean up.** Remove, by the exact names recorded in this task (never a glob, F19): `/var/tmp/claude-sbm3-build`, `/var/tmp/claude-sbm3-watch`, the `claude-sbm3-` worktree, and the hand-made grant (`remote-grant remove <id>`). The drill already removed its own `claude-sbm3-drill-*` names. Keep `/var/backups/claude-sbm3-backup-<timestamp>` until Task 19 has passed, then remove it by its recorded name. Leave watchers on for staging.

**Rollback:** set `remote_watchers` to false and restart (watchers off; labels stay harmless). For a full rollback: stop, restore `/var/backups/claude-sbm3-backup-<timestamp>` (the recorded name) and the M2 binaries ("Rollback across schema 32"), then start.

---

### Task 19: Production release and check on bench-1

Operator-approved for this goal. Every command on the production bench host runs as `ssh foundry 'ssh bench-1 "<command>"'`. Only the operator pushes `v*` tags, and the guard asks before each.

**Prerequisites:**
- The SuperBench PR is merged, and the operator has tagged `v0.0.4`. Per `release.yml` this only publishes binaries; read `.github/release-config.json` to confirm.
- The treaty PR is merged and tagged `v0.0.23` (publishes npm).
- The AgentPod PR is merged, and the operator has tagged `v0.1.137` (deploys the production hub and publishes node binaries).
- Run the `release-prep` agent for each product before asking for its tag.

- [ ] **Step 1: Check bench-1.** Run `df -h /`, `systemctl is-active superbench`, the schema check (expect 31), and `cat /etc/superbench/activation.json` (expect `remote_access` and `fresh_payload` true). Diff the shipped `deploy/linux/install.py` against the one installed before running it (memory rule: diff live before deploying provision scripts).
- [ ] **Step 2: Upgrade.**
  1. Download the `v0.0.4` release archive to `/var/tmp/sbm3-v004/` on bench-1 and verify its checksum against the release.
  2. `sudo systemctl stop superbench`.
  3. `sudo cp -a /var/lib/superbench/state /var/backups/superbench-state-pre32-<yyyymmdd>`.
  4. `sudo python3 deploy/linux/install.py --upgrade`.
  5. `sudo -u superbench /usr/local/bin/bench migrate --state /var/lib/superbench/state --data /srv/superbench-data` (schema 32).

  Expected: each step exits 0.
- [ ] **Step 3: Turn on.** Write `/etc/superbench/remote-policy.json` with the production node's uid (found as in Task 18 Step 4) and `"ceiling":["board=*"]`. Add `"remote_watchers": true` and start. Expected: `remote-status` lists `["labels","watchers"]`.
- [ ] **Step 4: Node.** Upgrade the production bench node to `v0.1.137` as the production node runbook in `estate/` says. Expected: the node advertises `bench.watch`, and `fleet bench doctor` (laptop CLI = production) is clean for every production bench stage.
- [ ] **Step 5: Production check.** On a card that has a live bench created after Step 4 (labels present; check with `remote-status <key>`), from the laptop:
  1. `fleet bench watch <card> --public-key <laptop key>.pub --known-hosts-out <file>`, then run the printed ssh with `git log -1` (expect it to work) and `touch x` (expect it to fail, read-only).
  2. `fleet bench unwatch <card>` cuts an open `sleep 60` within 2 s.
  3. `remote-status <key>` on bench-1 shows the read certificate and sessions (`access read`) and no token.
  4. The writer path is unaffected: the next remote-stage or one-shot card on that host settles.
- [ ] **Step 6: Record.** Write a short evidence note in the SuperBench PR thread and the session ledger (fingerprints and grant IDs only, no host names in shipped docs).

**Rollback:** set `remote_watchers` to false and restart. A full rollback restores the pre-32 backup and the `v0.0.3` binaries (pilot guide), and the AgentPod node stays on `v0.1.137` (the watch verbs answer `watchers_off`, and labels are not sent once benchd stops advertising them).

---

## Test plan against the design's "Left to the builder"

| Design item | Where it is proved |
| --- | --- |
| Stock OpenSSH client tests | Task 10 (`TestWatcherEndToEnd`, `TestGrantRemovalCutsOpenSession`, forwarding refused), Task 12 drill, Task 18 Step 7 |
| Read-only enforced by the kernel (writes fail) | Privileged lane only (F10): Task 6 fixture `WATCH_WRITES_REFUSED_BY_KERNEL`, `WATCH_CANNOT_REMOUNT_WRITABLE`, `WATCH_SFTP_WRITE_FAILS`, `WATCH_GIT_READS_WORK`; Task 10 `TestInstalledWatcherWritesRefused` (ssh, sftp mkdir/rename/put, scp, git status/log); Task 12; Tasks 18 and 19 `touch`. Unprivileged CI proves the frame and the policy. |
| Wrong-bench and expired watcher certificates refused | Task 5 `TestVerifyRefusesMixedOrStretched`; Task 8 `TestWatcherOfReclaimedBenchRefused`; Task 10 `TestWrongBenchWatcherRefused`, `TestExpiredWatcherRefused`; Task 12 |
| Grant removal cuts open watcher sessions | Task 10 `TestGrantRemovalCutsOpenSession`, `TestGrantRemovalClosesIdleWatcher`; Task 12; Task 18 Step 7.5; Task 19 Step 5.2 |
| Archive/reclaim/transfer cuts; release and stop do not | Task 8 (`TestIdleReclaimFencesWatchers`, `TestStopAndStopAdminDoNotFenceWatchers`), Task 10 `TestArchiveAndReclaimCutWatcher`, `TestIdleReclaimCutsWatcher`, `TestTransferCutsLiveWatcher`, `TestReleaseDoesNotCutWatcher`, `TestStopDoesNotCutWatcher`; Task 12 |
| A watcher never sees another bench | Task 6 `WATCH_SHOWS_ONLY_ITS_BENCH`; Task 12 |
| Off state opens nothing | Task 10 `TestOffStateOpensNoPort`, `TestWatchersOffIgnoresPolicyFile`, `TestWatchersOffRefusesReadCerts`; Task 9 `TestGrantRoutesOffWhenWatchersOff`; Task 8 `TestFenceWatchersSkippedWithoutRemoteDir` |
| Standalone CI with no suite product | Ordinary CI lane: every SuperBench test runs with only Go, OpenSSH and SQLite; no AgentPod, SuperPipeline or Accounts code or network |
| Fuzzing | Task 3 `FuzzParsePolicy`, Task 5 `FuzzVerify`, Task 6 `FuzzParseSessionRequest`, Task 9 request fuzzers, Task 10 `FuzzSessionRequests` |

## Self-review notes

- **Spec coverage:** §2 watcher certificate → 5, 9. §3 watcher sessions and the read-only bind → 6, 10. "Never another bench" → 6. Limits → 10 (Ruling 14). §7 audit → 2, 9, 10. §8 off → 3, 8, 10. Operator decisions: grants per bench/label → 1, 4, 8; hub within the ceiling → 3, 8, 16, 17; `--reader-uids` grants nothing → 9 `TestReaderCannotGrantOrWatch`. Key list, OIDC and the public listener: not here (M4–M6); Task 4's store and `Covers` are their entry point.
- **Types used across tasks:**
  - `remoteca.Claims{Mode, GrantID, Principal}`;
  - `remotestate.Admission.Access`, `Caller`, `CallerFor`, and `OpenWatch`/`CloseWatch` (the `remotessh.WatchScopes` methods);
  - `benchlabels.ValidPrincipal` and `remotepolicy.Coordinator.InCeiling` as the only principal and ceiling checks;
  - `remotegrant.Grant`/`Covers`;
  - `remotepolicy.Coordinator.InCeiling`;
  - `remoteproto.WatchCredential` ↔ treaty `remote-watch-response.v1` ↔ Go `benchworkspace.WatchCredential` ↔ `benchbridge.WatchCredentialWire` ↔ TS `BenchWatchReply`;
  - the verbs `bench.watch` and `bench.unwatch`, and the capability `bench.watch`.
- **Line budgets** are re-checked in Tasks 1, 2, 6 and 9 (`wc -l`).
