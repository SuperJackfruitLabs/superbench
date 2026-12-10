# Changelog

Changes people will notice, newest first. Add an entry under `## Unreleased` with each such
change; before a tag, a release-prep PR runs `sh .github/release/prep-release.sh vX.Y.Z`, which
stamps the section `## vX.Y.Z — YYYY-MM-DD`, and the release notes quote it.

## Unreleased

## v0.0.16 — 2026-12-10

- Fixed: a later holder of a bench committed as whoever first set a git identity in its checkout.
  A writer's SSH client may now send `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME`
  and `GIT_COMMITTER_EMAIL` (`SendEnv`), and its shell or exec sessions commit as that identity.
  Every other environment variable is still refused.
- Upgrade: the session frame carries an optional `Git` field. Install `bench-payload` and `benchd`
  together; an older `bench-payload` refuses a frame carrying `Git`. A tag deploy installs both
  from the same archive, and a rollback puts both back; only a hand upgrade that replaces one of
  them needs care. No packaged file changes, so a tag upgrade is not refused.

## v0.0.15 — 2026-12-10

- Added: a Fresh workspace (one created while `fresh_payload` is on, as on every host with remote
  access, since `remote_access` requires `fresh_payload`) now runs lockfile-driven setup
  (`pnpm-lock.yaml`, `package-lock.json`) and honours `[caches]`, as a legacy workspace does.
  Without the shared store below (a `false` setting, a host without it, or any of its fallbacks),
  its caches are its own: they live in the member's runtime home inside the bench
  (`.superbench-runtime/MEMBER/home/.cache/superbench/`), never in a checkout, so they are never
  committed and count against the bench's quota. The payload helper sets the cache variables
  itself from a typed selection; raw cache variables in a stage's environment are still refused.
  The refusal `fresh workspace setup has no payload cache transport` is gone.
- Added: a shared read-only package store for Fresh workspaces, `<data>/payload-store/` (pnpm,
  npm and Go modules). Before a member's setup, `benchd` reads its lockfile and `package.json` (or
  `go.mod` and `go.sum`) from its own mirror at the workspace's commit, never from the bench, and
  the payload helper fetches them as a new `superbench-cache` account, with scripts off, into the
  store. The setup install then runs offline from the store, so a second bench on the same lockfile
  downloads nothing, and Go reads modules from the store first. Only that account can write the
  store; the payload account reads it and can change nothing in it, and pnpm, npm and Go check what
  they read against the lockfile's or `go.sum`'s hashes. A `false` setting, a host without the
  store, a lockfile the bench changed, a Git, file or directory dependency, a failed fetch or a full
  store fall back to the bench's own cache, online; each member's setup log opens with a
  `superbench: caches:` line per manager saying which path it took and why. The installer creates
  the account (`/usr/lib/sysusers.d/superbench-cache.conf`, a new file, so a tag upgrade is not
  refused). The store is off until the operator adds `PayloadStoreBytes` and `PayloadStoreInodes`
  to `/etc/superbench/storage.json` and runs `bench-quota apply shared payload-store` once; it is
  its own XFS project (102) with those caps. After setup from the store, a pnpm member needs
  `pnpm install --config.confirmModulesPurge=false` once before `pnpm add`.
- Fixed: on the public remote-access listener, a client that reconnected the moment its tenth
  failed authentication closed could get one more SSH handshake before the source was blocked.
  The SSH library closed a failed handshake's connection before SuperBench counted the failure;
  the failure is now counted first, then the connection closes.

## v0.0.14 — 2026-12-09

- Added: `discard` and `discard_admin` return a held workspace to its last confirmed checkpoint over
  the socket. In every member, uncommitted changes, untracked files and commits made since the
  checkpoint go; ignored files stay. What is removed is first kept under the state's
  `workspace-discards/KEY/ID/` (a Git bundle per changed member, the full path list and a record),
  at most 64 MiB per discard and 8 discards per workspace; changes too large to keep are refused
  and nothing changes. The lease, its token and holder stay as they were, so `checkpoint` and
  `release` then work as usual. The holder sends its token (`bench workspace discard`); an operator
  uses `discard_admin` on a lease already fenced by `stop` or `stop_admin`, so a dirty stopped
  lease no longer needs root on the host. Both have durable receipts. Fresh workspaces go through
  a new payload-helper route that runs only the discard's fixed Git commands. Contract: treaty's
  `operation.v2` and `response.v2`, pinned here.
- Changed: on a Fresh workspace (one created while `fresh_payload` is on, as on every host with
  remote access, since `remote_access` requires `fresh_payload`), lockfile-driven setup and
  `[caches]` are still refused, and the refusal now says what to write instead and reaches the
  caller: `422 operation_failed` with "fresh workspace setup has no payload cache transport:
  remove [caches] from .bench/config.toml and write explicit [setup] hooks (once, each) that
  install dependencies", instead of the generic "operation failed; inspect retained workspace
  state and local logs". Each such workspace downloads its dependencies itself; the docs now say
  so.
- Docs: the docs site described v0.0.2. It now describes the newest release stamped in this
  changelog, read from the changelog when the site builds, so a release-prep PR moves the banner,
  the install entry and `llms.txt` with it, and the pages say "the latest release". The status, install, what-it-is,
  payload identity and Fresh allocation pages say what the payload account and remote access do
  today, and the security model has a new section on what keeps two benches on one host apart.

## v0.0.13 — 2026-12-08

- Added: a live terminal and a live Now panel in SuperBench web. A bench's Terminal tab shows the
  output of its writer's SSH sessions and of supervised runs, read-only, as it happens, with a
  header line for each exec, a line for each lease change, "Pause scrolling" and a line saying who
  watches ("2 watching: a, b"). `benchd` keeps the newest 256 KiB for each bench and copies nothing
  while nobody watches; runs started on the host by hand with the `bench` CLI and SFTP are not
  mirrored. The Now panel's `last_write` and `terminal_live` are now measured. A host without the
  new `POST /v2/web/stream` route shows "The live terminal is not available on this host yet. Saved
  output is under Logs."
- Added: `bench attach <key>` watches a bench's live terminal from your own machine. It gets a
  watcher certificate, then runs the stock `ssh` with only the host's pinned key and only the
  watcher's identity, on the subsystem `superbench-attach`. It is watch-only: the host discards
  what is typed. Leave with Ctrl-C. Attach sessions are audited as kind `attach` and count
  against a bench's 8 watcher sessions.
- Changed: anyone who can watch a bench, with remote watchers on and a grant for it, now also sees
  its live terminal output. There is no separate switch, and who is watching is shown to everyone
  who can see the bench.

- Fixed: on a phone, the compare modes on a bench's Changes page stay one row and scroll
  sideways, as the tabs do, instead of wrapping onto two or three lines.
- Fixed: rerunning a deploy that died halfway starts `superbench-web` again only if it was
  running before; an enabled but stopped unit is left alone instead of failing the rerun.

## v0.0.12 — 2026-12-06

- Changed: tag deploys are on. A `v*` tag now upgrades the bench host from the release's archive,
  publishes the release once the upgrade succeeds, and then moves the workspace front to the
  release's `bench-web`.
- Added: SuperBench's own hosts deploy from CI. A merge to main upgrades the staging host; a
  `v*` tag can upgrade the bench host from the release's archive, publish the release once the
  upgrade succeeds, and then move the workspace front to the release's `bench-web` (which can
  also be run by hand for a published release). Tag deploys are switched on separately, after
  staging has run; until then a tag only publishes the release. Every deploy runs the archive's
  `upgrade.sh`, which checks the archive, refuses a downgrade or a release that changes a packaged
  file other than the executables, backs up the state, installs, migrates, checks the host and
  that every lease is still held by its holder, and otherwise rolls back to the previous
  executables and state. "How SuperBench deploys" in the docs covers the steps, the exit codes,
  the logs, turning deploys on and the manual fallback, `install.py --upgrade`.
- Changed: the release archive also carries `upgrade.sh` and `deploy/linux/` (the installer and
  the files it installs) next to the six commands, so a host upgrades with the installer of the
  version it installs.
- Fixed: SuperBench web showed generated ids as titles. A bench whose key is generated (such as
  `cp_` and 64 hex digits) is now named by its repositories in the masthead, the page heading,
  the crumbs and the bench list, with the key shortened in the middle under the name (full on
  hover and when copied). A key someone chose is still the title. Generated holder ids are
  shortened the same way, with a copy button, and the full ids are read out by screen readers.
  More than three repositories are named by the first three and a count ("api, cli, docs +2").
- Fixed: the bench list broke keys mid-word and cut off its last column on a desktop, and its
  phone cards crowded each label against the line above. A bench's tabs no longer wrap onto a
  second line on a phone: the row scrolls sideways. The host tile reads "Benches on this host".
- Changed: SuperBench web now wears the suite's frame, like the other Super Jackfruit Labs apps: a
  rail with the SuperBench mark, the account menu (Dark theme, Appearance…, Sign out), a masthead
  and the keys in a status line, with the phone's header and tab bar below 900 px. The bench list,
  a bench's head and the no-access page use the suite's page parts; the host filter and the host
  column appear on a workspace front with more than one host. The sign-in, sign-out and key link
  pages show the same frame, signed out. The bench page no longer shows a "Take over" button.
- Changed: the default appearance is Daylight, as in the other apps. A choice already made in the
  browser, Console included, is kept.
- Fixed: the Appearance dialog rendered distorted, its vibe cards and accent grid crushed into a
  narrow dialog. It now uses the wide, sectioned dialog the other apps use. The cause was the
  dialog's width, not the Content-Security-Policy, which is unchanged.

## v0.0.11 — 2026-12-05

- Fixed: an operator could not grant a person read access to the whole host. `bench workspace
  remote-grant add --scope host` was refused as an invalid request although the host scope exists
  for operators; it is now accepted from an operator and still refused (`forbidden`) from a
  coordinator. It covers every bench, including ones created later, and the host's totals.
- Fixed: a workspace front logged nothing when a host's door failed during sign-in (a relay key
  the host does not list, a host key that does not match its pin, an unreachable host), so the
  viewer's "Sign-in is not available right now" had no trace. `bench-web` now logs
  `bench-web: host <name>: <class>` once each time a host's state changes, as it already did for
  reads.
- Upgrading from v0.0.10: the state schema stays 35 and no setting, activation switch or
  installed file other than the executables changes, so there is no `bench migrate`. Replace the
  executables as `docs/pilot-installation.md` describes under "Upgrade the executables"
  (`install.py --upgrade`). The host grant needs the new `bench` and `benchd`; the sign-in log
  needs the new `bench-web` on the front.

## v0.0.10 — 2026-12-04

- Docs: "Run a workspace front" walks through setting up a front, adding a host, the order to
  roll it out in and what a front can and cannot do, including that the issuer's ID tokens must
  live no longer than each host's `max_token_seconds`.
- New: `bench-web` answers `GET /healthz` with `200 ok` in both modes, with no session and nothing
  about hosts, `benchd` or the issuer, so a tunnel or proxy can probe it.
- Fixed: an operator could not see relays. `bench workspace remote-policy show` (and the
  `reload` reply) now lists the relay entries under `relays`, by name and fingerprint in file
  order, never the key; the reload's log line counts them (`N coordinators, N keys, N relays`).
  `bench workspace remote-status` lists the open relay connections under `relay_connections`
  (relay, fingerprint, source, `started_at` and channels opened so far) while `web_relay` is on.
- New: a host can serve a workspace front. The remote policy's `keys` list takes `{"kind": "relay",
  "name", "public_key"}` entries (ed25519 only, no principal or grants, at most 32), an issuer's
  `web_client_ids` list (the host's own page first; the single `web_client_id` still works) lets
  fronts sign people in, and the activation switch `web_relay` accepts relay connections on the
  fleet listener only. A relay opens only the web subsystem (2 connections per key, 4 in all),
  each web session belongs to the path that opened it, sign-in limits are kept per front, and a
  reload closes a relay the list dropped. Relay connections are audited in
  `remote_relay_connections` and web sessions record their opener. State schema 35. Upgrade the
  host before adding a relay entry: an older `benchd` refuses the policy.
- New: browser sign-in and read-only pages in `bench-web`. Signing in is the OpenID Connect code
  flow with PKCE and a nonce against a configured issuer; shortly before an issuer's grants lapse,
  `bench-web` signs the viewer in again quietly (`prompt=none`). A `bench web-login` key link opens
  the key-link page, which works only from loopback, private, link-local or tailnet addresses.
  Sign-out is a same-origin POST to `/signout`. The session is a `__Host-sb_session` cookie
  (Secure, HttpOnly, `SameSite=Lax`, no expiry), so a sibling subdomain cannot set it. Each source
  (an IPv4 address or an IPv6 /64) may start 32 sign-ins per 10 minutes. The pages are the bench
  list, and per bench Changes, Timeline, Files and Logs, plus a no-access page; they read
  benchd through `/api/*` (`/api/me`, `/api/benches`, `/api/host` and `/api/k/<key>/…`).
- New: SuperBench web can be reached beyond a tailnet. `web_public_url` (`https://<hostname>`, a DNS
  name) is now required off loopback; it is the sign-in return address, the same-origin origin and
  the `bench web-login` link. `web_acme` (with optional `web_acme_email`) has `bench-web` get its own
  Let's Encrypt certificate for that name on port 443 (TLS-ALPN-01; nothing on port 80), kept in
  `/var/lib/superbench-web/acme` (the unit's new `StateDirectory`). Behind a reverse proxy or tunnel,
  a loopback `web_address` with `web_public_url` takes the viewer's address from the right-most
  `X-Forwarded-For` entry, from a loopback connection only. Responses on an https origin carry HSTS
  (one year, this host only). Key sign-in links work only for viewers on loopback, private,
  link-local or tailnet addresses; public viewers sign in with an issuer. The installer writes a
  `CAP_NET_BIND_SERVICE`-only drop-in for the unit when `web_acme` or a port below 1024 needs it
  (and removes it otherwise); `install.py --root / --managed --web-capability` refreshes it alone.
- New: `bench-web [--socket PATH]`, the web front end's server. It reads `web_address` and the TLS
  files from the activation file, serves plain HTTP only on loopback and TLS 1.2 or newer anywhere
  else, and relays to benchd's web routes with only the viewer's session. With `web` off it exits 0
  at once; it refuses to run as root or as the `superbench` user.
- Packaging: the release archive now holds six executables, adding `bench-web`. The managed
  installer places `/usr/local/bin/bench-web`, the `superbench-web` system account (a member of
  the `superbench` group) and `superbench-web.service`, which it never enables or starts, and
  writes the account's uid into `/etc/superbench/benchd.env` as `BENCHD_WEB_RELAY_UID` (a new
  setting the installer validates; benchd reads it). `--upgrade` from v0.0.9 installs all of these
  new on the live root, leaving web off. A `benchd.env` that names another relay uid, or an
  existing `superbench-web` account that is not a nologin system account, refuses before any
  change. If the account cannot be created the installer warns and leaves the setting empty, and
  benchd refuses `web` without it. The TLS key must be readable by `superbench-web` alone (root,
  group `superbench-web`, 0640). Steps under "SuperBench web" in `docs/pilot-installation.md`;
  the rollback there now also lists `bench-web`.
- New: `bench web-login --door HOST:PORT --identity FILE --known-hosts FILE [--open]` asks the SSH
  door, with a listed key, for a one-time SuperBench web sign-in link. The link works once, within
  60 seconds, and the session it opens carries only the key's read grants. Each principal gets at
  most 10 links a minute.
- New: read access for the web front end in benchd, off by default. It is a new activation switch
  and a `web` block in the remote policy; nothing listens until both are set.
- State schemas 34 and 35 (the web session audit, the `attach` session kind, web watch scopes, and
  the relay connection audit: one row per relay connection, with the relay's name, its key's
  fingerprint, source, start, end, end reason and channel count; each web session row also records
  the path that opened it, the socket relay or a named workspace front). Activated hosts must run
  `bench migrate` as the service account, with the unit stopped, before the first start after
  upgrading; an activated benchd never migrates and refuses schema 33. The steps, in order, are in
  `docs/pilot-installation.md` under "From v0.0.9": stop the unit, back up the state, install
  (`install.py --upgrade`), `bench migrate`, start. The same guide gives the downgrade under
  "Rollback across schemas 35 and 34": the SQL drops the web session opener column and the relay
  connection table, then the web session table and the watch-scope column, and loses only those
  audit rows. Before going back to v0.0.9 remove the web settings it refuses (also in that guide).

## v0.0.9 — 2026-12-03

- New: every bench now has an event log, and `bench events [--limit N] [--before ID] <key>` reads
  it, newest first: created, setup completed, ready, leased, released, checkpoints, archive,
  reclaim and reap, and archive refusals (identical consecutive refusals fold into one row). No
  lease token or file content is recorded. A bench keeps at most 10 000 events.
- State schema 33 (the bench event log). Activated hosts must run `bench migrate` as the service
  account, with the unit stopped, before the first start after upgrading; an activated benchd never
  migrates and refuses schema 32. Each existing bench gets one `history_started` event. The steps,
  in order, are in `docs/pilot-installation.md` under "From v0.0.8": stop the unit, back up the
  state, install, `bench migrate`, start. To go back to the previous release, the same guide gives
  the lossless downgrade SQL: only the event history is lost.

## v0.0.8 — 2026-12-02

- Fixed: a workspace finished by `bench workspace continue-initialization` kept its repair marker,
  so it could never be reclaimed (by `reclaim` or the idle sweep) and its key could never be
  created again. Continuation now clears the marker when it publishes ready. To free a workspace
  an older release finished, reclaim it (no repair token needed; its repair must be completed), or
  run `continue-initialization` again with the same repair ID and token to keep it. Either way it
  must be ready and unleased.
- Public listener: a failed handshake is now counted before its connection closes, so a client that
  waits for the close and then retries meets the block. The docs now say the 10-minute window is
  fixed: it starts at a source's first failure.
- Public listener: only the fleet listener sweeps leases (the public one swept the same connections
  a second time each second), and status drops the `public` feature as soon as the listeners begin
  shutting down.
- A checkpoint import failed with `packfile … cannot be mapped … Cannot allocate memory` when the
  member's mirror held a pack larger than the import memory limit (1 GiB) and the host's Git was
  older than 2.49, such as Ubuntu 24.04's 2.43. Older Git maps each pack whole in the upload-pack
  that serves the migration from the quarantine. That upload-pack now gets extra room on top of the
  1 GiB: the size of the mirror's and the quarantine's packs, with a pack over 512 MiB counted
  twice. The fetch's hard limit rises by the same amount, while its soft limit, which is the one
  enforced, stays at 1 GiB. Every other import Git process keeps the 1 GiB limit.

## v0.0.7 — 2026-12-02

- A public SSH listener, off by default. `remote_access_public` and `remote_public_address` in
  `/etc/superbench/activation.json` start a second listener beside the fleet one (public requires
  `remote_access`; the address must differ from the fleet address). Both listeners share the CA,
  host key, grants and leases: a certificate from either works on both, and a lease that ends or
  changes generation cuts writer sessions on both listeners. Put it behind your own firewall.
- Per-source limits on the public listener only: 10 failed authentications within 10 minutes block
  a source (an IPv4 address, or an IPv6 /64) for 10 minutes; a blocked source is accepted and closed
  before any SSH bytes. A success never resets the count, and people sharing an IPv4 address can
  block each other. The source table holds 4096 sources. It cannot stop an attack spread over many
  addresses. The public side takes at most 32 of the 64 connections, 8 of the 16 unauthenticated connections (2 per source)
  and 4 of the 8 credential-door connections (1 per source); the fleet listener always keeps the rest. A source can record about 12 failures, not exactly 10.
- If the public listener fails, `benchd` logs it and keeps the fleet listener running. The status and
  certificate replies gain an optional `public_address`, and the feature `public` while it serves.
  The activation log line ends with `remote_access_public=… remote_public_address=…`.

## v0.0.6 — 2026-12-01

- OIDC issuers, off by default. With `remote_oidc` on (it requires `remote_access`; a read also
  needs `remote_watchers`), `issuers` entries in `/etc/superbench/remote-policy.json` name an
  identity provider benchd trusts: its URL, the audience for this host, where its keys are (a
  `jwks_uri` or an inline `jwks`) and rules that map claims to read and write grants. Nothing is
  trusted by default.
- The SSH door's `credential` user takes `oidc read WORKSPACE` and `oidc write WORKSPACE` with an ID
  token on standard input, from a key that need not be listed: the key gets a certificate for that
  workspace under the principal `<issuer name>:<sub>`, for 15 minutes (read) or 30 (write; the lease
  must be held for the principal). A token is single use, and rights last only as long as the
  certificate. An unlisted key can run nothing else. The issuer's signing keys are fetched lazily over HTTPS
  (10-minute cache, last good set for 24 hours). Replay memory and issuer grants are lost on
  restart; there is no per-source limit before authentication yet.
- At most 32 live tokens per principal (a token is live until 60 seconds after its `exp`): beyond
  that the door answers `unavailable`, "asking too often", and logs `rate`; other principals are
  unaffected. A token that earns no grant of the asked mode (from the issuer's rules or an operator
  grant for its principal) is answered `forbidden` before any workspace lookup.
- `bench workspace remote-credential --remote … --id-token-file FILE|-` asks the door with a token.
- `bench workspace remote-policy show` lists issuers, their rules and the state of their key sets;
  the status gains the `oidc` feature while `remote_oidc` is on. `remote-policy show|reload` now
  works while only `remote_oidc` is on; it answers `policy_off` only with watchers, keys and OIDC
  all off.
- **No schema change and no `bench migrate` for this release.** Rollback to v0.0.5: remove
  `remote_oidc` from `activation.json` and `issuers` from `remote-policy.json` first, since v0.0.5
  refuses both, then reinstall the v0.0.5 executables.

## v0.0.5 — 2026-12-01

- The operator key list, off by default. With `remote_keys` on (it requires `remote_access`; a read
  also needs `remote_watchers`), `keys` entries in `/etc/superbench/remote-policy.json` name a
  remote caller's public key, its principal and its read and write grants. The key connects to the
  SSH door as the new `credential` user, runs `read KEY` or `write KEY`, and gets a certificate for
  that key alone: a watcher's (15 minutes) or, with the lease held for its principal, a writer's (30
  minutes). `bench workspace remote-credential --remote HOST:PORT` does it with the stock `ssh`.
  A key may use its own grants and an operator's socket grants for its principal, never a
  coordinator's. Over the socket, a watch is never issued under a key-list grant.
- `bench workspace remote-policy show|reload` shows and re-reads the policy file without a
  restart, coordinator ceilings included; before, a changed ceiling needed a restart. A reload cuts
  the sessions and certificates issued under a removed or changed key's grants; certificates issued
  under an operator's grant are not cut, and a removed writer's leftover processes end at release or
  stop.
- **No schema change and no `bench migrate` for this release.** Rollback to v0.0.4: remove
  `remote_keys` from `activation.json` and `keys` from `remote-policy.json` first, since v0.0.4
  refuses both, then reinstall the v0.0.4 executables.

## v0.0.4 — 2026-11-30

- Read-only watchers, off by default. With `remote_watchers` on (it requires `remote_access`), an
  operator, or a suite coordinator within its ceiling, adds a grant with `bench workspace
  remote-grant`, and the principal it names gets a 15-minute read certificate with `bench workspace
  remote-watch`. A watcher can run commands and read over SFTP but cannot write: the session is
  read-only at the kernel, and it has no network: its session has its own network namespace with
  only loopback up, and its seccomp filter refuses `AF_UNIX` and `AF_VSOCK` sockets and every
  `socketpair` but an `AF_UNIX` stream pair, so it reaches no local service: none on the host's
  loopback, an abstract socket or a stream or datagram socket file, a writer's included. No lease is
  needed. Removing the grant, its expiry, a narrowed ceiling,
  archive, reclaim, transfer or certificate expiry cuts a watcher within about a second; release, stop
  and stop_admin do not. A bench takes at most 8 watcher sessions, counted apart from writers. A
  watcher sees the whole workspace root. Coordinator ceilings live in the optional root-owned
  `/etc/superbench/remote-policy.json`, read at start. Watchers need the data root reachable at one
  place only: with `remote_watchers` on, benchd checks its mount table at start and, when another
  mount (a bind of the data root or of a directory above it, the volume mounted twice, an ostree
  `/sysroot`) shows the data root elsewhere, serves writers but no watcher and logs one line naming
  that mount. The namespace files a container runtime binds onto paths (Docker's
  `/run/docker/netns/*`) show no filesystem and do not turn watchers off.
- Workspace labels: `--label key=value` on `create` and `recover`, up to 8, immutable. A label grant
  covers every workspace with the label.
- `bench workspace remote-status` sessions show `access`, `grant_id` and `principal`, and the reply
  carries `features` and, for a key, `workspace`. `remote_status` for a key with no workspace now
  answers `404 not_found`, so `bench workspace remote-status KEY` exits non-zero for it.
- **Upgrade step, required on every activated host, even with every flag off.** This release adds
  state schema 32. With the unit stopped: back up the state, install the executables, run
  `sudo -u superbench /usr/local/bin/bench migrate --state /var/lib/superbench/state --data
  /srv/superbench-data`, then start it (docs/pilot-installation.md, "From v0.0.3"). An activated
  benchd never migrates and refuses schema 31. The upgrade is one-way: rolling back to v0.0.3 means
  restoring the pre-32 state backup, which loses every grant and watch audit row, and removing the
  `remote_watchers` key from `/etc/superbench/activation.json` before v0.0.3 starts: v0.0.3 refuses
  any key it does not know, even `"remote_watchers": false`. With `remote_watchers` off benchd still
  fences leftover watch scopes, one read of `remote_watch_scopes` each time: at start whenever
  `remote_access` is on, and around every archive and reclaim whenever `<state>/remote` exists.
- The session frame is now version 2 and carries a fixed access field. Install `bench-payload` and
  `benchd` together; an older `bench-payload` refuses the new frame.

## v0.0.3 — 2026-11-26

- The remote credential reply carries `working_directory`, the absolute path a remote session
  starts in, so a caller can open a terminal there. The reply decoder is strict, so upgrade the
  `bench` CLI and `benchd` together.
- `bench workspace remote-credential` accepts certificates for ecdsa-sha2-nistp256 client keys
  (their certificate line starts `ecdsa-sha2-nistp256-cert-v01@openssh.com`); it refused them.
- Remote access to a bench, off by default: a certificate-only SSH door for the holder of a lease
  (exec, a shell with a PTY, and SFTP), with no forwarding of any kind. `remote_access` and
  `remote_fleet_address` in `/etc/superbench/activation.json` turn it on; it requires
  `fresh_payload`, a kernel with `mount_setattr` (Linux 5.12 or later), a `/var/tmp` that is a
  directory and not a symlink, a `/dev/shm` directory, and data and state roots outside `/tmp`,
  `/var/tmp` and `/dev/shm`; with the switch on, benchd checks all four at start and exits naming
  the one that is missing. benchd's own CA issues 30-minute writer certificates through `bench
  workspace remote-credential`; `bench workspace remote-status` shows sessions and the audit.
  Sessions are the lease's remote execution, so checkpoint, release, stop and stop_admin cut them
  first. Each session sees only its bench, but this is not isolation of untrusted code: supervised
  runs can still reach a live session through `/proc`, and there is no per-bench connection cap or
  rate limit yet. Deferred: session limits are not configurable (a fixed 8 sessions per bench, no
  wall-clock limit), and the host key fingerprint is in `remote-status` and the credential reply,
  not `host-status`. With the switch off benchd opens no TCP listener. A remote-access failure at
  start stops benchd. `bench-sftp` is a new installed executable
  (`/usr/local/libexec/bench-sftp`). See docs-site "Remote access".

- **Upgrade step, required on every activated host, with remote access on or off.** This release
  adds state schema 31, the first schema change since v0.0.1, and a daemon with any activation
  switch on never migrates: after the binaries are upgraded it refuses to start with
  `unsupported state schema 30 (expected 31)`. With the unit stopped, run
  `sudo -u superbench /usr/local/bin/bench migrate --state /var/lib/superbench/state --data
  /srv/superbench-data`, then start it (docs/pilot-installation.md, "From v0.0.2: migrate the
  state before the first start"). It opens no socket. The upgrade is one-way once the new benchd
  has started on schema 31: v0.0.2 refuses that state, so a rollback needs the state backup taken
  before the migration. The migration gives each leased row a lease ID and generation, which
  changes the row's digest: a reviewed plan file pinned before the upgrade (history reconcile,
  initialization repair, missing-source transfer) is refused afterwards with "workspace changed
  after approval". Inspect again and review the new plan.

- `deploy/linux/install.py --upgrade` no longer refuses a host whose operator edited
  `/etc/superbench/benchd.env`. The file is operator configuration: the installer writes it only
  when it is missing and afterwards validates it, never comparing or replacing it, so
  `BENCHD_OPERATOR_UIDS=0,993` (the AgentPod node's uid, for operator reclaim) survives an upgrade.
  v0.0.2 refused with `existing file differs; refusing replacement: /etc/superbench/benchd.env`,
  and the operator had to swap the packaged file in and restore theirs by hand. Validation refuses
  a symlink, a file that is not root-owned or is writable beyond 0644, an unknown or misspelt
  name, a setting given twice, and a value benchd would not accept, before anything is written.
  The executables keep their reviewed-digest checks, and every other installed file must
  still be byte-identical. On a v0.0.2 host, leave the edited file in place and run the new
  revision's installer with `--upgrade` (docs/pilot-installation.md, "From v0.0.2").

## v0.0.2 — 2026-11-23

- The docs explain workspaces whose repositories a card chooses upstream ("Repositories chosen per
  card" under Benches and workspaces): SuperBench creates a workspace with the 1 to 32 members it is
  given, never changes an existing workspace to another set, and a hub that reclaims a settled
  card's workspace needs the node's user in `--operator-uids`.

- A checkpoint or release refused for a dirty tree now names what to clean. The `409 conflict`
  message ends with the first five offending paths and a count of the rest, for example
  "workspace has uncommitted or untracked files; commit or remove them before checkpoint or
  release: src/__pycache__/app.cpython-312.pyc, .cache and 2 more" (v1: "bench has …"). Paths
  are relative to the workspace root, prefixed with the member name when the workspace has
  several; ignored files are not named and no file content is sent. The code and status are
  unchanged, and the message stays within 256 bytes. A stray top-level entry in a Fresh
  workspace is still refused without a path.

## v0.0.1 — 2026-11-22

First release. SuperBench is an experimental single-host prototype, not a production system, and
nothing here has been proven beyond what the repository's docs describe. A bench is one task's git
worktree, kept warm between cooperating agents: the `bench` CLI and the local Unix-socket daemon
`benchd` create it, hand it from one agent to the next under a cooperative lease, checkpoint its
commits to the remote, and recover it into fresh host state. On Linux, managed storage adds
per-bench byte and inode caps on a dedicated XFS mount, supervised runs in cgroups, and the
default-off v2 workspace API, whose Fresh layout keeps each member's tree private to a separate
payload account that benchd reaches only through the payload helper.

The release carries the four commands the managed installer needs: `bench`, `benchd`,
`bench-quota` and `bench-payload`, in one archive built for Linux amd64 with CGO off, so every
binary is static (`bench-payload` must be). The archive is reproducible from the tag, and
`SHA256SUMS` and a build-provenance attestation come with it. `bench version` and
`benchd version` print the release version; a build from a branch prints `dev`. Read
`docs/pilot-installation.md` before installing anything.

- A ready workspace whose owner was stopped with stray files in its tree could not be freed: the
  checkpoint refused the files, and a stopped owner can never launch the run that removes them. New
  root-only `bench workspace renew_admin KEY` retires the stopped token and prints a new one
  (`grant_token`) for the same holder, with fresh launch authority. The old token stays stopped and
  is refused. It requires real and effective UID 0, a stopped owner whose run is stopped, no
  archive, transfer, initialization repair or pending checkpoint, and no active daemon operation on
  the key; every refusal is a fixed message. It is local only, not a socket operation. The operator
  path for a dirty stopped lease is: `stop_admin`, then `renew_admin`, then
  `BENCH_LEASE_TOKEN=NEW_TOKEN bench workspace run --holder HOLDER KEY -- COMMAND`, where the command
  commits or removes the files and the run checkpoints. Then `release` if the lease is still held,
  and optionally `reclaim`.
- A checkpoint or release refused because the tree has uncommitted or untracked files now says
  so: `409 conflict` with "workspace has uncommitted or untracked files; commit or remove them
  before checkpoint or release" (v1: "bench has …"), instead of the generic "workspace state
  conflicts with this operation". The code and status are unchanged and the message stays static:
  it names no path or file.
- A Fresh create whose source commit the mirror held only under `refs/remotes/origin/*` failed
  with `bench-quota: exit status 128` and stayed at `materializing`. That was any branch already
  pushed past `main`: the next generation of a reclaimed key whose bench had pushed work, or a
  create on a card branch with commits. Each member's clone now fetches exactly the source
  commit from the daemon's mirror before the checkout; nothing is fetched from the network, no
  other branch is copied into the bench and the mirror is not written. A bench already stuck at
  `materializing` from this still needs the recovery steps in `docs/fresh-bootstrap-recovery.md`.
- A Fresh create whose initialization stalled after its bootstrap completed (the workspace stays
  `initializing`) no longer holds its key for good either. Once its initialization owner is
  stopped (`stop` or `stop_admin`), a `create` on the key with a new request ID has the helper
  reclaim the bench, with root's own in-use, containment and leaf checks, and makes the key's
  next generation. A failed create's recovery approvals are now named per generation
  (`KEY@N`), so a key whose create fails a second time is recovered the same way.
- A Fresh create that failed no longer holds its key for good. Once root has recovered it
  (denied its operation with `bench-quota cancel-operation`, cleaned, removed the empty leaf and
  retired the allocation; this covers a create still `materializing` with no quota project), a
  `create` on the key with a new request ID asks the helper's
  read-only `inspect-retired-payload` and, on root's proof, makes the key's next generation with
  a new `bench_id` and a new quota project. Without that proof it is a conflict, as before. The
  recovery docs now say how to deny the original operation.
- benchd reclaims a released Fresh bench by itself once it has been idle longer than
  `fresh_reclaim_idle_hours` in `/etc/superbench/activation.json` (default 24 hours while
  `fresh_payload` is on; `0` turns it off). Its sweep runs the same reclaim as
  `bench workspace reclaim`, and a reclaim that fails is resumed by the next sweep. Idle time
  starts when the last writer releases; a bench released before the upgrade starts its grace
  at the first sweep.
- A `create` on a reclaimed key makes a new bench: the key's next generation, cloned again from
  its branches, with a new `bench_id`, a new quota project and a fresh tree. The old project is
  never reused and the old evidence is kept. The quota ledger becomes format 4 the first time a
  key is created again; older binaries refuse to read it.

- A released Fresh bench can be reclaimed: `bench workspace reclaim KEY` (v2 operation
  `reclaim`) deletes its payload-private tree as the payload account, removes the empty leaf
  and retires its quota project, so a later create can use the space. Before, every Fresh
  create kept its reservation for good and a host filled up after a few cards. The bench ends
  `reclaimed`; `reclaiming` never returns to `ready`, and after any failure the same command
  continues. A legacy workspace is refused and keeps archive and reap.
- A Fresh workspace now runs its whole lifecycle on an installed service. `bench workspace
  create` stopped at `initializing` with `registered payload allocation requires its retained
  bootstrap authority`, because setup, runs and lease reapplied the bench quota through the
  ordinary allocation that the helper refuses for a Fresh bench. They now check its pinned
  allocation read-only with `bench-quota verify bench KEY`.
- A Fresh create past the volume's reservations now answers `422 capacity_exhausted` with the
  logical quantities, as a non-Fresh create does, instead of `operation_failed`.
- `install.py --upgrade --previous SHA256SUMS --sums SHA256SUMS --backup DIR` replaces the
  four installed executables with a newer revision's, while the unit is stopped.
  - Each executable must be the previous reviewed build, as a plain root-owned file. It is
    backed up to the new directory and then renamed atomically over the old one.
  - A foreign or changed executable, or any differing configuration file, refuses before any
    effect.

  A plain rerun still refuses differing files. "Reinitialize the indexed ledger" now uses this
  mode, unmounts before `mkfs.xfs` and reruns `configure-host`.
- A Fresh workspace now initializes. With `fresh_payload` on, `bench workspace create` used to
  stop at `initializing` with `lstat …/benches/<key>/<member>: permission denied`, because
  benchd read the payload-private member tree itself. Now it reaches that tree only through the
  payload helper, as the payload account: inspection, preparation inputs, setup, runs,
  checkpoint and release. A checkpoint imports new commits into the daemon's mirror as a
  bounded Git bundle exported by the payload, checked strictly in a quarantine before any
  object reaches the mirror. Some steps refuse a Fresh workspace before
  touching it:
  - archive, transfer and cross-host export;
  - setup from a lockfile, or with explicit cache settings.

  Workspaces in the legacy layout are unchanged.
- Durable storage records survive a reboot that renumbers a device. The quota ledger's ready
  record and authority identify the state filesystem by its UUID (plus the subvolume on btrfs)
  instead of its device number, and initialization refuses a state filesystem without one.
  Transfer approvals, storage retirements, the root checks of missing-source freezes and Fresh
  recovery compare a managed data volume's device only within one boot; the volume itself is
  bound by its UUID, so a loop image reattached at another minor no longer makes Fresh recovery
  refuse. Archive reap trees, run history, payload layouts, the payload bootstrap intent, helper
  operation identities, worktree transfer evidence and mirror stages still pin device numbers
  and refuse after a renumbering; "Reboot and device numbers" in `docs/pilot-installation.md`
  lists them and the host setup that avoids it. A ledger initialized by the previous revision
  is refused with a pointer to "Reinitialize the indexed ledger". Unmanaged storage, which has
  no UUID, still refuses a renumbered device, now with a message that says so.
- The quota helper's storage authority no longer hashes the data mount's mount ID or device
  number. A ledger that `install.py --storage` initializes in the host's mount namespace now
  opens in the service unit's private namespace and after a reboot; before, every start with
  `fresh_payload` on failed with `quota operation journal authority changed`. A ledger
  initialized by an earlier revision is refused with a message that points to "Reinitialize the
  indexed ledger" in `docs/pilot-installation.md`. The data volume must not be mounted with
  `nouuid`.
- benchd reads the default-off v2 switches (Fresh payload layout, finite I/O, receipt lookup,
  cancellation, registration observation) only from the root-owned
  `/etc/superbench/activation.json`, and logs them at start. With the file absent nothing
  changes. An activated daemon refuses state that a start without the switches has not migrated,
  and refuses a combination that would strand workspaces: `fresh_payload` needs `cancellation`
  and the installed service identity, and `finite_io` and `registration_observation` need
  `fresh_payload`.
  The managed installer creates the separate `superbench-payload` account and, with
  `--identity`, writes the payload policy and service identity the helper verifies; with
  `--activation` it writes the activation file with every switch off.
- Return a specific v2 logical-capacity refusal with needed and total byte/inode budgets when a fixed quota reservation cannot fit. Preserve quota limits, retained creation intents and nonzero failures; log only the same bounded diagnostics. Keep the v1 closed error code and message unchanged.

- Add a proposed explicit finite-I/O request codec with bounded opaque bytes and
  immutable digest vectors; keep legacy request encodings and service entrypoints unchanged.

- Add fixed-policy XFS allocation, host admission and shared store caps, frozen
  pnpm/npm setup, atomic mirror publication and bounded/reserved run logs.

- Add Linux cgroup-backed run/stop commands, retained leases on supervisor failure,
  local administrative fencing and schema-2 protection for execution metadata.

- Replace provisional JSON state with versioned SQLite, one-time legacy import,
  rollback-safe lease updates and read-only status.

- Persist creation intent before worktree changes; retry safely registers an exact
  journaled checkout after interruption and refuses dirty or conflicting files.

- Add a local experimental CLI for task worktrees, persistent cooperative leases,
  remote-confirmed checkpoints, warm handoffs and recovery into fresh host state.
