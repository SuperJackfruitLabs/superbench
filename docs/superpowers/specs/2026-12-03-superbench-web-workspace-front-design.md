# SuperBench web: one front for a workspace's hosts — design

Date: 2026-12-03. Status: draft for operator review.

Builds on `2026-12-03-superbench-web-design.md` (SuperBench web, approved), plans web 1 (read access in
benchd, merged #138) and web 2 (`bench-web`, sign-in, pages, reach; merged #140).

## Intent

Plan 2 gives every bench host its own `bench-web`, its own public name, certificate, Accounts client
and open port. The operator found that severely limiting: each new host means another DNS record,
another certificate, another Accounts registration, and another host facing the internet.

Workspace mode fixes that. One `bench-web` serves a whole workspace: one public name, one
certificate, one Accounts web client. It shows the benches of every host in the workspace, and no
bench host faces the internet. Per-host `bench-web` (plan 2) stays as the standalone mode for a
single host.

## Decided (operator, 2026-12-03)

- **Shape B:** one `bench-web` per workspace, many hosts behind it.
- **Where it runs:** on the control-plane server (infra), in its own unprivileged user and rootless
  container, outbound only (to Accounts and to the bench hosts over the tailnet), published through
  the existing outbound tunnel (no inbound port).
- **The link (1):** `bench-web` reaches each host through that host's existing SSH door, with a listed
  key of a new `relay` kind, on the tailnet listener. No new listener on any host.
- **The viewer (a):** each host verifies the viewer's own Accounts ID token, exactly as plan 1 does,
  and keeps its own web session, grants and audit. `bench-web` carries requests; it never asserts who
  a viewer is.
- The staging rollout of per-host `bench-web` is held; Accounts #65 (one client per host) is
  replaced by one client per workspace front.

## Goals

1. A workspace front shows, behind one sign-in, every bench the viewer may see on every host it
   lists, with the host named on each row; the bench page works as in plan 2 for a bench on any host.
2. A host trusts the front only to carry requests: a front that is compromised can act only as
   viewers who sign in while it is compromised, only within each host's own grants for them, and
   never write.
3. Adding a host to a workspace is two entries (the host's door in the front's config, the front's
   relay key in the host's key list) and one issuer setting on the host — no DNS, certificate,
   Accounts or firewall change.
4. A host that is down or unreachable degrades to "host unreachable" for its benches; the others
   keep working.
5. Off costs nothing on hosts that do not list a relay key.

## Non-goals

- Live terminal and `bench attach` (plan 3); workspace mode carries plan 3's streams later over the
  same link.
- Key-link sign-in (`bench web-login`) in workspace mode: key links stay per host (plan 2,
  standalone). Workspace mode signs in with the workspace issuer only.
- Discovering hosts automatically; the front's host list is configuration.
- Hosting fronts for other people.

## Anti-goals

- A front that can see or do more than the viewers using it could on their own.
- A host trusting the front's word about a viewer's identity, grants or source beyond rate-limiting
  and audit labels.
- A new network listener on bench hosts, or a bench host reachable from the internet.
- A front credential that works on a host whose operator did not list it, or keeps working after it
  is removed from the key list.

## Constraints

- Everything in the web design's constraints and anti-goals still holds (benchd decides every
  access; read-only; secrets never served; same not-found reply for missing and out-of-grant).
- The SSH door (remote access M1–M6): certificate and listed-key authentication, the
  `credential` door user, per-source failure limits, session caps, audit in `remote_sessions`.
- `remoteaccess` is at its 4000-line budget; new door code goes in new packages.
- Works standalone: a single operator can run a front for their own hosts on any machine.

## Design

### 1. Pieces

```
browser ──https──► tunnel ──► bench-web (workspace mode, infra, loopback)
                                   │ ssh (relay key), tailnet
                 ┌─────────────────┼──────────────────┐
                 ▼                 ▼                  ▼
          host A door        host B door        host C door
          benchd /v2/web     benchd /v2/web     benchd /v2/web
```

### 2. The relay key on a host

- The remote policy key list gains an entry kind `relay`: `{kind: "relay", name: <workspace>,
  public_key: <ssh ed25519>}`. A relay key has no grants and no principal of its own; its identity in
  logs and audit is `relay:<workspace>`.
- The door accepts a relay key only for the fixed subsystem `superbench-web` on the `credential` door
  user (no exec, no shell, no SFTP, no port forwarding, no certificate issuance). Anything else from
  a relay key is refused like an unlisted key.
- Removing the entry and reloading the policy closes the relay's open connections at once: relay
  connections are tracked in the door's registry and a reload sweep closes any whose key is no
  longer listed (credential-door connections today are not swept; relay connections must be).

### 3. The subsystem

- One SSH connection per host, kept open by the front; one channel per request. On a channel the
  front sends one request — `{method, path, headers: {Superbench-Web-Session, Superbench-Web-Source},
  body}` with `path` one of `/v2/web/sessions`, `/v2/web/observe`, `/v2/web/config` — and benchd
  answers `{status, body}` exactly as the local relay socket route does, then closes the channel.
  Same 64 KiB request and 1 MiB reply limits as the socket.
- benchd serves the subsystem by calling the same `webapi` handler as the socket relay, with the
  relay identity in place of the relay uid. The per-host web routes, sessions, grants, rate limits
  and audit are unchanged.
- Per-relay limits: at most 16 concurrent channels per relay connection, 2 connections per relay key.

### 4. Viewers

- Sign-in happens at the front with the workspace issuer (Accounts), PKCE and nonce as in plan 2.
- The front opens a web session on a host lazily — the first time the viewer needs that host — by
  passing the viewer's ID token and nonce to that host's `/v2/web/sessions`. Each host verifies the
  token itself (`VerifyWeb`: `aud` must hold the workspace web client id that host's issuer lists as
  `web_client_id`) and applies its own grants. A host where the viewer has no grants answers as today
  (empty inventory, not-found pages).
- The front keeps, per viewer, a map host → host session handle (in memory, never in a cookie). The
  browser holds one `__Host-sb_session` for the front.
- Quiet re-sign-in (plan 2) renews every open host session with the new token.
- Each host's replay set sees each ID token once; the front presents a token to each host at most
  once (new hosts opened later in the same sign-in use the token only while it is within its
  lifetime; otherwise the front triggers a quiet re-sign-in first).

### 5. Pages and URLs

- `/` lists benches of all hosts the front lists, merged, each row naming its host; a host that is
  unreachable shows one "unreachable" row for that host.
- Bench URLs carry the host: `/h/<host>/k/<key>/…`. `/k/<key>` (plan 2's form, used by card links)
  searches the hosts in order and redirects to the first match the viewer can see, else the
  no-access page.
- The host picker in the masthead (from the mockups) filters the list by host.
- Host totals appear per host for viewers with that host's `host` grant.

### 6. Configuration

- Front (workspace mode): `/etc/superbench-web/workspace.json`, root-owned, readable by the front's
  user:

  ```json
  {"workspace": "acme", "public_url": "https://bench.example.org",
   "issuer": {"name": "accounts", "issuer": "https://…", "client_id": "superbench-web-acme",
              "authorization_endpoint": "…", "token_endpoint": "…"},
   "relay_key": "/var/lib/superbench-web/relay_ed25519",
   "hosts": [{"name": "b1", "door": "100.64.0.5:2222", "host_key": "SHA256:…"}]}
  ```

  Host keys are pinned; the front never trusts on first use.
- Host: the remote policy gets the relay key entry (2) and the workspace client id in the issuer's
  web client ids (see the builder-check decisions). Activation gains `web_relay` (bool): it builds the
  web handler for relay keys without the socket relay; it requires `remote_access`, `remote_watchers`,
  `remote_keys` and `remote_oidc`. `web` (plan 2's socket relay) and `web_relay` may both be on.
- Accounts: one first-party web client per workspace front, `superbench-web-<workspace>`, redirect
  `<public_url>/callback`, resources = the audiences of the workspace's hosts. Replaces Accounts #65.

### 7. Deployment on infra

- Rootless container, own user, no access to other services' files, sockets or databases; outbound
  to Accounts and the tailnet only; listens on loopback; published through the existing tunnel with
  `bench-web` in proxy mode (plan 2, trusts `X-Forwarded-For` only from the loopback peer).
- The relay private key is generated on infra, never leaves it, 0600 to the front's user.

### 8. Audit

- Each host records one row per relay connection (not per channel) in a new small table
  `remote_relay_connections` (relay name, key fingerprint, source, start, end, end reason, channels),
  schema 35, and each viewer's web session in `remote_web_sessions` as today, with the source the
  front reports.

## Work, in order

1. **benchd:** relay key kind, the `superbench-web` subsystem on the door, per-relay limits, audit kind
   `relay` (schema 35 if the CHECK needs it).
2. **bench-web:** workspace mode (config file, SSH client with pinned host keys, per-host session
   map, merged inventory, `/h/<host>/…` URLs, unreachable hosts, `/k/<key>` search).
3. **Accounts:** per-workspace first-party web client (rework #65).
4. **Infra:** container, user, tunnel route; staging first (a staging front on the staging control
   plane for the staging bench host), then production.
5. Docs and release.

## Calls made in this design (check these)

- Key links are not offered in workspace mode.
- One SSH connection per host, one channel per request; 16 channels per connection, 2 connections
  per relay key.
- Host sessions are opened lazily and held only in the front's memory; a front restart signs
  everyone out.
- `/k/<key>` searches hosts in config order; the first visible match wins.
- The front's config is a file, not part of the activation file (the front is not a bench host).

## Decisions from the builder check (2026-12-03, my calls)

1. **Host switch.** The webapi handler exists only with `web` on, which needs a `web_address` and a
   socket relay uid. Workspace hosts get a new activation switch `web_relay` that builds the handler
   for relay keys only; `web` and `web_relay` can both be on (standalone page and a workspace front
   at once).
2. **Relay connections are not credential-door connections.** The credential door is one-shot
   (30 s, one exec, 8 slots). Relay keys get their own path on the door: own slots (at most 4 relay
   connections host-wide, counted within the door's 64), long-lived, the subsystem only, swept on
   policy reload. Relay keys are listed keys, so they need `remote_keys`; an unlisted key never
   reaches the subsystem even with `remote_oidc` on.
3. **Several fronts per host.** An issuer's `web_client_id` becomes a list `web_client_ids` (the old
   single field still parses), so a host can trust its standalone page and one or more workspace
   fronts. The Accounts ID token's `aud` is the client id only; resources go to access tokens, so
   `VerifyWeb`'s both-audiences refusal is not hit (the Accounts change confirms this in a test).
4. **Issuer names.** The front's config names the issuer per host (`hosts[].issuer_name`, defaulting
   to the workspace issuer's name), since each host refuses a name that is not its own.
5. **Budgets and imports.** A restructure PR first splits `remoteaccess` (3999/4000) and makes room
   in `remotestate`, `remotessh` and `webserver`. `golang.org/x/crypto/ssh` is allowed in two new
   packages only: the door's relay path and the front's SSH client (`internal/webdoor`), and
   `cmd/bench-web` may import the latter.
6. **Audit.** Schema 35 with its own `remote_relay_connections` table, one row per connection (see 8).
7. **Rollout order.** Older benchd refuses a policy with a relay entry, so hosts are upgraded before
   their policy gains one; the docs say so.
8. **Host sessions under a front** keep each host's limits (64, 8 per principal, 30 min idle, 8 h).
   A host left idle expires on its own; reopening it uses the current token or a quiet re-sign-in.
   The front never pings hosts to keep sessions alive.

## Left to the builder

- The subsystem's framing details and timeouts, within (3).
- How the merged inventory pages across hosts.
- The container runtime on infra (the estate's existing pattern).
