# SuperBench web 2: `bench-web`, sign-in and the read-only pages — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A bench host with `web` on serves SuperBench web: browser sign-in with an OIDC issuer (Accounts for the fleet) or a one-time link from `bench web-login`, the bench list and the bench page's Changes, Files, Logs and Timeline tabs, read-only.

**Architecture:** A new static binary `bench-web` runs as its own system user, binds `web_address`, serves an embedded page app and relays every data request to `benchd`'s `/v2/web/*` socket routes (plan 1) with the viewer's web session. It holds no grants, no refresh tokens and no bench files. The page app is a small Svelte app in `web/app`, built with vibekit, committed as built files under `internal/webui/dist` so `go build ./...` needs no Node; CI rebuilds and compares.

**Tech Stack:** Go 1.26.4 (`net/http`, `crypto/tls`, `embed`), Svelte 5 + Vite on Node 22.23.4 (`.node-version`), `@superjackfruitlabs/vibekit-ui` (latest release with the Console vibe, ≥ 0.0.21), Python 3 installer.

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-design.md` — sections 1, 2 (sign-in and sessions), 3 (network), 4 (pages; plan 1 produces the data), 7 (no access), 8 (the page: vibes, URLs, keyboard, polling), and the approved mockups (artboards 1–5, 8, 9). Depends on plan 1 (`docs/superpowers/plans/2026-12-03-superbench-web-1-read-access.md`).

## Global Constraints

- `bench-web` never decides access and never reads bench files, the state database or the CA. It refuses to run as root or as the `superbench` user.
- Off costs nothing: with `web` off, `bench-web` exits 0 at start after logging `web is off`, and its unit is installed but not enabled.
- Listener rules (activation, plan 1 ruling 10): loopback may be plain HTTP; any other address only with TLS from `web_tls_cert`/`web_tls_key` (TLS 1.2 minimum); never a wildcard bind.
- Cookie `sb_session`: `HttpOnly; Secure; SameSite=Strict; Path=/`, no `Max-Age` (session cookie). On plain-HTTP loopback the `Secure` attribute is kept (browsers treat `localhost` as secure). Sign-in state cookie `sb_login` (PKCE verifier, nonce, state, return path): same attributes, `Max-Age=600`, sealed with an in-memory key (AES-GCM, new key each start).
- Every response: `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff`, `Cache-Control: no-store` on everything but hashed static assets (`public, max-age=31536000, immutable`).
- URLs: `/` bench list; `/k/<key>` → `/k/<key>/changes`; `/k/<key>/timeline`, `/files/<path>`, `/logs/<id>`, `/terminal` (plan 3 fills it); `/signin`, `/callback`, `/key-login`, `/signout`; data under `/api/*` (same-origin JSON).
- Every viewer-visible "can't see" outcome (unknown key, out of grant) renders the same no-access page with HTTP 404.
- Colours, fonts and radii come only from vibekit; Console is the default vibe; the viewer's choice is kept in `localStorage` (guarded with try/catch).
- No CDN at runtime; fonts bundled from vibekit.
- Package budget ≤ 4000 lines per package (tests included), ≤ 1000 per file; `cmd/bench` stays ≤ 4000 (it has room after the bench history plan's Task 1). New imports go in the allowed map.
- Shipped code and docs never name local agents, hosts or teams; the product word is "workspace". No secret in any test fixture.
- Tests on the staging host in the CI image, never on the laptop (no Go builds, no npm locally). One commit per step that says commit; never amend.

## Decisions (rulings)

1. **Config source.** `bench-web` reads `web_address`, `web_tls_cert`, `web_tls_key` with `activation.Load()` (the same root-owned file, mode 0644) and everything about issuers from `benchd` (`POST /v2/web/config`). Only flags: `--socket` (default `/run/superbench/benchd.sock`).
2. **Socket access.** The `superbench-web` user is a member of group `superbench` (the runtime directory is 0750 `superbench:superbench`); `benchd` accepts its uid only as the relay (`BENCHD_WEB_RELAY_UID`, written by the installer).
3. **Quiet re-sign-in.** At most every 12 minutes, on the next page navigation or API call after `grants_until - 3 min`, `bench-web` answers with a top-level redirect to the issuer with `prompt=none` and the current path as the return path. `login_required`, `consent_required` or `interaction_required` → the sign-in page, keeping the return path. No iframes (issuers forbid framing). API calls get `401 {"reauth": "/signin?return=…"}` and the page navigates.
4. **Key login.** `bench web-login [--door HOST:PORT] [--identity FILE] [--open]` asks the SSH door (new door command `web-login`) for a one-time code; the door replies with the URL `https://<web_address>/key-login#<code>` (fragment, so the code is not in server logs or `Referer`); the page posts it to `/key-login` once. The CLI prints the URL and opens it with `xdg-open`/`open` only with `--open`.
5. **Page app.** Svelte 5 + Vite in `web/app`, using vibekit-ui's DOM components and CSS bundle, the `appearance` module for the vibe picker. Built output committed in `internal/webui/dist`; `internal/webui` embeds it (`//go:embed dist`). `scripts/check-webui.sh` runs `npm ci && npm run build` in `web/app` and fails if `internal/webui/dist` changes; a CI job runs it when `web/app/`, `internal/webui/` or the workflow changes. The existing `web/*.mjs` codec and models move into `web/app/src/lib/` and keep their `node --test` tests.
6. **Polling:** bench list and timeline every 10 s while the tab is visible; nothing while hidden. (Streams are plan 3.)
7. **Accounts client.** The fleet registers one Accounts OAuth client per bench host, first-party (listed in Accounts' web client registry so no consent page and `prompt=none` works), redirect `https://<web_address>/callback`, PKCE S256, no secret. If Accounts' provider does not honour `prompt=none` for first-party clients, ruling 3 degrades to a visible sign-in every 15 minutes and the gap is reported, not worked around.

## Review Focus

1. A sign-in callback with a `state` from another browser, a replayed code, or a nonce mismatch opens no session — `TestCallbackRejectsForeignStateAndNonce` (Task 3).
2. An open-redirect attempt (`/signin?return=https://evil.example/` or `//evil.example`) returns only to a same-origin path — `TestReturnPathSameOriginOnly` (Task 3).
3. A viewer whose grant lapses mid-visit lands on the no-access page (404) on their next click, not on stale data — `TestLapsedGrantShowsNoAccess` (Task 4).
4. `bench-web` started with `web` on and a public address but no TLS files exits non-zero with the activation message, binding nothing — `TestRefusesPlainHTTPOffLoopback` (Task 2).
5. A file name with `<script>` or `"><img` in it renders as text in Files and Changes — `TestHostileNamesRenderAsText` (Task 4, page unit test).

---

### Task 1: Door command `web-login` and `bench web-login`

**Files:**
- Modify: `internal/remoteproto/proto.go` (`ParseDoorCommand` accepts `web-login`; reply type `WebLogin{URL string}`), `internal/remoteapi/door.go` (new `Handler.WebLogin func(principal string, grants []remotegrant.Grant) (url string, err error)`; nil means `web` is off and the door replies `web_off`), `internal/remoteaccess/access.go` (sets `WebLogin` to mint with the plan-1 `websession.Store.MintKeyCode` and build the URL from `web_address`), `internal/remotecli/cli.go` + new `internal/remotecli/weblogin.go`, `cmd/bench/main.go` (top-level route `web-login` → `remotecli.Run(ctx, "web-login", …)`)
- Test: `internal/remoteapi/weblogin_test.go`, `internal/remotecli/weblogin_test.go`

**Interfaces:**
- Consumes: `websession.Store.MintKeyCode(principal string, grants []remotegrant.Grant) (string, error)` (plan 1 Task 7).
- Produces: door exec command `web-login`; reply JSON `{"url": "https://ADDR/key-login#CODE"}`.

- [ ] **Step 1: Failing tests:** `TestDoorWebLoginMintsCode` (listed key with a read grant → URL with a 43-char code; key without read grants → refused; `web` off → `web_off`); `TestWebLoginCLIPrintsURL` (fake ssh on `PATH`, as the existing door tests do; `--open` calls the opener once).
- [ ] **Step 2: Run** `go test ./internal/remoteproto/ ./internal/remoteapi/ ./internal/remotecli/` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go vet ./... && go test ./internal/remoteproto/ ./internal/remoteapi/ ./internal/remotecli/ ./cmd/bench/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `bench web-login: a one-time web sign-in link from a listed key`.

### Task 2: `bench-web` server skeleton

**Files:**
- Create: `cmd/bench-web/main.go`, `internal/webserver/server.go`, `listen.go`, `headers.go`, `relay.go`, `server_test.go`
- Modify: `internal/architecture/architecture_test.go`

**Interfaces:**
- Produces: `webserver.Config{Socket string; Switches activation.Switches; Now func() time.Time}`; `webserver.New(Config) (*Server, error)` (refuses per the listener rules with the activation messages); `(*Server).Serve(ctx) error`; `relay` client: `func (r Relay) Do(ctx context.Context, method, path, session string, body []byte) (status int, reply []byte, err error)` over the Unix socket, 1 MiB reply cap, 10 s timeout for non-stream calls.

- [ ] **Step 1: Failing tests:** `TestRefusesPlainHTTPOffLoopback` (Review Focus 4); `TestRefusesRootAndServiceUser`; `TestWebOffExitsZero`; `TestSecurityHeadersOnEveryResponse` (including 404 and static); `TestRelayCarriesSessionHeaderOnly` (no cookie or browser header reaches the socket except `Superbench-Web-Session`).
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./... && go test ./internal/webserver/ ./cmd/bench-web/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `bench-web: listener, security headers and the socket relay`.

### Task 3: Sign-in

**Files:** Create `internal/webserver/signin.go`, `oidc.go`, `seal.go`, `signin_test.go`

**Interfaces:**
- Consumes: `/v2/web/config`, `POST/DELETE /v2/web/sessions` (plan 1).
- Produces: routes `/signin` (issuer choice when several; key-login hint when keys are on), `/callback`, `/key-login` (GET page reads the fragment; POST `{code}`), `/signout`; middleware `requireSession` that loads the cookie, applies ruling 3 and returns 401 JSON for `/api/*`.

- [ ] **Step 1: Failing tests** (fake issuer with `httptest`, fake `benchd` socket): `TestCodeFlowWithPKCEAndNonce` (S256 challenge, `nonce` sent to the issuer and to benchd, cookie set, `sb_login` cleared); `TestCallbackRejectsForeignStateAndNonce` (Review Focus 1); `TestReturnPathSameOriginOnly` (Review Focus 2); `TestQuietResignInAfterTwelveMinutes` (fake clock: navigation at 12 min → 302 to the issuer with `prompt=none`; `login_required` → sign-in page with return path); `TestKeyLoginOnce` (second POST of the same code → sign-in page); `TestSignOutEndsAtBenchd`.
- [ ] **Step 2–4:** run (FAIL), implement (token endpoint call with `code_verifier`, no client secret; the ID token goes to `benchd` unparsed), run `go vet` + `go test ./internal/webserver/` — PASS.
- [ ] **Step 5: Commit:** `bench-web: OIDC code flow with PKCE and nonce, quiet re-sign-in, key login`.

### Task 4: The page app

**Files:**
- Create: `web/app/` (`package.json`, `package-lock.json`, `vite.config.ts`, `src/main.ts`, `src/App.svelte`, `src/routes/{Benches,Bench,Changes,Files,Logs,Timeline,NoAccess,SignIn}.svelte`, `src/lib/api.ts`, `src/lib/keys.ts`, tests with Vitest), `internal/webui/embed.go`, `internal/webui/dist/` (built), `scripts/check-webui.sh`
- Move: `web/reader-contract.mjs`, `web/reader-model.mjs`, their tests and `web/contract/` → `web/app/src/lib/`; update `scripts/check.sh` and `scripts/sync-reader-contract.mjs` paths
- Modify: `internal/webserver/server.go` (static files from `webui.FS`, SPA fallback only for the URL shapes above, `/api/*` relays), `.forgejo/workflows/ci.yml` (job `webui`, same trigger pattern as `landing`)

**Interfaces:**
- Consumes: observation shapes from `internal/webproto` / the treaty mirror.
- Produces: `webui.FS embed.FS`; API routes `GET /api/benches`, `/api/host`, `/api/k/<key>/now`, `/changes?compare=`, `/diff?member=&path=&compare=`, `/tree?member=&path=&cursor=`, `/file?member=&path=&offset=`, `/timeline?before=`, `/logs`, `/logs/<id>` — each one observation, 404 for every not-found or forbidden reply.

Layout follows the approved mockups: artboard 1 (bench list with "Needs you" row — empty until plan 4 — and host tiles only when `host` returns), 2 (Changes default with the compare control, "Now" aside: holder, held for, last write `unknown` until plan 3, last checkpoint; buttons "Watch terminal" disabled until plan 3 and "Take over…" showing the Phase 3 note from the spec's calls), 3 (Timeline with filters Checkpoints, Handoffs, Setup, People watching off by default), 4 (Files: tree, `hidden` and `ignored` markers, read-only viewer), 5 (Logs list and tail, with "logs show what ran, not whether anything runs now"), 8 (no access, the real `bench workspace remote-grant add --principal <you> <key>` command), 9 (Daylight via the picker). Keyboard: `1`–`5` tabs, `g b` bench list, `y` copies the shown command.

- [ ] **Step 1: Failing tests** (Vitest): `TestHostileNamesRenderAsText` (Review Focus 5); `TestLapsedGrantShowsNoAccess` page side (a 404 from any `/api` call renders NoAccess); `TestHiddenAndIgnoredMarkers`; `TestKeyboardShortcuts`; `TestPollingPausesWhenHidden`. Go: `TestLapsedGrantShowsNoAccess` server side (Review Focus 3: grant removed at the fake benchd → next `/k/<key>/changes` is the 404 page); `TestNoAccessSameForMissingAndForbidden` (byte-identical bodies).
- [ ] **Step 2: Run** (`cd web/app && npm ci && npx vitest run`; `go test ./internal/webserver/`) — FAIL.
- [ ] **Step 3: Implement**; build; commit `internal/webui/dist`.
- [ ] **Step 4: Run** `bash scripts/check-webui.sh && node --test web/app/src/lib/*.test.mjs && go vet ./... && go test ./internal/webserver/ ./internal/webui/ ./internal/architecture/` — PASS.
- [ ] **Step 5: Commit:** `web: the read-only pages — bench list, changes, files, logs, timeline, no access`.

### Task 5: Packaging and installer

**Files:**
- Modify: `scripts/release.sh` (`COMMANDS` gains `bench-web`, static, verified like the others), `deploy/linux/install.py` (install `/usr/local/bin/bench-web`, `superbench-web.service`, `superbench-web.sysusers`; write `BENCHD_WEB_RELAY_UID` into `benchd.env` from the `superbench-web` account; `--upgrade` installs `bench-web` new if absent, like `bench-sftp`), `deploy/linux/superbench-start` (`--web-relay-uid "${BENCHD_WEB_RELAY_UID:-}"`), `deploy/linux/install_test.py`, `deploy/linux/upgrade_test.py`
- Create: `deploy/linux/superbench-web.service` (`User=superbench-web`, `SupplementaryGroups=superbench`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `NoNewPrivileges=yes`, `CapabilityBoundingSet=` empty unless the port is < 1024, then `CAP_NET_BIND_SERVICE` only, `ReadOnlyPaths=/etc/superbench`, `After=superbench.service`, `Requires=superbench.service`), `deploy/linux/superbench-web.sysusers` (`u superbench-web - "SuperBench web" - /usr/sbin/nologin`, `m superbench-web superbench`)

- [ ] **Step 1: Failing tests:** `test_installs_bench_web_unit_and_user`, `test_relay_uid_written`, `test_upgrade_adds_bench_web_when_absent`, `test_web_unit_not_enabled_by_install`; release script dry run lists six commands.
- [ ] **Step 2–4:** run `python3 -m unittest deploy/linux/install_test.py deploy/linux/upgrade_test.py` (FAIL), implement, run again plus `bash scripts/release.sh v0.0.0-test` in the CI image — PASS.
- [ ] **Step 5: Commit:** `deploy: bench-web binary, user, unit and relay uid`.

### Task 5b: Reachable beyond the tailnet — public hostname, own certificate, proxy mode

Operator decision (2026-12-03): browsers reach bench-web on a public hostname, not only over a tailnet. Default: bench-web serves TLS itself on the hostname with a certificate it obtains from Let's Encrypt (ACME); alternative: behind an operator's reverse proxy or tunnel. Fleet hosts use names under `hosts.superbench.dev`.

**Files:**
- Modify: `internal/activation/activation.go`, `internal/activation/web.go` (+ tests), `internal/webserver/listen.go`, `headers.go`, `signin.go`, `relay.go` (+ tests), `cmd/bench-web/main.go`, `internal/webapi/weblogin.go` (link uses the public URL), `deploy/linux/superbench-web.service` (`StateDirectory=superbench-web` for the certificate cache; port-443 capability as below), `deploy/linux/install.py` + tests, docs-site reference `bench-web.md`, `docs/pilot-installation.md`, `CHANGELOG.md`
- Allowed map: `golang.org/x/crypto/acme/autocert` (and what it needs) for `internal/webserver` only.

**Activation keys (exact):**
- `web_public_url`: `https://<hostname>` or `https://<hostname>:<port>` — lower-case DNS name, no IP literal, no path, query, fragment or userinfo. Required whenever `web` is on and `web_address` is not loopback-with-plain-HTTP-for-local-use-only; it is the origin used for the sign-in return address (`<web_public_url>/callback`), the same-origin checks and the `bench web-login` link.
- `web_acme`: bool. When true: `web_public_url` required; `web_tls_cert`/`web_tls_key` must be absent; `web_address` must be a non-loopback address with port 443 (TLS-ALPN-01); a public `web_address` still requires `remote_access_public`. When false, today's rules (TLS files off loopback) stand.
- `web_acme_email`: optional contact for the ACME account (plain address, ≤ 254 bytes).
- Proxy mode = `web_address` on loopback (plain HTTP allowed) **with** `web_public_url` set: bench-web trusts `X-Forwarded-For` (the right-most address only) and nothing else from the request, and only when the TCP peer is loopback; otherwise the header is ignored. Without `web_public_url`, loopback means local use only and no forwarded header is trusted.

**Behaviour:**
- ACME via `autocert.Manager{Prompt: autocert.AcceptTOS, HostPolicy: autocert.HostWhitelist(<hostname>), Cache: autocert.DirCache("/var/lib/superbench-web/acme"), Email: web_acme_email}`, TLS-ALPN-01 only (no port 80 listener), TLS 1.2 minimum. The cache directory is created 0700 by the unit's `StateDirectory`.
- HSTS: `Strict-Transport-Security: max-age=31536000` on every response whose public origin is https (no `includeSubDomains`, no `preload`).
- Key login on public reach: `/key-login` is served only when the viewer's source (after proxy-mode resolution) is loopback, RFC 1918, link-local or 100.64.0.0/10; from any other source it renders the sign-in page with the issuer only. `bench web-login` still works for tailnet and LAN viewers.
- Port 443 needs `CAP_NET_BIND_SERVICE`: the unit keeps an empty bounding set by default; the installer writes a drop-in granting only `CAP_NET_BIND_SERVICE` (bounding + ambient) when `web_acme` is on or `web_address`'s port is below 1024, and removes it otherwise.

- [ ] **Step 1: Failing tests:** activation rules for each key (exact messages, e.g. `web_public_url must be https://<hostname>`, `web_acme requires web_public_url`, `web_acme forbids web_tls_cert and web_tls_key`, `web_acme requires web_address on port 443`); `TestForwardedForOnlyFromLoopbackPeer` (a non-loopback peer's header is ignored; right-most value used; a forged list cannot pick an earlier entry); `TestRedirectAndOriginUsePublicURL`; `TestHSTSOnHTTPSOrigins`; `TestKeyLoginOnlyFromPrivateSources`; `TestACMEManagerConfig` (host policy refuses another name; cache path; no HTTP-01 listener); installer: drop-in written/removed with the capability rule; `bench web-login` link uses the public URL.
- [ ] **Step 2–4:** run (FAIL), implement, run `go vet ./...`, the touched packages' tests, `python3 -m unittest discover -s deploy/linux`, the docs build — PASS.
- [ ] **Step 5: Commit:** `bench-web: public hostname with its own certificate, proxy mode, HSTS`.

### Task 6: Accounts client and staging

- [ ] **Step 1:** Accounts (its own repo, its own PR, skill `cross-repo-change`): register the staging bench host's web client as first-party with redirect `<web_public_url>/callback` (a name under `hosts.superbench.dev`; its DNS record is created by the operator or with their go-ahead), PKCE only; prove `prompt=none` works for it on Accounts staging (a scripted authorize with an existing session returns a code with no consent page). If it does not, stop and report (ruling 7).
- [ ] **Step 2:** `python3 scripts/check-ci.py` and the `webui` job on the staging host — PASS. Whole-branch review. PR state check, push, PR with `tea --login forge`, merge on green.
- [ ] **Step 3: Staging.** Install the main build; on the staging host set `web: true`, `web_address`, TLS files (group `superbench-web`, mode 0640), the issuer's `web_client_id` and endpoints in the remote policy; enable `superbench-web`. Check: sign in with Accounts; the bench list shows only granted benches; a bench outside the grant is the 404 page; Changes, Files, Logs, Timeline render for a real bench; `.env` shows hidden; `bench web-login` link signs in once; at 12+ minutes a navigation re-signs in quietly; `fleet bench doctor` all PASS; `bench status` lists the web session.
