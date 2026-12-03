# SuperBench web 1: read access in benchd — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `benchd` answers read-only observations of a bench for a signed-in web viewer, through a relay peer on its socket, checking the viewer's watch grants on every call, so a separate `bench-web` process (plan 2) can render the pages.

**Architecture:** Treaty first: the proposed `superbench.observation.v1` contract gains the operations and fields the pages need, and a new web-session contract describes sign-in on the socket. In `benchd`, new packages keep everything out of the packages at their line budget: `webproto` (codec, mirrored from treaty), `websession` (sessions in memory), `webread` (observations: metadata from state and bench history, content through the payload helper's read-only mode) and `webapi` (the `/v2/web/*` socket routes, relay uid only). `remoteaccess` builds and routes them; the service routes `/v2/web/` to the same remote adapter it already uses for `/v2/remote/`.

**Tech Stack:** Go 1.26.4, SQLite through `statestore`, the existing `bench-payload` read-only session mode, treaty (Bun, JSON Schema 2020-12).

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-design.md` — sections 1 (processes and trust), 2 (sign-in: audiences, nonce, 15-minute grants, sessions), 3 (network rules, only the activation keys here), 4 (what each page reads, limits, secret patterns), 7 (no access), 10 (audit), and "Decisions from the builder check". Depends on the bench history plan (`docs/superpowers/plans/2026-12-03-bench-history.md`): schema 33, `internal/benchhistory` (`List`, `Page`, `Event`).

## Global Constraints

- `benchd` decides every access; the relay uid has no grants of its own. Every observation re-checks the session's grants at call time with `remotegrant.Grant.Covers` (mode `read`).
- Out-of-scope and missing benches return the same `not_found` (404) reply, same body, and the same code path up to the reply (no early return on "missing" before the grant check).
- Never returned: lease tokens, ID tokens, environment, contents or names-with-contents of files matching the host's secret patterns (names appear with `hidden: true`, no bytes, no size).
- Default secret patterns: `.env`, `.env.*`, `*.pem`, `*.key`, `id_*`. Matched against every path component's base name, case-sensitive, Go `path.Match` syntax.
- Limits: diff 2 MiB per file; 2 000 files per changes list; text file 1 MiB; log tail 1 MiB; observation response ≤ 1 MiB (contract); ≤ 100 entries per page (contract).
- Web sessions: idle 30 minutes, absolute 8 hours, issuer grants usable ≤ 15 minutes from their token's verification (as watcher certificates: `remotestate.certificateEnd`), at most 64 open sessions host-wide and 8 per principal. Held in `benchd` memory only.
- One-time key-login codes (made in plan 2, redeemed here): 32 random bytes, base64url, single use, valid 60 seconds.
- State schema 34 (`benchstate.SchemaVersion`), `remoteschema.SchemaVersion = 34`.
- Package budget (architecture test, tests included): ≤ 4000 lines per package, ≤ 1000 per file. `internal/service` (3999), `internal/remoteaccess` (3960), `internal/payloadexec` (3996), `internal/payloadbootstrap` (4000), `internal/workspaceprep` (3990), `internal/bench` (4000) get no new lines beyond the one-line route in `internal/service/server_v2.go`; `internal/remoteaccess` only after Task 2 makes room.
- Every new internal import is added to the allowed map in `internal/architecture/architecture_test.go`.
- Off costs nothing: with `web` off, no `/v2/web/` route answers (404 as today), no session table, no web watch scope.
- Treaty lands before SuperBench consumes it (skill `cross-repo-change`). Shipped code and docs never name local agents, hosts or teams; the product word is "workspace".
- Tests run on the staging host in the CI image, never on the laptop. Per task: package tests and `go vet`; before the final review `python3 scripts/check-ci.py`. One commit per step that says commit; never amend.

## Decisions (rulings)

1. **Transport.** Observations travel as `POST /v2/web/observe` on the existing `benchd` socket with the observation body unchanged (closed schema) and the web session in the header `Superbench-Web-Session`. The contract's separate `/v1/observations` reader service is withdrawn in the treaty doc. Only the configured relay uid may call `/v2/web/*`; anything else gets 403 before parsing.
2. **New observation operations:** `now` (holder, held since, last write — `unknown` until plan 3 —, last checkpoint, terminal live — `false` until plan 3), `host` (disk and benches held; only with a `host` grant), `timeline` (bench history pages from `benchhistory.List`, plus saved runs and setup receipts merged by time; replaces `checkpoints`, whose coverage becomes `retained`). `diff` gains `compare`: `worktree_base`, `checkpoint_base`, `worktree_checkpoint`. `tree` entries gain `hidden` and `ignored` (a git-ignored directory is one entry, never walked). `inventory` items gain `needs_person` (an array; plan 4 fills it, empty until then) and `held_since`.
3. **Sessions contract:** `POST /v2/web/sessions` with `{"version":"superbench.web-session.v1","oidc":{"issuer","id_token","nonce"}}` or `{"…","key_login":{"code"}}` → `{session, principal, expires_at, grants_until}`; `DELETE /v2/web/sessions` (header) ends it; `POST /v2/web/config` → `{issuers:[{name, issuer, authorization_endpoint, token_endpoint, client_id}]}` (public values only).
4. **OIDC.** An issuer in the remote policy gains optional `web_client_id`, `authorization_endpoint`, `token_endpoint` (all three or none). Web tokens are verified by a new `remoteoidc.Verifier.VerifyWeb`, which requires `aud` to hold `web_client_id` (the CLI's `audience` is not accepted for the web, nor the web client id at the door) and a `nonce` claim equal to the one the relay sent. Same replay set.
5. **`host` scope.** `benchlabels.Scope` gains `Host bool`, written `host`. It covers every bench, mode `read` only, and unlocks host totals. Only an operator (`remotegrant.OperatorCreator`) may create it; coordinator grants, issuer rules and key-list entries naming it are refused.
6. **Content reads** run as the payload user in a per-web-session watch scope (`remotestate.OpenWatch` with serial 0 and the new `remote_watch_scopes.web_session` column), one scope per (session, bench), opened on the first content read and fenced when the session ends or its grant goes. Commands are fixed argv templates in `webread`; paths reach them only on stdin, NUL-terminated, never in the command string.
7. **Symlinks.** Any requested path with a symlink in any component is refused `content_unavailable`; the tree lists symlinks as `unreadable`. (Otherwise `notes -> .env` would leak a hidden file.)
8. **Audit (schema 34):** `remote_web_sessions(id, principal, method CHECK IN ('oidc','key'), source, started_at, ended_at, end_reason CHECK IN ('','signed_out','idle','expired','revoked','restart'), bytes_out)`; `remote_sessions` is rebuilt so `kind` also allows `attach` (used in plan 3); `remote_watch_scopes` gains `web_session TEXT NOT NULL DEFAULT ''`. On start, rows left open by a previous run end with `restart`.
9. **Relay uid.** `benchd --web-relay-uid N` (from `BENCHD_WEB_RELAY_UID`, plan 2 installs it). `web` on without it refuses to start.
10. **Activation keys** (plan 2 uses the address keys): `web` (bool), `web_address` (`ip:port`), `web_tls_cert`, `web_tls_key` (absolute paths). Rules: `web` requires `remote_access` and `remote_watchers` and (`remote_keys` or `remote_oidc`); `web` requires `web_address` and the address requires `web`; a non-loopback address requires both TLS paths; a loopback address may omit them; a non-private, non-loopback address requires `remote_access_public`; never a wildcard.

## Review Focus

1. A viewer whose grant is removed while a page is open gets `not_found` on the very next observation, and their web watch scope is fenced — `TestRevokedGrantEndsReadsAndFencesScope` (Task 10).
2. A path through a symlink to a hidden file (`notes -> .env`) or to a directory outside the checkout returns `content_unavailable`, never bytes — `TestSymlinkComponentRefused` (Task 9).
3. A request for a bench the viewer cannot see takes the same code path and reply as one for a key that does not exist (body byte-identical) — `TestNoAccessIndistinguishable` (Task 10).
4. A filename with newlines, quotes, `$()` or a leading `-` reaches git and the reader only as data — `TestHostilePathNamesAreData` (Task 9).
5. An ID token minted for the CLI audience, or with a missing or different nonce, opens no web session; a web token is refused at the SSH door — `TestWebAudienceAndNonce` (Task 5).

---

### Task 1: Treaty — extend the observation contract and add web sessions

**Repo:** treaty (`forge.superjackfruit.com/SuperJackfruitLabs/treaty`), a fresh worktree off `origin/main`, branch `contracts/superbench-web`.

**Files:**
- Modify: `schemas/superbench/observation-request.v1.json`, `schemas/superbench/observation-response.v1.json`, `fixtures/superbench-api/observations.json`, `fixtures/superbench-api/observation-producer-scenarios.json`, `scripts/superbench-observation-validation.ts`, `scripts/superbench-observation.test.ts`, `docs/2026-11-16-superbench-reader-observations.md`
- Modify: `schemas/superbench/remote-status-response.v1.json` and `fixtures/superbench-api/remote-watch.json` (optional `web_sessions` array: principal, method, source, started_at)
- Create: `schemas/superbench/web-session-request.v1.json`, `schemas/superbench/web-session-response.v1.json`, `schemas/superbench/web-config-response.v1.json`, `fixtures/superbench-api/web-sessions.json`, `scripts/superbench-web-sessions.test.ts`

- [ ] **Step 1: Write failing fixture cases** in `observations.json`: valid `now`, `host`, `timeline` (with `coverage: "retained"`, a folded `archive_refused` item with `count` and `last_at`, a `history_started` item), `diff` with each `compare` value, a `tree` page with `hidden: true` (no size) and `ignored: true` entries, `inventory` with `needs_person: []` and `held_since`; invalid: `hidden` entry carrying `size`, unknown `compare`, `timeline` without `key`/`bench_id`. In `web-sessions.json`: valid OIDC and key-login requests and replies, config reply; invalid: both `oidc` and `key_login`, token over 16 KiB, code not 43 base64url chars.
- [ ] **Step 2: Run** `bun test scripts/superbench-observation.test.ts scripts/superbench-web-sessions.test.ts` — FAIL.
- [ ] **Step 3:** Extend the schemas and validation (closed objects, existing limits). Doc: new operations, the `/v2/web/observe` transport with the session header and relay-only peer (ruling 1), withdraw `/v1/observations`, status stays PROPOSED until plan 2 is live.
- [ ] **Step 4: Run** `bun run check` on the staging host — PASS.
- [ ] **Step 5:** Commit per file group, check PR state (skill `pr-state`), push, open the PR with `tea --login forge` (body links the SuperBench PR and says treaty merges first), merge when CI is green. Record the merge commit for Task 6.

### Task 2: Make room in `remoteaccess`

**Files:** Move: `internal/remoteaccess/watch_e2e_linux_test.go` and other black-box `_test.go` files → `internal/remoteaccessit/`

- [ ] **Step 1:** Move whole test files that compile against the exported API (and the fixtures they need) into `internal/remoteaccessit` until `internal/remoteaccess` is ≤ 3600 lines. No test body changes beyond the package qualifier.
- [ ] **Step 2: Run** `go vet ./... && go test ./internal/remoteaccess/ ./internal/remoteaccessit/ ./internal/architecture/`; same PASS count before and after (`-v | grep -c '^--- PASS'`).
- [ ] **Step 3: Commit:** `refactor: move black-box remoteaccess tests to remoteaccessit`.

### Task 3: Schema 34

**Files:**
- Modify: `internal/remoteschema/schema.go` (`SchemaVersion = 34`, `Upgrade34`, `Upgrade` reaches 34), `internal/remoteschema/audit.go` (kind `attach`; web session rows), `internal/benchstate/records.go` (`SchemaVersion = 34`), `internal/benchstate/migration.go` (after `benchhistory.Upgrade33`, run `remoteschema.Upgrade34`)
- Test: `internal/remoteschema/web_test.go`, `internal/benchstateit/schema34_test.go`

**Interfaces:**
- Produces: `remoteschema.Upgrade34(tx *sql.Tx) error`; `type WebSession struct{ ID, Principal, Method, Source string; StartedAt, EndedAt time.Time; EndReason string; BytesOut int64 }`; `InsertWebSession(tx, WebSession) error`; `EndWebSession(tx, id, reason string, at time.Time, bytesOut int64) error`; `EndLeftoverWebSessions(tx, at time.Time) (int, error)`; `WatchScope.WebSession string`.

- [ ] **Step 1: Failing tests:** `TestUpgrade34FromEachVersion` (fixtures at 30–33 reach 34; old `remote_sessions` rows keep every column; a new `attach` row inserts; a `bogus` kind is refused); `TestWebSessionRows` (insert, end, end-reason CHECK); `TestLeftoverWebSessionsEndAsRestart`.
- [ ] **Step 2: Run** `go test ./internal/remoteschema/ ./internal/benchstateit/` — FAIL.
- [ ] **Step 3: Implement** ruling 8. The `remote_sessions` rebuild is create-copy-drop-rename inside the caller's transaction, keeping indexes.
- [ ] **Step 4: Run** `go vet ./... && go test ./internal/remoteschema/ ./internal/benchstate/ ./internal/benchstateit/ ./internal/remotestate/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `remoteschema: schema 34 — web session audit, attach kind, web watch scopes`.

### Task 4: Policy, the `host` scope and activation keys

**Files:**
- Modify: `internal/remotepolicy/issuers.go` (web fields), new `internal/remotepolicy/web.go` (`web` block), `internal/benchlabels/scope.go` (`Host`), `internal/remotestate/grants.go` (`AddGrant` refuses `host` unless the caller is an operator), `internal/remoteoidc/verifier.go` (an issuer rule naming `host` is skipped and logged once), `internal/remotegrant/grant.go` (`Covers`: host scope covers any bench, read only), `internal/activation/activation.go`, new `internal/activation/web_test.go`

**Interfaces:**
- Produces: `remotepolicy.Issuer.WebClientID, AuthorizationEndpoint, TokenEndpoint string`; `remotepolicy.Policy.Web WebPolicy`; `type WebPolicy struct{ SecretPatterns []string }` (nil means the defaults; at most 64 patterns, each ≤ 128 bytes and `path.Match`-valid); `remotepolicy.DefaultSecretPatterns = []string{".env", ".env.*", "*.pem", "*.key", "id_*"}`; `benchlabels.Scope{Host: true}.String() == "host"`; `activation.Switches.Web bool, WebAddress netip.AddrPort, WebTLSCert, WebTLSKey string`.

- [ ] **Step 1: Failing tests:** `TestIssuerWebFieldsAllOrNone`; `TestSecretPatternsDefaultAndBounds`; `TestHostScopeParseAndCovers` (covers any bench in `read`, never `write`); `TestCoordinatorCannotGrantHost`; `TestIssuerRuleHostSkipped`; `TestWebActivationRules` — one case per ruling-10 rule, each refusal message exact: `web requires remote_access`, `web requires remote_watchers`, `web requires remote_keys or remote_oidc`, `web requires web_address`, `web_address requires web`, `web_address must not be a wildcard`, `web_address off loopback requires web_tls_cert and web_tls_key`, `a public web_address requires remote_access_public`.
- [ ] **Step 2: Run** the touched packages' tests — FAIL.
- [ ] **Step 3: Implement.** `Switches.String()` and `Any()` include the new keys.
- [ ] **Step 4: Run** `go vet ./... && go test ./internal/remotepolicy/ ./internal/benchlabels/ ./internal/remotegrant/ ./internal/remotestate/ ./internal/remoteoidc/ ./internal/activation/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `remote policy: web issuer fields, secret patterns, operator-only host scope, web activation keys`.

### Task 5: Verify web ID tokens

**Files:** Modify `internal/remoteoidc/verifier.go`; Test `internal/remoteoidc/web_test.go`

**Interfaces:**
- Produces: `func (v *Verifier) VerifyWeb(ctx context.Context, p remotepolicy.Policy, token []byte, nonce string) (Identity, error)`.

- [ ] **Step 1: Failing test** `TestWebAudienceAndNonce` (Review Focus 5): web token with right `aud` and nonce → identity with the same rule grants `Verify` would give; CLI-audience token → `ClassAudience`; missing nonce, different nonce, nonce over 128 bytes → refused; the web token at `Verify` (door) → `ClassAudience`; issuer without `web_client_id` → refused; a replayed web token → refused.
- [ ] **Step 2: Run** `go test ./internal/remoteoidc/ -run TestWebAudience` — FAIL.
- [ ] **Step 3: Implement** by sharing `verify` with an expected-audience and expected-nonce argument; `checkClaims` gains the nonce check only when one is expected.
- [ ] **Step 4: Run** `go vet ./internal/remoteoidc/ && go test ./internal/remoteoidc/` — PASS.
- [ ] **Step 5: Commit:** `remoteoidc: verify web ID tokens against the web client id and a nonce`.

### Task 6: `internal/webproto` — the contract in Go

**Files:**
- Create: `internal/webproto/proto.go`, `observe.go`, `proto_test.go`, `fuzz_test.go`, `testdata/` (pinned), `scripts/sync-web-contract.py` (pattern of `scripts/sync-workspace-contract.py`, pinning the Task 1 merge commit)
- Modify: `web/contract/` via `node scripts/sync-reader-contract.mjs --source <clean treaty at the merge commit>`; `internal/architecture/architecture_test.go`

**Interfaces:**
- Produces: `ParseSessionRequest([]byte) (SessionRequest, error)`; `type SessionRequest struct{ OIDC *OIDCLogin; KeyLogin *KeyLogin }`; `type OIDCLogin struct{ Issuer, IDToken, Nonce string }`; `type KeyLogin struct{ Code string }`; `type Session struct{ Session, Principal string; ExpiresAt, GrantsUntil time.Time }`; `ParseObservation([]byte) (Observation, error)` (operations `inventory|now|host|timeline|tree|file|diff|log`); result types per operation as in the treaty schema; `Encode(any) ([]byte, error)` refusing replies over 1 MiB; `const MaxBody = 64 << 10`, `HeaderSession = "Superbench-Web-Session"`.

- [ ] **Step 1: Failing tests:** every pinned treaty fixture case parses or refuses as the fixture says (`TestTreatyVectors`); `TestEncodeRefusesOverMiB`; fuzz targets for both parsers.
- [ ] **Step 2: Run** `go test ./internal/webproto/` — FAIL.
- [ ] **Step 3: Implement**, strict decoding as `remoteproto` does (no duplicate keys, no unknown fields, UTF-8).
- [ ] **Step 4: Run** `go vet ./internal/webproto/ && go test ./internal/webproto/ ./internal/architecture/ && node --test web/*.test.mjs` — PASS.
- [ ] **Step 5: Commit:** `webproto: web session and observation codec pinned to treaty`.

### Task 7: `internal/websession` — sessions in memory

**Files:** Create `internal/websession/store.go`, `store_test.go`

**Interfaces:**
- Produces: `type Store struct` (zero value unusable; `New(now func() time.Time) *Store`); `type Session struct{ ID, Principal, Method, Source string; Grants []remotegrant.Grant; GrantsUntil, StartedAt, LastSeen time.Time }`; `(*Store).Open(s Session) (Session, error)` (makes `ID`, 32 random bytes base64url; refuses past 64 total or 8 per principal with `ErrFull`); `Get(id string) (Session, bool)` (refreshes `LastSeen`; false once idle > 30 min or age > 8 h); `Renew(id string, grants []remotegrant.Grant, until time.Time) error`; `End(id, reason string) (Session, bool)`; `Sweep() []Ended` (returns sessions ended by idle/expiry for the audit and the scope fence); `MintKeyCode(principal string, grants []remotegrant.Grant) (string, error)`, `RedeemKeyCode(code string) (principal string, grants []remotegrant.Grant, ok bool)` (single use, 60 s, at most 256 outstanding).

- [ ] **Step 1: Failing tests:** `TestIdleAndAbsoluteLimits` (fake clock: 29 min idle alive, 31 min gone; renewed every 10 min still gone at 8 h 1 s); `TestCaps`; `TestKeyCodeSingleUseAndExpiry`; `TestSessionIDsUnique` (10 000 opens).
- [ ] **Step 2–4:** run (FAIL), implement (one mutex, maps), run `go vet` + tests — PASS.
- [ ] **Step 5: Commit:** `websession: web sessions and one-time key login codes in memory`.

### Task 8: `internal/webread` — metadata observations

**Files:** Create `internal/webread/reader.go`, `inventory.go`, `timeline.go`, `reader_test.go`; Modify the allowed map

**Interfaces:**
- Consumes: `bench.Store.Snapshot`, `bench.Store.HostStatus`, `benchhistory.List`, `history.List` (runs), setup receipts reader, `remotegrant.Grant.Covers`, `remotepolicy.Policy`.
- Produces: `type Viewer struct{ Principal string; Grants []remotegrant.Grant; HostWide bool }`; `type Reader struct{ Store bench.Store; Policy func() remotepolicy.Policy; Now func() time.Time; Content ContentReader }`; `(Reader).Observe(ctx context.Context, v Viewer, o webproto.Observation) (any, error)`; errors `ErrNotFound`, `ErrInvalid`, `ErrStale`, `ErrContentUnavailable` mapping to the contract's codes.

- [ ] **Step 1: Failing tests:** `TestInventoryOnlyCoveredBenches`; `TestHostNeedsHostScope` (no host grant → `ErrNotFound`, same as an unknown key); `TestNowHeldSinceFromHistory` (`held_since` = the current lease's `leased` event; `unknown` when the lease predates history); `TestTimelineMergesHistoryRunsAndReceipts` (newest first, stable by id within equal times, `Dropped` surfaced); `TestCheckGrantPerCall` (grant removed between two calls → second `ErrNotFound`).
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./internal/webread/ && go test ./internal/webread/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `webread: inventory, now, host and timeline observations under per-call grant checks`.

### Task 9: `internal/webread` — content through the read-only payload

**Files:** Create `internal/webread/content.go`, `commands.go`, `filter.go`, `content_test.go`, `content_linux_test.go`

**Interfaces:**
- Consumes: `remotestate.Manager.OpenWatch` with `WatchScope.WebSession` (Task 3), `remotesession.Installed` launcher in exec mode, `remotessh.SessionSpec{Mode: "exec", Command: <template>}`.
- Produces: `type ContentReader interface{ Tree(...); File(...); Diff(...); Log(...) }` with the contract's request fields; `PayloadContent` implementing it; `func Hidden(name string, patterns []string) bool`.

Fixed command templates (exact; `$1` etc. never used — inputs on stdin):
- tree: `git -c core.quotePath=false ls-files -z --cached --others --exclude-standard --directory --pathspec-from-file=- --pathspec-file-nul` for listed entries, and the same with `--others --ignored` for the `ignored` rows; the type of each entry (file, directory, symlink) from `find <dir> -maxdepth 1 -printf '%y %P\0'` with the directory read from stdin. `benchd` itself cannot read the payload checkout, so every check runs in the payload command.
- file: `set -f; IFS= read -r -d '' p || exit 2; q=.; IFS=/; for c in $p; do q=$q/$c; [ -L "$q" ] && exit 3; done; [ -f "./$p" ] || exit 4; exec head -c 1048577 -- "./$p"` — exit 3 and 4 map to `content_unavailable`. Paths are validated against the contract's path rules in Go before they are sent.
- diff: `git -c core.quotePath=false diff --no-ext-diff --no-textconv --no-color -U3 <base> [<head>] --pathspec-from-file=- --pathspec-file-nul`, where `<base>`/`<head>` are 40/64-hex commits from the bench record, never user text; output cut at 2 MiB per file, 2 000 files.
- log: read from `benchd`'s own run log files (`run-<id>.log`, last 1 MiB), not through the payload.

- [ ] **Step 1: Failing tests:** `TestHiddenNeverServed` (file and diff of `.env`, `a/b/server.pem` → `hidden`, no bytes; tree shows the name with `hidden: true`); `TestIgnoredCollapsed` (`node_modules` one `ignored` entry, never walked); `TestSymlinkComponentRefused` (Review Focus 2); `TestHostilePathNamesAreData` (Review Focus 4: names with `\n`, `"`, `$(touch x)`, `-rf`; no `x` created, bytes returned verbatim); `TestDiffLimits` (2 MiB + 1 cut with `truncated: true`; 2 001 files → 2 000 and `truncated`); `TestCompareModes`; `TestLogTailOneMiB`. Linux-only tests drive the real helper as `remoteaccessit` does.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./internal/webread/ && go test ./internal/webread/` (and the linux tests in the privileged CI job) — PASS.
- [ ] **Step 5: Commit:** `webread: tree, file, diff and log reads in a read-only web scope, with secret and ignore filters`.

### Task 10: `internal/webapi` and the wiring

**Files:**
- Create: `internal/webapi/handler.go`, `sessions.go`, `observe.go`, `handler_test.go`
- Modify: `internal/service/server_v2.go:34` (`/v2/web/` joins `/v2/remote/`, same line count), `internal/remoteaccess/access.go` (build `websession.Store`, `webread.Reader`, `webapi.Handler` when `web` is on; `Route` sends `/v2/web/` to it; sweep every minute: end idle sessions, audit, fence their scopes; `remote_status` gains `web_sessions`), `internal/remoteapi/handler.go` (status reply), `internal/remoteproto/proto.go` (`Status.WebSessions`), `cmd/benchd/main.go` (`--web-relay-uid`), `internal/architecture/architecture_test.go`
- Test: `internal/remoteaccessit/web_e2e_linux_test.go`

**Interfaces:**
- Consumes: Tasks 3–9.
- Produces: `type Handler struct{ RelayUID uint32; Sessions *websession.Store; Reader webread.Reader; Verify func(ctx, p, token []byte, nonce string) (remoteoidc.Identity, error); Grants func(principal string, id *remoteoidc.Identity) ([]remotegrant.Grant, time.Time, error); Audit …; Config func() webproto.Config }`; `(Handler).Serve(w, r, uid, admit)` for `POST/DELETE /v2/web/sessions`, `POST /v2/web/observe`, `POST /v2/web/config`.

- [ ] **Step 1: Failing tests:** `TestOnlyRelayUID` (other uids 403 before reading the body); `TestWebOffIs404`; `TestSignInOIDCAndKey` (session opened, audited, grants ≤ 15 min for issuer grants, key-list grants re-read on every call); `TestNoAccessIndistinguishable` (Review Focus 3); `TestRevokedGrantEndsReadsAndFencesScope` (Review Focus 1); `TestSignOutEndsAndAudits`; `TestRestartEndsLeftovers`; `TestRemoteStatusListsWebSessions` (`bench workspace remote-status` shows open web sessions beside SSH sessions, spec section 10).
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/webapi/ ./internal/remoteaccess/ ./internal/remoteaccessit/ ./internal/service/ ./cmd/benchd/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `webapi: web sessions and observations on the benchd socket for the relay`.
- [ ] **Step 6:** `python3 scripts/check-ci.py` (and the privileged job) on the staging host — PASS. Whole-branch review. Check PR state, push, open the PR with `tea --login forge` linking the treaty PR, merge on green. Install the main build on staging with `web` still off; confirm schema 34 and `fleet bench doctor` all PASS. (Turning `web` on waits for plan 2.)
