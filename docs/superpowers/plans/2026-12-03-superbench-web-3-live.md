# SuperBench web 3: the live terminal, the Now panel and `bench attach` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** People can watch a bench's agent output live, read-only, in the Terminal tab and with `bench attach`, and the Now panel shows last write and watchers as they change.

**Architecture:** A new package `internal/termmirror` keeps, per bench, a 256 KiB ring of the output `benchd` already carries — writer SSH sessions (in `remotessh`) and supervised runs (through `output.Capture`) — plus the time of the last writer input and the roster of watchers. It copies nothing while nobody watches. `webapi` streams it to `bench-web` over the socket; `bench-web` turns it into Server-Sent Events; `remotessh` serves the same stream on a fixed subsystem, `superbench-attach`, which `bench attach` opens with stock OpenSSH.

**Tech Stack:** Go 1.26.4, OpenSSH client (`ssh -s`), xterm.js (read-only, bundled) in the page app.

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-design.md` — section 5 (the live terminal), section 4 "Now panel" (last write), section 10 (audit kind `attach`), mockup artboard 6. Depends on plans 1 and 2.

## Global Constraints

- Watchers never have an input path: the web stream is one-way SSE; the attach subsystem reads and discards client input; no PTY or signal requests are honoured on it.
- Ring: 256 KiB per bench; a new watcher first receives the ring's contents, then live bytes. A watcher whose queue holds more than 1 MiB unsent is dropped with a final `{"dropped": true}` frame (web) or the message `superbench: you fell behind; attach again` (attach). A slow watcher never slows the agent: taps never block (non-blocking enqueue).
- Nothing is copied while a bench has no watchers; the tap checks an atomic watcher count before copying.
- Exec commands appear with one header line `── <command name> ──` (the audit's recorded name, never argv); PTY output passes as-is.
- Last write is the time of the latest input byte on any writer session of the bench, kept in memory; after a `benchd` restart it is `unknown` until the next input.
- Watchers shown to everyone who can see the bench: count and principals (display names are the principals).
- At most 8 concurrent socket streams from the relay; `bench-web` fans one stream per bench out to all its viewers. Attach sessions count against the existing per-bench watcher session cap (8).
- Audit: each attach session is a `remote_sessions` row with kind `attach` (schema 34, plan 1); web streams are part of the web session's audit (bytes out).
- Package budget ≤ 4000 per package (tests included), ≤ 1000 per file: `internal/remotessh` is at 3630; `internal/output` 200; `internal/workspaceprep` (3990), `internal/bench` (4000), `internal/stageexec` stay untouched. `cmd/bench` stays ≤ 4000.
- Shipped code and docs never name local agents, hosts or teams; the product word is "workspace". Tests on the staging host in the CI image. One commit per step that says commit; never amend.

## Decisions (rulings)

1. **Run output tap without touching the packages at budget.** `internal/output` gains a package-level hook `output.Tap func(logPath string) io.Writer`, set once by `cmd/benchd` before serving (nil in tests and in the `bench` CLI). `Open` asks it once; the pump writes each chunk to the returned writer after the log file, ignoring its errors. Run IDs come from the log name `run-<id>.log` (the only shape `internal/bench/execution.go` and `internal/workspaceprep` create); the resolver maps a run ID to a bench key through the current lease's `Execution.ID`. Unknown IDs get no tap.
2. **Coverage.** Every daemon-managed run goes through `output.Open` (`internal/stageexec/runner.go:83`, `internal/workspaceprep/capture.go:37`) — Task 3 Step 1 proves it with a test that lists every `output.Open` caller. Runs started by the `bench` CLI locally on the host run in the CLI process and are not mirrored; the Terminal tab says "Runs started on the host by hand are not shown."
3. **Attach transport.** `bench attach <key>` gets a watcher certificate through the existing paths (local socket `remote-watch` when the caller is on the host; otherwise the SSH door with `--identity` or `--oidc`, exactly as `bench workspace remote-credential` does), writes the certificate and a pinned `known_hosts` to a private temporary directory, and runs `ssh -s -o UserKnownHostsFile=<tmp> -o StrictHostKeyChecking=yes -i <key> -o CertificateFile=<cert> -p <port> <user>@<host> superbench-attach`. `~.` and Ctrl-C leave. Nothing else is installed on the client.
4. **Stream contract.** `POST /v2/web/stream` with `{"version":"superbench.web-stream.v1","key","bench_id"}` and the session header returns `text/event-stream` frames: `event: now` (the `now` observation, on change, at most every 2 s), `event: out` (base64 bytes, at most 32 KiB per frame), `event: watchers` (`{count, principals}`), `event: end` (`{reason}`: `revoked`, `dropped`, `bench_gone`, `signed_out`). Added to treaty as `web-stream.v1` (Task 4 Step 1). Grants are re-checked every 10 s and on every lease change; a lapsed grant ends the stream with `revoked`.

## Review Focus

1. A watcher that stops reading (paused tab, frozen client) is dropped without the agent's session slowing — `TestSlowWatcherDroppedAgentUnaffected` (Task 1).
2. Bytes typed by an attach client, and window-change, signal or env requests on the attach channel, never reach the bench — `TestAttachIgnoresInput` (Task 2).
3. Removing the viewer's grant ends both a web stream and an attach session within ~10 s — `TestRevokeEndsStreamAndAttach` (Task 4).
4. A bench whose lease moves to a new holder keeps one ring and shows the new holder's output after a `── lease: <holder> ──` line; the old holder's late bytes are not attributed to the new one — `TestLeaseChangeMarksRing` (Task 1).
5. Output with invalid UTF-8 or terminal escape sequences reaches the terminal as bytes, and the Now panel and watcher names render as text — `TestRawBytesAndTextNames` (Task 4, page test).

---

### Task 1: `internal/termmirror`

**Files:** Create `internal/termmirror/hub.go`, `ring.go`, `hub_test.go`; Modify the allowed map

**Interfaces:**
- Produces: `type Hub struct` (`New(now func() time.Time) *Hub`); `(*Hub).Writer(benchID, source string) io.Writer` (never blocks; no-op while unwatched); `(*Hub).Header(benchID, line string)`; `(*Hub).Input(benchID string)` (records last write); `(*Hub).LastWrite(benchID string) (time.Time, bool)`; `(*Hub).Subscribe(benchID, principal string) (*Sub, error)` (`Sub.C <-chan []byte`, `Sub.Done <-chan string`, `Sub.Close()`); `(*Hub).Watchers(benchID string) (count int, principals []string)`; `(*Hub).End(benchID, reason string)` (ends every sub); constants `RingBytes = 256 << 10`, `MaxQueued = 1 << 20`.

- [ ] **Step 1: Failing tests:** `TestNewWatcherGetsRingThenLive`; `TestRingKeepsNewest256KiB`; `TestNothingCopiedWhileUnwatched` (writer called 10 000 times with no subscriber allocates nothing — `testing.AllocsPerRun` == 0); `TestSlowWatcherDroppedAgentUnaffected` (Review Focus 1: writer returns in < 1 ms per call while a subscriber never reads; subscriber ends with `dropped`); `TestLeaseChangeMarksRing` (Review Focus 4); `TestWatchersRoster`; race test `-race` over concurrent writers and subscribers.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./internal/termmirror/ && go test -race ./internal/termmirror/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `termmirror: per-bench output ring, watchers and last write`.

### Task 2: Taps and the attach subsystem in `remotessh`

**Files:** Modify `internal/remotessh/session.go` (writer sessions: tap output and stderr with `Hub.Writer`, record input with `Hub.Input`, exec header line; read sessions: subsystem `superbench-attach`), `internal/remotessh/server.go` (a `Mirror` field on the server config, nil when the web is off and no one can attach); Test `internal/remotesshit/attach_test.go`, `internal/remotessh/tap_test.go`

**Interfaces:**
- Consumes: `termmirror.Hub` (Task 1).
- Produces: subsystem name `superbench-attach` (read access only; refused on writer connections); audit kind `attach`.

- [ ] **Step 1: Failing tests:** `TestWriterOutputTapped` (shell with PTY and exec; exec gets the header line with the command name); `TestInputMarksLastWrite`; `TestAttachStreamsRingThenLive` (stock `ssh -s` in the black-box harness, as other `remotesshit` tests drive OpenSSH); `TestAttachIgnoresInput` (Review Focus 2); `TestAttachRefusedOnWriterCert`; `TestAttachAudited` (kind `attach`, bytes out counted); `TestAttachCountsAgainstWatcherCap`.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./internal/remotessh/ && go test ./internal/remotessh/ ./internal/remotesshit/ ./internal/architecture/` — PASS; `internal/remotessh` ≤ 3900 lines.
- [ ] **Step 5: Commit:** `remotessh: mirror writer output, record last write, serve superbench-attach to watchers`.

### Task 3: Supervised run output

**Files:** Modify `internal/output/capture.go` (`Tap` hook), `cmd/benchd/main.go` (set `output.Tap` and the run-ID resolver when the hub exists), `internal/remoteaccess/access.go` (owns the hub; passes it to `remotessh` and `webapi`); Test `internal/output/tap_test.go`, `internal/architecture/output_callers_test.go`

- [ ] **Step 1: Failing tests:** `TestEveryManagedRunUsesOutputOpen` (parses the module and lists every call of `output.Open`; the list must equal `internal/stageexec/runner.go` and `internal/workspaceprep/capture.go` — a new caller fails the test until it is added to the mirror review); `TestTapGetsBytesAfterLog` (log file content unchanged byte for byte; tap gets the same bytes; a failing tap changes nothing); `TestUnknownRunNoTap`.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/output/ ./internal/architecture/ ./cmd/benchd/ ./internal/remoteaccess/` — PASS.
- [ ] **Step 5: Commit:** `output: tap supervised run output into the terminal mirror`.

### Task 4: Streams to the browser

**Files:**
- Treaty (own PR first, as plan 1 Task 1): `schemas/superbench/web-stream-request.v1.json`, `fixtures/superbench-api/web-stream.json` (frames), test; doc section in the reader observations doc. SuperBench pins it with `scripts/sync-web-contract.py`.
- Modify: `internal/webproto` (stream request, frame encoder), `internal/webapi/stream.go` (new; ruling 4; cap 8 streams from the relay), `internal/webread` (`now` reads `Hub.LastWrite` and `Hub.Watchers`, `terminal_live` when a writer session or run is open), `internal/webserver/stream.go` (one socket stream per bench, fanned out to viewers; SSE to the browser with `retry: 3000`), `web/app` (Terminal tab with xterm.js `disableStdin: true`, Pause scrolling, "2 watching: …", the `bench attach <key>` and Phase 3 take-over cards from artboard 6; Now panel live; "Watch terminal" enabled), `internal/webui/dist` (rebuilt)
- Test: `internal/webapi/stream_test.go`, `internal/webserver/stream_test.go`, `internal/remoteaccessit/stream_e2e_linux_test.go`, page tests

- [ ] **Step 1: Failing tests:** `TestStreamFramesAndCaps` (frame sizes ≤ 32 KiB, `now` at most every 2 s, ninth relay stream refused 503); `TestRevokeEndsStreamAndAttach` (Review Focus 3, e2e: grant removed → web `end: revoked` and attach session closed within 12 s); `TestOneSocketStreamPerBench` (three viewers, one socket stream); `TestRawBytesAndTextNames` (Review Focus 5, page); `TestNowLastWriteAndWatchers`.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/webapi/ ./internal/webserver/ ./internal/webread/ ./internal/remoteaccessit/ && bash scripts/check-webui.sh` — PASS.
- [ ] **Step 5: Commit:** `web: live terminal and Now panel over server-sent events`.

### Task 5: `bench attach`

**Files:** Create `internal/remotecli/attach.go`, `attach_test.go`; Modify `internal/remotecli/cli.go`, `cmd/bench/main.go` (top-level route `attach` → `remotecli.Run(ctx, "attach", …)`)

- [ ] **Step 1: Failing tests:** `TestAttachBuildsPinnedSSH` (fake `ssh` on `PATH` records argv: `-s`, pinned known_hosts, `StrictHostKeyChecking=yes`, certificate file, subsystem `superbench-attach`); `TestAttachTempDirPrivateAndRemoved` (0700, removed on exit and on signal); `TestAttachUsesDoorOffHost` (`--identity` → door `read KEY`, as `remote-credential`).
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/remotecli/ ./cmd/bench/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `bench attach: watch a bench's terminal from your own machine`.

### Task 6: Prove on staging

- [ ] **Step 1:** `python3 scripts/check-ci.py` (and the privileged job, and `webui`) on the staging host — PASS. Whole-branch review. Treaty PR merged first; then PR state check, push, PR with `tea --login forge`, merge on green.
- [ ] **Step 2: Staging:** install the main build. With a throwaway workspace held by a writer session running a test loop: the Terminal tab shows live output and the header lines; `bench attach <key>` from another machine shows the same; typing in attach changes nothing; a supervised run's output appears; the Now panel's last write moves; watchers show "2 watching"; removing the grant ends both views; `bench workspace remote-status` lists the attach session with kind `attach`; `fleet bench doctor` all PASS.
