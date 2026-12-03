# SuperBench web workspace front, part 2: `bench-web` workspace mode — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One `bench-web` serves a whole workspace: it reads a workspace config, reaches each listed host's door with its relay key over pinned SSH, opens per-host web sessions for each signed-in viewer lazily, and serves merged pages across hosts.

**Architecture:** A new package `internal/webdoor` (the second new `x/crypto/ssh` user) is the SSH client: one connection per host, one channel per request, pinned host keys. A new package `internal/webfront` holds workspace mode: config, the per-viewer host-session map, the multi-host relay that `internal/webserver` calls in place of the socket `Relay` when workspace mode is on, merged inventory and host routing. `internal/webserver` gains only the seam (an interface for its relay and a host-aware router), within its budget after part 1's Task 1. The page app gains a host picker and host-qualified URLs.

**Tech Stack:** Go 1.26.4, `golang.org/x/crypto/ssh`, Svelte 5 + vibekit (`web/app`).

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-workspace-front-design.md` — sections 1, 3, 4, 5, 6 and decisions 4 and 8. Depends on part 1 (relay door on hosts) being merged.

## Global Constraints

- Same as part 1's Global Constraints where they apply, plus:
- Workspace mode is chosen by the presence of `/etc/superbench-web/workspace.json` (root-owned, mode 0640, group `superbench-web`); without it `bench-web` runs exactly as plan 2 (standalone). With it, the activation file's `web*` keys are not read and the local socket is never dialled.
- Config (strict JSON, unknown fields refused): `workspace` (`^[a-z][a-z0-9-]{0,39}$`), `public_url` (as plan 2's `web_public_url`), `listen` (`ip:port`, loopback, plain HTTP — workspace fronts run behind a tunnel or proxy, proxy mode always on), `issuer {name, issuer, client_id, authorization_endpoint, token_endpoint}`, `relay_key` (absolute path, ed25519 private key, 0600 to the front's user), `hosts` (1–64 entries `{name (^[a-z0-9-]{1,40}$, unique), door (ip:port), host_key ("SHA256:…"), issuer_name (optional, default issuer.name)}`).
- Host keys are pinned; a mismatch refuses the host (logged, host shown unreachable); never trust on first use.
- Per viewer, host session handles live only in the front's memory; the browser holds one `__Host-sb_session`; a front restart signs everyone out.
- A viewer's ID token is presented to each host at most once; opening a host later uses the token only while within its lifetime, else a quiet re-sign-in first.
- Key links are not offered in workspace mode (`/key-login` 404, no hint).
- Hosts: connect timeout 5 s, request timeout 10 s; an unreachable host costs at most one timeout per page load (reconnect backoff 5 s → 60 s).
- Never log tokens, nonces, handles or the relay private key. `x/crypto/ssh` allowed in `internal/webdoor` only (besides part 1's packages).
- Every guard revert-proofed; docs-site reference for the config file and mode; docs build passes; budgets checked first.

## Decisions (rulings)

1. **URLs:** `/h/<host>/k/<key>/…` for bench pages; `/k/<key>` searches hosts in config order and 302s to the first `/h/<host>/k/<key>` the viewer can see, else the no-access page; `/api/h/<host>/…` mirrors plan 2's `/api/…` per host; `/api/benches` merges all hosts (each row gains `host`), with an `unreachable` list of host names.
2. **Merged inventory paging:** the front pages each host's inventory fully (plan 2's 20-page cap per host) and merges in memory, ordered by host config order then the host's order; the page app shows the merged list (no cross-host cursor).
3. **Host sessions:** opened on first need per host; renewed together on quiet re-sign-in; a host's `forbidden` (session dead) reopens it once with the current token if still valid, else triggers re-sign-in.
4. **Source:** the front sends the viewer's source (proxy-mode resolved) as `Superbench-Web-Source` to every host.
5. **Packages:** `internal/webdoor` (SSH client, depends on `webproto` and `x/crypto/ssh`), `internal/webfront` (config, sessions, routing; depends on `webdoor`, `webproto`, `webserver`'s seam types). `cmd/bench-web` may import `webfront`.

## Review Focus

1. A host whose key fingerprint differs from the pinned one is never sent a request or a token (`TestPinnedHostKey`, Task 1).
2. A viewer's ID token is sent to a host at most once per sign-in, and never to a host after its lifetime (`TestTokenOncePerHost`, Task 3).
3. One unreachable host makes the bench list show it unreachable and the others normally, within one timeout (`TestUnreachableHostDegrades`, Task 4).
4. `/k/<key>` never reveals which host holds a bench the viewer cannot see: same no-access reply for missing everywhere and not-granted anywhere (`TestKeySearchNoLeak`, Task 4).
5. A forged `/h/<host>` naming a host not in the config is the no-access page, and no connection is opened (`TestUnknownHostNoAccess`, Task 4).

---

### Task 1: `internal/webdoor` — SSH client

**Files:** Create `internal/webdoor/{client.go,pool.go}` + tests; architecture allowed map.
**Interfaces:** `webdoor.Host{Name, Door string; HostKey string}`; `webdoor.New(signer ssh.Signer, hosts []Host, now func() time.Time) *Pool`; `(*Pool).Do(ctx, host string, req webproto.RelayRequest) (webproto.RelayReply, error)`; `ErrUnreachable`, `ErrHostKey`.
- [ ] Tests (fake door with `x/crypto/ssh` server): Review Focus 1; one connection reused; channel per request; reconnect backoff; 16-channel cap respected client-side; timeouts. Implement; `go vet` + tests PASS; commit `webdoor: pinned SSH client for workspace fronts`.

### Task 2: Workspace config

**Files:** `internal/webfront/config.go` + tests; `cmd/bench-web/main.go` (workspace mode if the file exists; refuse to start on a config error with the exact message); docs-site `bench-web.md` (workspace mode, config reference).
- [ ] Tests: every field rule with exact messages; file mode/owner check; relay key mode 0600; missing file → standalone. Implement; docs build; commit `bench-web: workspace config`.

### Task 3: Host sessions

**Files:** `internal/webfront/sessions.go` + tests; `internal/webserver` seam (an interface replacing direct `Relay` use for sessions/observe; ≤ 60 lines).
- [ ] Tests: Review Focus 2; lazy open per host; renew all on quiet re-sign-in; a host's forbidden → reopen once or re-sign-in; sign-out ends every host session (DELETE to each). Implement; commit `bench-web: per-host web sessions for a workspace`.

### Task 4: Routing, merged inventory, unreachable hosts

**Files:** `internal/webfront/routes.go` + tests; `internal/webserver/api.go` seam for host-qualified paths.
- [ ] Tests: Review Focus 3, 4, 5; `/api/benches` merge and ordering; host totals per host only with that host's `host` grant; `/key-login` 404 in workspace mode. Implement; commit `bench-web: workspace routes across hosts`.

### Task 5: Page app

**Files:** `web/app/src` (host picker in the masthead, host column/label on rows, `/h/<host>/k/<key>` routes, unreachable row), `internal/webui/dist` rebuilt, Vitest tests.
- [ ] Tests: host picker filters; unreachable row; hostile host names render as text; standalone mode unchanged (no picker). `bash scripts/check-webui.sh` PASS; commit `web: host picker and host-qualified bench pages`.

### Task 6: CI, review, PR

- [ ] `check-ci.py`, `check-webui.sh`, docs build on the staging host — PASS; whole-branch review; fix wave; PR state check, push, PR; the operator merges.
