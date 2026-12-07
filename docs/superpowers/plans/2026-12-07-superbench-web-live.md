# SuperBench web Live: the live terminal, a live Now panel and `bench attach` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** People watch a bench's agent output live and read-only, in the Terminal tab (standalone and workspace front alike) and with `bench attach`; the Now panel shows last write, a live terminal and who is watching.

**Architecture:** `internal/termmirror` keeps per bench a 256 KiB ring of the output `benchd` already carries (writer SSH sessions in `remotessh`, supervised runs through `output.Open`), addressed by absolute byte offsets, plus last write and watchers. `benchd` serves `POST /v2/web/stream`, a long-poll by cursor that fits the relay's one-request-one-reply protocol unchanged. `bench-web` runs one poller per bench and fans it out to viewers as Server-Sent Events. `remotessh` serves the same ring on subsystem `superbench-attach`, which `bench attach` opens with stock OpenSSH.

**Tech Stack:** Go 1.26.4, OpenSSH client (`ssh -s`), `@xterm/xterm` 5.5.0 (read-only) in the Svelte page app, treaty JSON schemas.

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-design.md` — section 5, section 4 "Now panel", section 10, and **"Amendment 2026-12-07: Live over the workspace relay"** (binding where it differs from section 5). Supersedes plan `2026-12-03-superbench-web-3-live.md`.

## Global Constraints

- Watchers never have an input path. The SSE stream is one-way; the attach subsystem reads and discards client input and honours no PTY, window-change, env or signal request.
- Ring: `RingBytes = 256 << 10` per bench, absolute offsets starting at 0 per `benchd` start. A cursor older than the ring's start returns from the ring's start with `gap: true`. A cursor beyond the end is clamped to the end.
- Taps never block the agent: non-blocking. Nothing is copied while a bench has no watchers (atomic watcher count checked before copying).
- Exec commands appear with one header line `── <command name> ──\r\n` (the audit's recorded name, never argv). PTY output passes as is. A lease change writes `── lease: <holder> ──\r\n`.
- Last write: time of the latest input byte on any writer session of the bench, in memory; `unknown` after a `benchd` restart until the next input. `terminal_live` is true while the bench has an open writer session or a mirrored supervised run.
- Watchers: web sessions that made a stream call for the bench within the last 15 s, plus open attach sessions. Shown as `{count, principals}` (principals sorted, unique) to everyone who can see the bench.
- `/v2/web/stream`: request `{"version":"superbench.web-stream.v1","key","bench_id","cursor","wait_ms"}` (`wait_ms` 0–8000); reply `{"version":"superbench.web-stream.v1","cursor","start","gap","data","live","watchers":{"count","principals"}}` with `data` base64 of at most 256 KiB raw. Holds the request until new bytes or `wait_ms`. At most 8 stream requests in flight per `benchd`; the ninth gets 503 with code `busy`. Grants are checked on every call (refusal as for observations).
- Relay: add only the path `/v2/web/stream` to the allowlists (`internal/webproto/relay.go`, `internal/webserver/relay.go`). The relay framing, `MaxBody`, `MaxReply` and 10 s timeouts do not change; `wait_ms` stays at 8000 or under so a reply arrives inside 10 s.
- `bench-web`: one poller per (host, bench) while at least one viewer is connected, `wait_ms` 8000, using a current viewer's session (switching to another viewer's if that one is refused). At most 8 pollers per host; the ninth viewer bench gets an `end` event `busy`. Each viewer gets one `wait_ms: 0` stream call with its own session at connect and every 10 s; a refusal sends that viewer `event: end` `{"reason":"revoked"}` and closes it. SSE events: `out` (base64, at most 32 KiB raw per event), `state` (`{live, gap, watchers}` on change), `end` (`{reason}`: `revoked`, `busy`, `bench_gone`, `signed_out`, `unavailable`). `retry: 3000`. A 404 from the host is `unavailable`.
- Contract first: treaty gets `schemas/superbench/web-stream-request.v1.json`, `web-stream-response.v1.json` and `fixtures/superbench-api/web-stream.json` in its own PR (operator merges), then `scripts/sync-web-contract.py` pins them here. The observation contract does not change.
- Audit: an attach session is a `remote_sessions` row of kind `attach` (already allowed; schema stays 35). Web streams are part of the web session's audit (bytes out).
- Budgets (`internal/architecture/architecture_test.go`): ≤ 4000 lines per package, ≤ 1000 per file, tests included. `internal/webserver` is at 3999, `cmd/bench` 3946, `internal/remotessh` 3753, `internal/bench` 4000, `internal/workspaceprep` 3990: the last two stay untouched. New packages are registered in the edges map.
- Shipped code and docs never name local agents, hosts or teams; the product word is "workspace". Tests run on the staging host in the CI image. One commit per step that says commit; never amend.

## Decisions (rulings)

1. **Run output tap** (unchanged from plan 3): `internal/output` gains `var Tap func(logPath string) io.Writer`, set once by `cmd/benchd` (through `remoteaccess`) before serving, nil elsewhere. `Open` asks it once; the pump writes each chunk to it after the log, ignoring its errors. Run IDs come from `run-<id>.log`; the resolver maps a run ID to a bench through the current lease's execution ID; unknown IDs get no tap.
2. **Coverage:** the only non-test `output.Open` callers are `internal/stageexec/runner.go` and `internal/workspaceprep/capture.go`; a test pins that list. Runs the `bench` CLI starts by hand on the host are not mirrored; the Terminal tab says so.
3. **Attach transport** (unchanged from plan 3): `bench attach <key>` gets a watcher certificate the way `bench workspace remote-credential` does (local socket on the host, else the door with `--identity` or `--oidc`), writes it and a pinned `known_hosts` into a private temporary directory and runs `ssh -s -o UserKnownHostsFile=<tmp> -o StrictHostKeyChecking=yes -i <key> -o CertificateFile=<cert> -p <port> <user>@<host> superbench-attach`.
4. **Making room in `webserver`** (revised 2026-12-07: sign-in is bound to `*Server` and the shared test rig, so it cannot move without a redesign): Task 1 moves only the cookie sealer (`seal.go`) into a new package `internal/webseal` (exported `Sealer`, `New`, `Seal`, `Open`, `MaxSealed`), with its own tests. No behaviour change.
5. **The SSE handler** lives in a new package `internal/webstream` (pollers, fan-out, SSE writing). `cmd/bench-web` mounts it in front of `webserver` (an outer mux for `GET /api/k/<key>/stream` and `GET /api/h/<host>/k/<key>/stream`); `webserver` adds only an exported viewer accessor the handler uses to identify the signed-in viewer and that viewer's session handle (at most 40 lines in `webserver`, tests included). It reaches hosts through the same `Relayer.Do` both modes already use.

## Review Focus

1. A watcher that stops reading (paused tab, frozen client, an attach client that never reads) is dropped without slowing the agent's session: `TestSlowWatcherDroppedAgentUnaffected` (Task 2), `TestSlowViewerDropped` (Task 7).
2. Bytes typed into `bench attach`, and window-change, signal or env requests on that channel, never reach the bench: `TestAttachIgnoresInput` (Task 3).
3. Removing a viewer's grant ends that viewer's web stream within 12 s and the attach session within 12 s, while other viewers of the bench keep streaming: `TestRevokeEndsOnlyThatViewer` (Task 7), `TestRevokeEndsAttach` (Task 3).
4. A lease that moves to a new holder keeps one ring and shows `── lease: <holder> ──`; the old holder's late bytes are not shown after it: `TestLeaseChangeMarksRing` (Task 2).
5. Output with invalid UTF-8 or escape sequences reaches xterm as bytes, and watcher names and the Now panel render as text: `TestRawBytesAndTextNames` (Task 8).

---

### Task 1: Make room in `webserver`

**Files:** Create `internal/webseal/seal.go`, `seal_test.go` (moved from `internal/webserver/seal.go`); Modify `internal/webserver/*` (call sites), `internal/architecture/architecture_test.go` (edges)

- [ ] **Step 1: Failing tests** in `internal/webseal`: `TestSealOpenRoundTrip`; `TestPurposeBound` (sealed for one purpose does not open for another); `TestTamperedRefused`; `TestOversizeRefused` (over `MaxSealed`); `TestNewKeyEachStart` (a value sealed by one `New()` does not open in another).
- [ ] **Step 2:** Move the code (exported names only where the boundary needs them), switch `webserver` to it; run `go vet ./... && go test ./internal/webseal/ ./internal/webserver/ ./internal/architecture/ ./cmd/bench-web/` — PASS; `internal/webserver` ≤ 3950 lines.
- [ ] **Step 3: Commit:** `webseal: the cookie sealer moves out of webserver (no behaviour change)`.

### Task 2: `internal/termmirror`

**Files:** Create `internal/termmirror/hub.go`, `ring.go`, `hub_test.go`; Modify `internal/architecture/architecture_test.go`

**Interfaces:**
- Produces: `New(now func() time.Time) *Hub`; `(*Hub).Writer(benchID string) io.Writer` (never blocks; no-op while unwatched); `(*Hub).Header(benchID, line string)`; `(*Hub).Lease(benchID, holder string)`; `(*Hub).Input(benchID string)`; `(*Hub).LastWrite(benchID string) (time.Time, bool)`; `(*Hub).Live(benchID string) bool` with `(*Hub).Open(benchID string) (done func())` marking a writer session or run open; `(*Hub).Read(ctx context.Context, benchID string, cursor int64, wait time.Duration, max int) (Chunk, error)` where `Chunk{Data []byte; Start, Cursor int64; Gap bool}`; `(*Hub).Touch(benchID, principal string)` (web watcher, 15 s); `(*Hub).Subscribe(benchID, principal string) (*Sub, error)` (`Sub.C <-chan []byte`, `Sub.Done <-chan string`, `Sub.Close()`, for attach); `(*Hub).Watchers(benchID string) (count int, principals []string)`; `(*Hub).End(benchID, reason string)`; constants `RingBytes = 256 << 10`, `MaxQueued = 1 << 20`, `WebWatchTTL = 15 * time.Second`.

- [ ] **Step 1: Failing tests:** `TestReadFromCursorThenWaits` (a Read at the end blocks until a write or `wait`, then returns the new bytes and cursor); `TestRingKeepsNewest256KiB` (an old cursor gets `Gap` and the ring start); `TestNewSubscriberGetsRingThenLive`; `TestNothingCopiedWhileUnwatched` (`testing.AllocsPerRun` == 0 for 10 000 writes with no watcher); `TestTouchMakesAWatcherFor15s`; `TestSlowWatcherDroppedAgentUnaffected` (Review Focus 1: each write returns in < 1 ms while a subscriber never reads; it ends `dropped` past `MaxQueued`); `TestLeaseChangeMarksRing` (Review Focus 4); `TestWatchersRoster` (sorted, unique principals across web and attach); `TestLiveWhileOpen`; a `-race` test with concurrent writers, readers and subscribers.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./internal/termmirror/ && go test -race ./internal/termmirror/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `termmirror: per-bench output ring by offset, watchers and last write`.

### Task 3: Taps and the attach subsystem in `remotessh`

**Files:** Modify `internal/remotessh/session.go` (writer sessions: wrap output and stderr through `Hub.Writer`, input through `Hub.Input`, `Hub.Open` for the session's life, exec header line; read sessions: subsystem `superbench-attach` beside `sftp`), `internal/remotessh/server.go` (`Mirror *termmirror.Hub` in `Config`, nil when unused); Test `internal/remotesshit/attach_test.go`, `internal/remotessh/tap_test.go`

**Interfaces:** Consumes Task 2. Produces subsystem `superbench-attach` (read access only; refused on writer connections), audit kind `attach`.

- [ ] **Step 1: Failing tests:** `TestWriterOutputTapped` (PTY shell and exec; exec gets the header line with the recorded command name); `TestInputMarksLastWrite`; `TestAttachStreamsRingThenLive` (stock `ssh -s` in the black-box harness); `TestAttachIgnoresInput` (Review Focus 2); `TestAttachRefusedOnWriterCert`; `TestAttachAudited` (kind `attach`, bytes out counted); `TestAttachCountsAgainstWatcherCap` (`MaxWatchSessionsPerBench`); `TestRevokeEndsAttach` (Review Focus 3).
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./internal/remotessh/ && go test ./internal/remotessh/ ./internal/remotesshit/ ./internal/architecture/` — PASS; `internal/remotessh` ≤ 3950 lines.
- [ ] **Step 5: Commit:** `remotessh: mirror writer output, record last write, serve superbench-attach to watchers`.

### Task 4: Supervised run output

**Files:** Modify `internal/output/capture.go` (`Tap`), `internal/remoteaccess/access.go` (owns the hub; hands it to `remotessh` and `webapi`; sets `output.Tap` and the run resolver), `cmd/benchd/main.go` only if wiring needs it; Test `internal/output/tap_test.go`, `internal/architecture/output_callers_test.go`

- [ ] **Step 1: Failing tests:** `TestEveryManagedRunUsesOutputOpen` (parses the module; the non-test callers of `output.Open` equal exactly `internal/stageexec/runner.go` and `internal/workspaceprep/capture.go`); `TestTapGetsBytesAfterLog` (log unchanged byte for byte; tap gets the same bytes; a failing tap changes nothing); `TestUnknownRunNoTap`; `TestRunMarksLive`.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/output/ ./internal/architecture/ ./cmd/benchd/ ./internal/remoteaccess/` — PASS.
- [ ] **Step 5: Commit:** `output: tap supervised run output into the terminal mirror`.

### Task 5: The stream contract (treaty, then pinned here)

**Files:** Treaty repo (forge, own PR, branch `feat/superbench-web-stream`): `schemas/superbench/web-stream-request.v1.json`, `schemas/superbench/web-stream-response.v1.json`, `fixtures/superbench-api/web-stream.json` (valid and invalid cases), treaty's own schema test wiring as for `web-session-*.v1.json`. Here: `scripts/sync-web-contract.py` (list and revision), `internal/webproto/testdata/` (synced).

- [ ] **Step 1:** Write the schemas exactly as Global Constraints states the request and reply (closed objects, `cursor`/`start` non-negative integers, `wait_ms` 0–8000, `data` base64 of at most 256 KiB raw, `principals` unique strings of at most 64 items). Fixtures cover: a first call (`cursor` 0), a reply with `gap`, an empty reply after a wait, and rejected shapes (extra field, `wait_ms` 8001, negative cursor).
- [ ] **Step 2:** Run treaty's checks as its CI does — PASS. Open the treaty PR; the operator merges it.
- [ ] **Step 3:** Sync here with the merged revision; run `go test ./internal/webproto/` — PASS (existing).
- [ ] **Step 4: Commit:** `webproto: pin the web-stream.v1 contract`.

### Task 6: `/v2/web/stream` in `benchd`

**Files:** Modify `internal/webproto` (stream request decode and reply encode against the pinned schemas; relay allowlist), `internal/webserver/relay.go` (allowlist only), `internal/webapi` (new `stream.go`, route, 8-in-flight cap, grants as for observe, `Hub.Touch` with the session principal, bytes-out audit), `internal/webread` (`now.last_write` and `now.terminal_live` from the hub; update `reader_test.go:340`'s expectation); Test `internal/webapi/stream_test.go`, `internal/webproto/stream_test.go`

- [ ] **Step 1: Failing tests:** `TestStreamCodecMatchesContract` (every fixture case); `TestStreamReturnsBytesAfterCursor`; `TestStreamWaitsThenReturnsEmpty` (`wait_ms` 200 → empty `data`, same cursor, about 200 ms); `TestStreamWaitCapped` (8001 refused); `TestNinthStreamBusy` (503 `busy`); `TestStreamRefusedWithoutGrant`; `TestStreamOverRelay` (through `ServeRelay`: the reply fits `MaxReply` with 256 KiB raw data); `TestStreamTouchesWatcher`; `TestNowLastWriteAndLive`.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/webproto/ ./internal/webapi/ ./internal/webread/ ./internal/webserver/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `webapi: serve the terminal mirror as a long-poll stream`.

### Task 7: Streams in `bench-web`

**Files:** Create `internal/webstream/` (`streams.go`, `poller.go`, `sse.go`, tests); Modify `internal/webserver` (the exported viewer accessor only, ≤ 40 lines), `cmd/bench-web/main.go` (construct with the mode's `Relayer`; outer mux), `internal/architecture/architecture_test.go`; Test `internal/webstream/*_test.go`, `internal/remoteaccessit/stream_e2e_linux_test.go`

**Interfaces:** Consumes the `Relayer.Do` both modes implement and the Task 6 endpoint. Produces `webstream.New(relay Relayer, now func() time.Time) *Streams` (`http.Handler`), the SSE events in Global Constraints.

- [ ] **Step 1: Failing tests:** `TestOnePollerPerBench` (three viewers, one upstream long-poll at a time); `TestEventsSplitAt32KiB`; `TestStateOnChangeOnly`; `TestViewerCheckedAtConnectAndEvery10s` (fake clock); `TestRevokeEndsOnlyThatViewer` (Review Focus 3); `TestPollerSwitchesSessionWhenRefused`; `TestNinthBenchBusy`; `TestHost404IsUnavailable`; `TestSlowViewerDropped` (Review Focus 1: a viewer whose writes block is closed; the poller and other viewers carry on); `TestSignedOutEnds`. E2E on Linux: a real `benchd` with a writer session printing a counter, `bench-web` standalone over the socket, an SSE client sees the counter within 2 s; the same through a relay connection.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/webstream/ ./internal/webserver/ ./cmd/bench-web/ ./internal/remoteaccessit/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `bench-web: one poller per bench, fanned out to viewers as server-sent events`.

### Task 8: The Terminal tab and a live Now panel

**Files:** Modify `web/app/package.json` and lockfile (`@xterm/xterm` exactly `5.5.0`), `web/app/src/routes/Bench.svelte` (Terminal tab; Now panel), new `web/app/src/lib/stream.ts`, new `web/app/src/routes/Terminal.svelte`, page tests, `internal/webui/dist` (rebuilt)

- [ ] **Step 1: Failing tests:** `TestRawBytesAndTextNames` (Review Focus 5); `TestTerminalReadOnly` (xterm created with `disableStdin: true`; keystrokes send nothing); `TestPauseScrolling` (paused keeps the view while bytes arrive; resume jumps to the end); `TestEndReasonsShown` (`revoked`: "Your access to this bench ended."; `busy`: "Too many live terminals on this host; try again shortly."; `unavailable`: "The live terminal is not available on this host yet. Saved output is under Logs."; `signed_out`: sign-in prompt); `TestWatchersLine` ("2 watching: a, b"); `TestNowPanelLive` (last write and live from `state` and the `now` poll); `TestHandRunNote` ("Runs started on the host by hand are not shown.").
- [ ] **Step 2–4:** run (FAIL), implement following mockup artboard 6 (Terminal tab, watchers line, `bench attach <key>` card), rebuild `internal/webui/dist`, run `bash scripts/check-webui.sh` — PASS.
- [ ] **Step 5: Commit:** `web: live terminal tab and Now panel`.

### Task 9: `bench attach`

**Files:** Create `internal/remotecli/attach.go`, `attach_test.go`; Modify `internal/remotecli/cli.go`, `cmd/bench/main.go` (route `attach` to `remotecli.Run(ctx, "attach", …)`; at most 10 added lines)

- [ ] **Step 1: Failing tests:** `TestAttachBuildsPinnedSSH` (fake `ssh` on `PATH` records argv: `-s`, pinned known_hosts, `StrictHostKeyChecking=yes`, certificate file, subsystem `superbench-attach`); `TestAttachTempDirPrivateAndRemoved` (0700; removed on exit and on signal); `TestAttachUsesDoorOffHost` (`--identity` → door `read KEY`, as `remote-credential`).
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/remotecli/ ./cmd/bench/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `bench attach: watch a bench's terminal from your own machine`.

### Task 10: Docs, CI and staging

- [ ] **Step 1:** Docs: the Terminal tab and `bench attach` in the docs site (watch-only, what is mirrored, hand-run note, caps, watchers shown to all); CHANGELOG entries. `python3 scripts/check-ci.py`, `scripts/check-webui.sh` and the docs build on the staging host — PASS. Whole-branch review.
- [ ] **Step 2: Staging** (branch build on the staging host, then main after merge): with a throwaway workspace held by a writer session printing a counter — the Terminal tab on the staging front shows live output and the exec header; `bench attach <key>` from another machine shows the same; typing in attach changes nothing; a supervised run's output appears; the Now panel's last write moves and shows live; two viewers show "2 watching"; removing one viewer's grant ends only that viewer; `bench workspace remote-status` lists the attach session with kind `attach`; the host self-check passes.
