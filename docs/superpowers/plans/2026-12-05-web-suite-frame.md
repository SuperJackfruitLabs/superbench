# SuperBench web in the suite frame: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** SuperBench web's existing pages rebuilt inside vibekit's AppShell/AppNav with vibekit components, matching SuperPipeline's web app, with the appearance dialog undistorted under bench-web's real headers.

**Architecture:** The Svelte app in `web/app` keeps its routes, reads, polling and keys; only composition and styling change. `App.svelte` becomes a shell view modelled on SuperPipeline's `apps/web/src/lib/components/shell/ShellView.svelte`; each route composes vibekit page components. The Go-rendered sign-in pages get the same signed-out frame through a static stylesheet built with the app. The built app stays committed in `internal/webui/dist`.

**Tech Stack:** Svelte 5, Vite, vitest + jsdom, `@superjackfruitlabs/vibekit-ui` 0.0.21, Go (`internal/webserver`).

**Spec:** `docs/superpowers/specs/2026-12-05-web-suite-frame-design.md`; mockups: canvas https://claude.ai/artifact/FgdB4VPCbJ5aWDYJ2faYMb page "v2 · Suite frame". The canvas build's composition file (vibekit components rendered with SuperBench content) is at `/private/tmp/claude-501/-Users-rakeshgangwar-SuperJackfruit/2b428364-bb82-4480-bcda-6fb83b054d87/scratchpad/vk/src/sb/Screen.svelte`.

## Global Constraints

- vibekit-ui stays at 0.0.21; no new runtime dependency.
- Reference implementation: SuperPipeline `apps/web` on origin/main (`ShellView.svelte`, `dialogs/AppearanceDialog.svelte`, `styles/screen.css`). Where the mockup and SuperPipeline differ, SuperPipeline wins.
- Default appearance: vibekit's `DEFAULT_APPEARANCE` (Daylight); SuperBench accent cyan via `data-accent="cyan"` and `data-product="superbench"`; storage key `superbench.appearance` unchanged (a stored Console choice still loads).
- Rail: Benches only (no Hosts item). Keys unchanged (`g b`, tab digits, copy).
- Read-only: no control that writes. Every command shown is a real `bench` command (check `cmd/bench/main.go` and `internal/remotecli`); `bench web-login` for key links, `bench workspace remote-grant add …` for grants.
- `script-src 'self'` stays. Only if Task 1 proves inline styles are needed: `style-src 'self' 'unsafe-inline'`, nothing else changes.
- Behaviour unchanged: routes, API calls, poll cadence, refusals, no-access sameness; existing tests keep their assertions (selectors may move).
- Sample data only in tests/docs (no real host, agent, team or person names).
- CI: `python3 scripts/check-ci.py` and `sh scripts/check-webui.sh` (it rebuilds and diffs `internal/webui/dist`). No Go or npm on the laptop: run both on workbench with `bash /private/tmp/claude-501/-Users-rakeshgangwar-SuperJackfruit/2b428364-bb82-4480-bcda-6fb83b054d87/scratchpad/sbc-go.sh <worktree> <name> '<cmd>'` (the CI image has Go and Node 24; for the web app run `cd web/app && npm ci && npm test && npm run build`, then copy the rebuilt `internal/webui/dist` back from `workbench:/home/ops/claude-sbm3-ci/c-<name>/internal/webui/dist` with rsync before committing).
- Commit trailers: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` and `Claude-Session: https://claude.ai/code/session_017y1PupmCQTKPDxgG3u29Y5`. One commit per task.

## Review Focus

1. The appearance dialog and account menu under the production CSP header (not just in vitest): no clipped or unstyled parts.
2. A viewer whose stored appearance is Console keeps Console after the change.
3. A workspace front with one host vs several: host filter and host column appear only with several hosts.
4. Phone width (390 px): rail becomes PhoneHeader + PhoneTabBar; tables become cards; no horizontal page scroll.
5. The Go sign-in page with each message (signed out, not available, ended, too many) renders in the frame and keeps its status codes and links.

---

### Task 1: Find and fix the distortion's cause (CSP vs vibekit inline styles)

**Files:** `internal/webserver/headers.go`, `internal/webserver/headers_test.go`, `docs-site/src/content/docs/reference/bench-web.md`

- [ ] Prove the cause: grep vibekit-ui 0.0.21's dist components for inline `style=` / `style:` usage reaching the DOM as attributes (versus CSSOM `element.style`), and confirm in a browser-like check: build the current app, serve `internal/webui/dist` with the exact CSP from `headers.go`, open the appearance dialog in Playwright on workbench or locally with a static server (no Go needed: any static server adding the header), and record the console's CSP violations. Write the finding into the task report.
- [ ] If inline style attributes are blocked and needed: change `style-src` to `'self' 'unsafe-inline'` only; add a test in `headers_test.go` asserting the full CSP string (script-src still `'self'`); add one sentence to the bench-web reference on why. If not the cause, find the real cause and fix it in this task instead.
- [ ] Run `go test ./internal/webserver/` (workbench). Commit.

### Task 2: The shell — AppShell, AppNav, account menu, appearance dialog, Daylight default

**Files:** `web/app/src/App.svelte`, new `web/app/src/shell/ShellView.svelte`, new `web/app/src/shell/AppearanceDialog.svelte`, new `web/app/src/shell/mark.svg` (or inline), `web/app/src/lib/appearance.ts`, `web/app/src/app.css`, tests under `web/app/src/test/`

- [ ] Tests first: `shell.test.ts` — renders AppShell with a nav item "Benches" (and no "Hosts"); the account menu lists the principal, "Dark theme", "Appearance…", "Sign out" (sign-out stays the existing POST form to `/signout`); Appearance opens a Dialog with the AppearancePicker and a "Done" button; `loadAppearance()` with nothing stored returns vibekit's `DEFAULT_APPEARANCE`; with a stored Console appearance returns Console.
- [ ] Implement modelled on SuperPipeline's `ShellView.svelte` and `AppearanceDialog.svelte` (read them on origin/main). Mark: the translucent-fold `mark-current.svg` from sjl-marketing `brand/product-logos/translucent-v2/products/superbench/` (as the canvas did), sized like SuperPipeline's `.sh-mark`. StatusLine in the shell's status slot with the keys. Remove the hand layout from `app.css`, keeping only what later tasks still need.
- [ ] `npm test` + `npm run build` on workbench; commit with the rebuilt dist.

### Task 3: Benches page

**Files:** `web/app/src/routes/Benches.svelte`, tests (`inventory.test.ts`, `workspace.test.ts`)

- [ ] Tests: host totals render as a FigureRow; the list is a DataTable with columns bench, holder, phase, size, last write (host column only when the front has more than one host); a Segmented host filter only with several hosts; unreachable hosts still shown as before; empty state uses EmptyState with the same words.
- [ ] Implement with PageHead, FigureRow, Segmented, DataTable (phone cards), EmptyState, Notice. Build, commit.

### Task 4: Bench page and its tabs

**Files:** `web/app/src/routes/Bench.svelte`, `Changes.svelte`, `Timeline.svelte`, `Files.svelte`, `Logs.svelte`, tests (`streams.test.ts`, `timeline.test.ts`, `markers.test.ts`, `hostile.test.ts`, `noaccess.test.ts`)

- [ ] Tests keep their assertions; add: bench header shows key, holder, phase as FactList/StateLabel and the bench id with CopyId; tabs are vibekit Tabs with the same four tabs and digit keys; no "Take over" control anywhere (watch-only commands shown as code).
- [ ] Implement: PageHead + FactList + CopyId + Tabs; code panes (diff, tree, file, log) keep SuperBench CSS rebuilt only from vibekit tokens (`--vk-*`), matching the canvas. Build, commit.

### Task 5: Sign-in, sign-in error and no access in the signed-out frame

**Files:** `web/app/src/routes/SignIn.svelte`, `NoAccess.svelte`, `internal/webserver/signin.go` (template only), a stylesheet emitted into `internal/webui/dist` with a stable path, `internal/webserver/signin_test.go` (or the existing test file for pages)

- [ ] Tests (Go): every sign-in page variant still returns its status code, message and links, now with the frame markup and a `<link rel="stylesheet">` to the stable stylesheet path, which bench-web serves with the right content type under its CSP. Tests (web): NoAccess is the same page for missing and not granted, inside the shell.
- [ ] Implement the signed-out frame (rail without items, "not signed in" account) per the canvas `V2-SignIn`, `V2-SignIn-Error`, `V2-No-Access`. Key-link hint shows the real command `bench web-login`. Build, commit.

### Task 6: Phone width, docs, changelog, full CI

**Files:** `web/app/src/**` as needed, `docs-site/src/content/docs/reference/bench-web.md` (appearance default, look), `CHANGELOG.md` (Unreleased)

- [ ] Test: at a phone-width media query the shell renders PhoneHeader/PhoneTabBar (whatever vibekit's `usePhone` keys on, stubbed in jsdom).
- [ ] CHANGELOG entry under Unreleased: SuperBench web now uses the suite frame; default appearance is Daylight (a stored choice is kept); the appearance dialog no longer renders distorted (with the cause).
- [ ] Run full CI on workbench: `python3 scripts/check-ci.py` and `sh scripts/check-webui.sh` and the docs build (`cd docs-site && npm ci && npm run build`). Commit.

### Task 7: Staging look (after merge, controller)

Not for the implementer: after the PR merges, the controller builds main for staging, upgrades staging and the staging front (`staging-bench.superbench.dev`), and screenshots each page in Daylight and Console, light and dark, at desktop and phone width for the operator.
