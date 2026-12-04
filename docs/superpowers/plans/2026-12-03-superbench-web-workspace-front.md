# SuperBench web workspace front, part 1: the host side — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A bench host can serve a workspace front: a listed `relay` key opens long-lived connections on the SSH door, carrying only the `superbench-web` subsystem, which answers the same `/v2/web/*` requests the local relay socket answers, with every viewer still verified and decided by the host.

**Architecture:** Make room first (split `remoteaccess`, move black-box tests out of `remotestate`, `remotessh`, `webserver`). Then the policy gains a `relay` key kind and a list of web client ids; activation gains `web_relay`; schema 35 adds `remote_relay_connections`; a new package `internal/remoterelay` (the second allowed `x/crypto/ssh` user on the host side besides `remotessh`/`remoteca`) owns the relay connection path — admission, slots, the subsystem, the reload sweep — and calls `webapi` with a relay identity instead of a socket uid.

**Tech Stack:** Go 1.26.4, `golang.org/x/crypto/ssh` (already a dependency), SQLite through `statestore`.

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-workspace-front-design.md` — sections 2, 3, 6, 8 and "Decisions from the builder check" 1, 2, 3, 5, 6, 7. Builds on web plans 1 and 2 (merged #138, #140).

## Plan index (workspace front)

1. **This plan — the host side.** Restructure, policy, activation, schema 35, relay door, webapi relay identity. Released before part 2 needs it.
2. `2026-12-03-superbench-web-workspace-front-2-front.md` — `bench-web` workspace mode (SSH client, host sessions, merged pages).
3. `2026-12-03-superbench-web-workspace-front-3-rollout.md` — Accounts per-workspace client, infra deployment (staging, then production), docs, release.

## Global Constraints

- A relay key admits only the `superbench-web` subsystem on the door user `credential`; exec, shell, SFTP, port forwarding, agent forwarding and certificate issuance are refused for it like an unlisted key.
- Relay connections: at most `MaxRelayConns = 4` host-wide, counted within `MaxConnections = 64`; at most 2 per relay key; each connection at most `MaxRelayChannels = 16` concurrent channels. Not counted in `MaxCredentialConns`.
- A relay key needs `remote_keys` on (listed keys resolve only then); with `remote_oidc` on, an unlisted key that reaches `credential` never gets the subsystem.
- Removing a relay entry and reloading the policy closes that relay's open connections within one sweep (≤ 1 s after reload).
- The subsystem carries one request per channel: `{method, path, headers, body}` → `{status, body}`; `path` ∈ `/v2/web/sessions`, `/v2/web/observe`, `/v2/web/config`; request ≤ 64 KiB (`webproto.MaxBody`), reply ≤ 1 MiB; headers allow-listed to `Superbench-Web-Session` and `Superbench-Web-Source` (validated with `webproto.ValidHandle`/`ValidSource`); anything else is refused before the handler runs.
- `webapi` decides every viewer exactly as for the socket relay; the relay identity has no grants.
- `web_client_ids` (list, ≤ 8, each 1–256 printable ASCII) replaces the single `web_client_id`; the old field still parses (as a one-element list); both together is refused. Every id must differ from `audience`.
- Off costs nothing: with `web_relay` off, no relay key is admitted for anything, the subsystem does not exist, no relay table row is written.
- Never write ID tokens, nonces, session handles or private keys to logs, audit rows or replies.
- Package budget ≤ 4000 lines (tests included), ≤ 1000 per file; check budgets before adding code; `remoteaccess`, `remotestate`, `remotessh` and `webserver` get room in Task 1 first.
- `golang.org/x/crypto/ssh` allowed in exactly two new packages across the whole workspace-front work: `internal/remoterelay` (this plan) and `internal/webdoor` (part 2).
- Every new flag, activation key or binary has a docs-site reference row and `cd docs-site && npm ci && npm run build` passes (check-claims). Root-only tests are registered in `scripts/check-identity-ci.py`'s cgroup list. Every security guard is revert-proofed (its test fails with the guard removed). One commit per step that says commit; never amend. Tests on the staging host in the CI image.
- Shipped code and docs never name local agents, hosts or teams; the product word is "workspace".

## Decisions (rulings)

1. **Relay key entry:** `{"kind": "relay", "name": "<workspace>", "public_key": "ssh-ed25519 …"}`. `name` matches `^[a-z][a-z0-9-]{0,39}$`, unique among relay entries; no `principal`, no `grants` (refused if present); identity in logs/audit `relay:<name>`. Ed25519 keys only. Older entries keep their shape (no `kind` means a listed key).
2. **Where relay auth happens:** `remotessh`'s public-key callback on `credential` looks the key up in the policy; a relay entry yields a relay identity; the connection is handed to `remoterelay.Serve` (no `CredentialTimeout`) instead of the credential door. `remoteaccess` passes `remoterelay` in through `remotessh.Config.Relay` (an interface), so `remoterelay` does not import `remotessh` and `remotessh` does not import `remoterelay`.
3. **Sweep:** `remoterelay` keeps its connections in its own registry; `remotessh`'s sweep (and the policy reload path) calls `Relay.Sweep(policy)`, which closes connections whose key is gone.
4. **webapi relay identity:** `webapi.Handler.ServeRelay(ctx, relay string, req webproto.RelayRequest) webproto.RelayReply` — the same routing as `Route` minus the uid check, with `relay` recorded in audit. Socket `Route` unchanged.
5. **Audit (schema 35):** `remote_relay_connections(id INTEGER PRIMARY KEY, relay TEXT NOT NULL, fingerprint TEXT NOT NULL, source TEXT NOT NULL, started_at TEXT NOT NULL, ended_at TEXT NOT NULL DEFAULT '', end_reason TEXT NOT NULL DEFAULT '' CHECK(end_reason IN ('','closed','revoked','restart','limit')), channels INTEGER NOT NULL DEFAULT 0)`; pruned like `remote_sessions` (1000 ended rows). Open rows end `restart` at start.
6. **Restructure (Task 1):** move `remoteaccess`'s host/mountinfo/listen production files into a new package `internal/remotehost` (behaviour unchanged); move black-box tests of `remotestate`, `remotessh` and `webserver` to `remotestateit`, `remotesshit` (exists), `webserverit` until each has ≥ 300 lines of room.

## Review Focus

1. A relay key asking for exec, shell, SFTP or a different subsystem gets nothing, and no listed-key behaviour (`TestRelayKeyOnlyGetsTheSubsystem`, Task 5).
2. A relay entry removed and the policy reloaded closes the relay's open connection within a second, mid-request included (`TestReloadClosesRelay`, Task 5).
3. A request on the subsystem with a header outside the allow-list, a path outside the three, or a body over 64 KiB never reaches `webapi` (`TestSubsystemRefusesBeforeHandler`, Task 6).
4. A fifth relay connection, a third from one key, and a seventeenth channel are refused while the existing ones keep working, and no credential-door slot is consumed (`TestRelayLimits`, Task 5).
5. An unlisted key with `remote_oidc` on reaching `credential` cannot open the subsystem (`TestUnlistedKeyNoSubsystem`, Task 5).

---

### Task 1: Make room

**Files:** Move `internal/remoteaccess/{host.go,host_linux.go,host_other.go,mountinfo.go,listen.go,listen_linux.go,listen_other.go}` and their tests → `internal/remotehost/`; move black-box tests of `internal/remotestate`, `internal/remotessh`, `internal/webserver` → `internal/remotestateit`, `internal/remotesshit`, `internal/webserverit`; modify `internal/architecture/architecture_test.go`.

- [ ] **Step 1:** Record test PASS counts for the four packages (`go test -v … | grep -c '^--- PASS'`).
- [ ] **Step 2:** Move as above; exported names only where a moved file needs them; no behaviour change. Dot-imports in moved tests are accepted (repo precedent).
- [ ] **Step 3: Run** `go vet ./... && go test ./internal/remoteaccess/ ./internal/remotehost/ ./internal/remotestate/ ./internal/remotestateit/ ./internal/remotessh/ ./internal/remotesshit/ ./internal/webserver/ ./internal/webserverit/ ./internal/architecture/`; PASS counts equal; each of the four source packages has ≥ 300 lines of room (report numbers).
- [ ] **Step 4: Commit:** `refactor: make room for the relay door (remotehost; black-box tests out)`.

### Task 2: Policy — relay keys and web client ids

**Files:** `internal/remotepolicy/keys.go`, `issuers.go`, new `relay.go` + tests; `internal/remoteoidc/verifier.go` (`VerifyWeb` accepts any id in the list; the both-audiences refusal checks every id).

**Interfaces:** Produces `remotepolicy.Relay{Name, PublicKey, Fingerprint string}`, `Policy.Relays []Relay`, `Policy.RelayByFingerprint(fp string) (Relay, bool)`, `Issuer.WebClientIDs []string`.

- [ ] **Step 1: Failing tests:** `TestRelayEntryParses`; `TestRelayEntryRefusesPrincipalOrGrants`; `TestRelayNameUnique`; `TestRelayKeyEd25519Only`; `TestWebClientIDsListAndOldField` (old field → one-element list; both → refused; > 8 → refused; any equal to audience → refused); `TestVerifyWebAnyListedClient` (token for either id passes; for neither → ClassAudience; one naming the audience too → refused).
- [ ] **Step 2–4:** run (FAIL), implement (strict parsing as today, unknown fields refused), run `go vet` + package tests — PASS.
- [ ] **Step 5: Commit:** `remote policy: relay keys and a list of web client ids`.

### Task 3: Activation `web_relay`

**Files:** `internal/activation/activation.go`, `web.go` + tests; `cmd/benchd/main.go` (build the handler when `web` or `web_relay`); docs-site reference `benchd.md`/activation page.

- [ ] **Step 1: Failing tests:** `TestWebRelayRules` with exact messages: `web_relay requires remote_access`, `web_relay requires remote_watchers`, `web_relay requires remote_keys`, `web_relay requires remote_oidc`; `web` and `web_relay` together valid; `String()`/`Any()` include `web_relay`.
- [ ] **Step 2–4:** run, implement, run `go vet ./...`, the activation and cmd/benchd tests, the docs build — PASS.
- [ ] **Step 5: Commit:** `activation: web_relay serves workspace fronts`.

### Task 4: Schema 35

**Files:** `internal/remoteschema/schema.go` (`SchemaVersion = 35`, `Upgrade35`), new `relay.go` (`InsertRelayConn`, `EndRelayConn`, `EndLeftoverRelayConns`), `internal/benchstate/records.go` (`SchemaVersion = 35`), `internal/benchstate/migration.go` (`finish` runs `Upgrade35` after `Upgrade34`), tests in `internal/remoteschema` and `internal/benchstateit` (fixtures 30–34 reach 35; 35→34 downgrade SQL `DROP TABLE remote_relay_connections; PRAGMA user_version=34;` tested), `docs/pilot-installation.md` (From v0.0.10 / rollback across 35 — version names as release prep sets them), `CHANGELOG.md`.

- [ ] **Step 1–4:** failing tests (`TestUpgrade35FromEachVersion`, `TestRelayRowsAndPrune`, `TestLeftoverRelayConnsEndAsRestart`, `TestDowngradeFrom35`), implement, run — PASS.
- [ ] **Step 5: Commit:** `remoteschema: schema 35 — relay connection audit`.

### Task 5: The relay door (`internal/remoterelay`)

**Files:** Create `internal/remoterelay/{relay.go,registry.go,channel.go}` + tests; modify `internal/remotessh/server.go` (public-key callback: relay identity → hand off; `Config.Relay` interface; sweep calls `Relay.Sweep`), `internal/remoteaccess/access.go` (≤ 10 lines: build `remoterelay` when `web_relay`), architecture allowed map (`remoterelay` may import `x/crypto/ssh`, `remotepolicy`, `remoteschema`, `remotelimit`, `webproto`).

**Interfaces:** Produces `remoterelay.Server{Policy func() remotepolicy.Policy; Handler RelayHandler; Audit …; Now func() time.Time}`; `RelayHandler interface{ ServeRelay(ctx context.Context, relay string, req webproto.RelayRequest) webproto.RelayReply }`; `(*Server).Serve(ctx, *ssh.ServerConn, <-chan ssh.NewChannel, relay remotepolicy.Relay, src netip.Addr)`; `(*Server).Sweep(remotepolicy.Policy)`.

- [ ] **Step 1: Failing tests:** Review Focus 1, 2, 4, 5; `TestRelayConnAudited` (row per connection, channels counted, end reason); `TestWebRelayOffNoRelay` (relay key with `web_relay` off → refused like unlisted).
- [ ] **Step 2–4:** run, implement, run `go vet ./...` + `go test ./internal/remoterelay/ ./internal/remotessh/ ./internal/remotesshit/ ./internal/remoteaccess/ ./internal/architecture/` — PASS; revert-proof each guard.
- [ ] **Step 5: Commit:** `remoterelay: long-lived relay connections carrying only superbench-web`.

### Task 6: The subsystem and `webapi.ServeRelay`

**Files:** `internal/webproto` (new `RelayRequest`, `RelayReply`, `ParseRelayRequest`, `EncodeRelayReply`, limits), `internal/webapi/handler.go` (`ServeRelay`, relay recorded in audit), `internal/remoterelay/channel.go`, tests; Linux e2e in `internal/remoteaccessit` (`TestRelayServesObservations`: a relay key reaches a bench a viewer can see; grants and not-found identical to the socket).

- [ ] **Step 1–4:** failing tests (Review Focus 3; `TestServeRelayMatchesSocket` — identical replies for the same requests via socket and relay), implement, run — PASS.
- [ ] **Step 5: Commit:** `webapi: serve workspace fronts over the relay subsystem`.

### Task 7: Docs, CI, PR, staging (relay off)

- [ ] **Step 1:** docs-site (`benchd` and remote policy reference: relay keys, `web_client_ids`, `web_relay`), `docs/pilot-installation.md` (adding a host to a workspace front; rollout order: upgrade hosts before adding a relay entry — older benchd refuses the policy), CHANGELOG Unreleased. Docs build — PASS.
- [ ] **Step 2:** `python3 scripts/check-ci.py`, `bash scripts/check-webui.sh`, docs build on the staging host; the privileged suite as root (`sudo env PATH=… python3 scripts/check-ci.py --privileged-only`) with any new root test registered in `scripts/check-identity-ci.py` — PASS. Whole-branch review; fix wave.
- [ ] **Step 3:** PR state check, push, forge PR; the operator merges.
- [ ] **Step 4:** Install the main build on staging (stop, backup, install, `bench migrate` to 35, start); `web_relay` off; `fleet bench doctor` all PASS.
