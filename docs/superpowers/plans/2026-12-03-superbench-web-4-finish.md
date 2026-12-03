# SuperBench web 4: needs a person, phone width, docs, release and the SuperPipeline link — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Benches that need a person say so in plain words with the exact fixing command, the pages work at phone width, the operator guide covers web, attach and history, SuperBench web runs on the staging host and then on the production bench host, and a SuperPipeline card links to its bench.

**Architecture:** A pure package `internal/needsperson` turns a bench record, its bench history and its latest setup run into zero or more reasons, each with a fixed message and a command checked against the CLI's own usage. `webread` fills the inventory's `needs_person`; the page shows the "Needs you" row, the alert of artboard 7 and the phone layout of artboard 10. SuperPipeline adds an optional web address to a bench stage and an "Open bench" link on the card, in its own PR after SuperBench ships.

**Tech Stack:** Go 1.26.4; Svelte page app (plan 2); Playwright in the `webui` CI job for the width checks; Astro docs site; SuperPipeline (SvelteKit web, Workers API).

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-design.md` — section 6 (needs a person), section 8 (phone width, keyboard), section 9 (SuperPipeline link), "The work, in order" steps 6–8; mockup artboards 1, 7 and 10. Depends on plans 1–3 and the bench history plan.

## Global Constraints

- Reasons (exact identifiers): `archive_refused` (the bench's open `archive_refused` history row has `at` older than 1 hour), `stuck_create` (`workspacepolicy.Stalled(b) || workspacepolicy.Unfinished(b)`), `setup_failed` (the bench's latest setup run failed and no lease is held), `over_quota` (storage `used` available and greater than `quota`).
- Every shown command is a real one, verified by a test against the CLI's usage text; reasons without a command (`over_quota`) link to the docs instead of inventing one.
- Every reason says whether anything is lost: "Nothing is lost: the last checkpoint (<short sha>) is on the forge." when the latest checkpoint is confirmed, otherwise "Work since the last confirmed checkpoint exists only on this host."
- Phone width 390 px: no horizontal page scroll; stacked rows; benches needing a person first; 44 px targets; 16 px side gutters.
- Docs never name local agents, hosts or teams; the product word is "workspace".
- Production changes only with the operator's go-ahead; the operator pushes the `v*` tag. Never deploy production by hand beyond the operator-approved upgrade steps.
- Tests on the staging host in the CI image. One commit per step that says commit; never amend. Package budget ≤ 4000 per package (tests included), ≤ 1000 per file.

## Decisions (rulings)

1. **Commands per reason:** `archive_refused` → `bench workspace reclaim <key>` (the 2026-12-02 staging case); `stuck_create` → `bench workspace reclaim <key>`; `setup_failed` → `bench workspace setup <key>` with the note that it needs the lease; `over_quota` → no command, link to the quotas page.
2. **Where reasons come from:** only `benchd` state — the bench record, `benchhistory` and `history` (run records). No probing of processes or the filesystem.
3. **One release.** Plans 1–3 land on `main` and run on staging from main builds; this plan's Task 5 prepares one release, v0.0.10, for the whole web.
4. **Production posture.** The production bench host is upgraded with `web` off first; turning it on (private address only, TLS, the production Accounts client, grants for the operator's principal) is a separate step the operator approves.
5. **SuperPipeline.** There is no bench host record in SuperPipeline today. A bench stage gains an optional `benchWebUrl` (an `https://` origin, no path), set by the board's owner; a card in or past that stage links to `<benchWebUrl>/k/<benchKey>` once SuperPipeline holds a checkpoint source for the card (which carries `benchKey`). No link before that.

## Review Focus

1. A bench that is both stuck and over quota shows both reasons, archive refusal first, and the list puts it first — `TestSeveralReasonsOrdered` (Task 1).
2. A reason shown for a bench whose refusal row was just closed by a successful archive disappears on the next poll — `TestReasonClearsAfterArchive` (Task 1).
3. The 390 px layout with a long card title and a 64-character key has no horizontal scroll — `test_phone_no_horizontal_scroll` (Task 2).
4. A `benchWebUrl` with a path, `http:`, credentials or a different scheme is refused when saving the stage — `rejects unsafe bench web URLs` (Task 6).
5. The SuperPipeline link uses the bench key from the card's own checkpoint source, never another card's — `links only to its own bench` (Task 6).

---

### Task 1: `internal/needsperson`

**Files:** Create `internal/needsperson/reasons.go`, `reasons_test.go`, `commands_test.go`; Modify `internal/webread/inventory.go` (fill `needs_person`; the bench list sorts benches with reasons first), the allowed map

**Interfaces:**
- Consumes: `model.Bench`, `benchhistory.Event`, `history.Record`, inventory storage observation.
- Produces: `type Reason struct{ ID, Message, Command, Docs string; Since time.Time; Count int64; Lost bool; Checkpoint string }`; `func Reasons(b *model.Bench, latestRefusal *benchhistory.Event, lastSetup *history.Record, used, quota uint64, usedKnown bool, now time.Time) []Reason`.

- [ ] **Step 1: Failing tests:** one per reason with its exact message, command and `Since`; `TestSeveralReasonsOrdered` (Review Focus 1); `TestReasonClearsAfterArchive` (Review Focus 2); `TestNothingLostSentence` (both sentences); `TestCommandsExistInCLI` (each `Command`'s first two words are in `cmd/bench`'s `workspace` usage list; reads the usage string from source, no build).
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./internal/needsperson/ ./internal/webread/ && go test ./internal/needsperson/ ./internal/webread/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `needsperson: reasons a bench needs a person, with real commands`.

### Task 2: Needs you and phone width in the page

**Files:** Modify `web/app/src/routes/{Benches,Bench}.svelte`, new `web/app/src/routes/NeedsPerson.svelte`, `web/app/e2e/widths.spec.ts` (Playwright, run by the `webui` CI job), `internal/webui/dist` (rebuilt)

- [ ] **Step 1: Failing tests:** Vitest `NeedsPerson renders reason, nothing-lost line and copyable command`; Playwright at 390×844 and 1440×1000 against a fake `/api`: `test_phone_no_horizontal_scroll` (Review Focus 3), `test_needs_you_first`, `test_targets_44px`.
- [ ] **Step 2–4:** run (FAIL), implement artboards 1 (Needs you row), 7 (alert, what to do, archive attempts list from `timeline` filtered to `archive_refused`) and 10, run `bash scripts/check-webui.sh` and the Playwright suite — PASS.
- [ ] **Step 5: Commit:** `web: needs-a-person alert and the phone layout`.

### Task 3: Docs

**Files:** Create `docs-site/src/content/docs/concepts/web.md` (what it shows, who can see what, sign-in, sessions, secret patterns, what it never shows), `docs-site/src/content/docs/concepts/bench-history.md`, `docs-site/src/content/docs/reference/bench-web.md` (activation keys, TLS, Accounts client, unit, relay uid); Modify `docs-site/src/content/docs/reference/bench.md` (`attach`, `web-login`), `concepts/remote-access.md` (`host` scope, web sessions, attach), `start/security-model.md`, `start/limits.md` (local runs not mirrored; history starts at the upgrade)

- [ ] **Step 1:** Write the pages from the shipped behaviour (read the code, not the plans); every command shown is copied from `--help` output on the staging host.
- [ ] **Step 2: Run** `cd docs-site && npm ci && npm run build` on the staging host (its claims check reads the Go source) — PASS.
- [ ] **Step 3: Commit:** `docs: SuperBench web, bench history and bench attach`.

### Task 4: Merge and staging drill

- [ ] **Step 1:** `python3 scripts/check-ci.py`, the privileged job, `webui` and `docs` — PASS. Whole-branch review. PR state check, push, PR with `tea --login forge`, merge on green.
- [ ] **Step 2: Staging drill** on the main build, every page of the mockups with real data: bench list, a held bench's Changes in all three compare modes, Files with a hidden `.env`, Logs, Timeline with history, Terminal live, `bench attach`, a stuck bench (refuse an archive for > 1 hour on a throwaway workspace, then reclaim it with the shown command and watch the reason clear), the no-access page for a second principal, phone width on a real phone browser, sign-out. `fleet bench doctor` all PASS. Record the results in the PR.

### Task 5: Release and production

- [ ] **Step 1:** Release prep for v0.0.10 (agent `release-prep`): changelog covers web, attach, web-login, the `host` scope, schema 34.
- [ ] **Step 2:** The operator pushes the tag (or asks for it).
- [ ] **Step 3:** With the operator's go-ahead, upgrade the production bench host exactly as v0.0.8 and v0.0.9 were, `web` off. Check: schema 34; doctor all PASS; settings unchanged; `bench-web` unit installed, not enabled.
- [ ] **Step 4:** With a second go-ahead (ruling 4): the production Accounts client (Accounts PR as plan 2 Task 6), TLS files, `web: true` on the private address, the issuer's web fields, a read grant for the operator's principal; enable `superbench-web`; sign in from the operator's browser; repeat the staging drill's read-only checks on one real bench.

### Task 6: SuperPipeline "Open bench" link

**Repo:** superpipeline, fresh worktree off `origin/main`, its own PR after Task 5 Step 3.

**Files (paths to confirm in that repo):** the bench stage config schema and validation (`apps/api/src/board/model.ts`, the stage update route `apps/api/src/routes/boards/board.ts`), the card read model (expose `benchKey` from the card's latest proposed checkpoint source, `apps/api/src/board/checkpoint-source.ts`), `apps/web/src/lib/components/card/CardFacts.svelte` (link "Open bench ↗", `rel="noopener noreferrer"`, `target="_blank"`), tests beside each; the treaty board-stage contract if the stage shape is pinned there (check `schemas/superpipeline*`; treaty first if so).

- [ ] **Step 1: Failing tests:** `rejects unsafe bench web URLs` (Review Focus 4); `links only to its own bench` (Review Focus 5); `no link before a checkpoint source exists`; `no link when the stage has no benchWebUrl`.
- [ ] **Step 2–4:** run (FAIL), implement, run that repo's CI commands (read its workflow) on the staging host — PASS.
- [ ] **Step 5:** PR state check, push, PR, merge (staging deploys on merge); set `benchWebUrl` on a staging board's bench stage and follow the link from a card to its bench page. Production follows that repo's own tag process, by the operator.
