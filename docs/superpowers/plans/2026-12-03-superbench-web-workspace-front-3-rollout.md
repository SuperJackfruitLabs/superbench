# SuperBench web workspace front, part 3: Accounts, infra and rollout — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A staging workspace front is live behind the staging tunnel, signing people in with Accounts staging and showing the staging bench host's benches; production follows on the operator's go-ahead.

**Architecture:** Accounts gains one first-party web client per workspace front (replacing the per-host client of Accounts #65). An estate provisioning script places `bench-web` in workspace mode on the control-plane host as a rootless container under its own user, listening on loopback, published through the plane's existing outbound tunnel, with a relay key generated on the host. Each bench host lists the relay key and the workspace client id, with `web_relay` on.

**Tech Stack:** Accounts (TypeScript, Bun, Postgres), estate provisioning scripts (bash), cloudflared, the container runtime the estate already uses for staging/production services.

**Spec:** `docs/superpowers/specs/2026-12-03-superbench-web-workspace-front-design.md` — sections 6, 7 and the work order 3–5. Depends on parts 1 and 2 merged and released.

## Global Constraints

- Accounts client id `superbench-web-<workspace>`; display name "SuperBench"; first-party (no consent, `prompt=none` honoured); PKCE S256, public, no secret; redirect exactly `<public_url>/callback`; resources = the audiences of the workspace's hosts; the ID token's `aud` is the client id only (tested).
- Config: env `SUPERBENCH_WEB_FRONTS="<workspace>=<public_url>[|<host name>…],…"` where host names are entries of `SUPERBENCH_HOSTS`; ignored with `PRODUCT_REGISTRY_FILE` (staging lists the client in `deploy/staging/products.json`). Seeding recognises `superbench-web-*` and disables a front no longer configured. The per-host `SUPERBENCH_WEB_HOSTS` from #65 is dropped.
- The front container: own unprivileged user, rootless, read-only root filesystem, no access to other services' volumes, sockets or networks; listens on `127.0.0.1`; outbound to Accounts and the tailnet only; the relay private key generated on the host, 0600, never printed or copied.
- Secrets never printed; scripts idempotent; nothing runs on production without the operator's go-ahead.
- Every operator-owned step is marked **[operator]**: merges of Accounts and estate PRs, production tags, production host changes, new tunnel hostnames/DNS routes.

## Decisions (rulings)

1. **Accounts:** rework branch `feat/superbench-web-clients` (PR #65): replace `SUPERBENCH_WEB_HOSTS` with `SUPERBENCH_WEB_FRONTS`; staging file lists `superbench-web-staging` with redirect `https://<staging front name>/callback`; PR title/body updated.
2. **Staging front placement:** the staging control plane (the staging host runs the staging edge tunnel); the staging bench host is the same machine — the relay still goes over its tailnet door address, so the path is exercised.
3. **Public names:** staging front `bench.staging.<plane domain>`-style name chosen by the operator; production `bench.<plane domain>`. Tunnel ingress rule + DNS route added through the edge scripts (`provision/300-staging-edge.sh` pattern).
4. **Estate scripts:** `provision/320-staging-bench-web.sh` and `provision/321-prod-bench-web.sh`, idempotent, refuse on the wrong host (`hostname` check, as 311 does).

## Review Focus

1. The Accounts ID token for `superbench-web-<workspace>` carries `aud` = the client id only, never a host audience (`it("id token aud is the client id only")`, Task 1).
2. The front container cannot read another service's files or connect to another service's socket (scripted check in Task 2: attempts fail).
3. The relay key never leaves the host and is never printed (script review + `grep` of the run log, Task 2).
4. Removing the relay entry on the bench host cuts the front off within a second (staging check, Task 3).
5. A viewer without grants on the staging host sees an empty list, not an error (staging check, Task 3).

---

### Task 1: Accounts — per-workspace client

**Repo:** accounts (GitHub), worktree for branch `feat/superbench-web-clients`.
- [ ] Rework as ruling 1; tests: parsing (unknown host name, duplicates, bad URL), registry output, seeding/disabling, no consent, `prompt=none`, Review Focus 1; docs and CHANGELOG. Run the repo's CI steps (Bun 1.2.8, Postgres) on the staging host. Push, update PR #65. **[operator]** merge; staging deploys on merge.

### Task 2: Estate — the staging front

**Repo:** estate. Create `provision/320-staging-bench-web.sh`.
- [ ] The script: user `superbench-web`, relay key (generated once), `/etc/superbench-web/workspace.json` (staging host entry with its pinned host key and door address), container (rootless, read-only root, loopback port), ingress rule on the staging tunnel + **[operator]** DNS route for the staging front name. Review Focus 2 and 3 checks in the script's verify mode. PR; **[operator]** merge; run on the staging host.

### Task 3: Staging — wire the host and check

- [ ] On the staging bench host: upgrade to a main build with parts 1–2 (stop, backup, install, `bench migrate`, start); remote policy gains the relay entry and `web_client_ids` with `superbench-web-staging`; activation `web_relay: true`; reload. Check: sign in at the staging front with Accounts staging; list shows only granted benches with the host named; a bench outside grants is no-access; Changes/Files/Logs/Timeline render; `.env` hidden; quiet re-sign-in at 12+ minutes; Review Focus 4 and 5; host shown unreachable when its door is stopped; `fleet bench doctor` all PASS; `bench workspace remote-status` lists the relay connection and web sessions.

### Task 4: Docs and release

- [ ] docs-site: workspace mode guide (front setup, adding a host, rollout order, security notes: tunnel, no inbound port, relay key, what the front can and cannot do); pilot installation for hosts (relay entry, `web_relay`); CHANGELOG. Release prep for the next SuperBench version; **[operator]** tag.

### Task 5: Production

- [ ] **[operator]** go-ahead for: production Accounts env `SUPERBENCH_WEB_FRONTS`; `provision/321-prod-bench-web.sh` on the control plane; the production DNS route; the production bench host's upgrade to the release (stop, backup, install, `bench migrate`, start) and its relay entry + `web_relay`. Then the Task 3 checks on production.
