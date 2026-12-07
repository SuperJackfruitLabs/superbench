# SuperBench web and `bench attach`: design

Date: 2026-12-03. Status: draft for operator review.

Mockups (approved by the operator, 2026-12-03): the "SuperBench Web" design canvas, ten
artboards. Sample data only. The earlier standalone previews in [`docs/mockups`](../../mockups/README.md)
are superseded by it.

## Intent

Phase 2 of SuperBench is "people can see a bench". An agent works in a card's bench, often on a
host nobody is logged into. Today the only ways to look are local `bench status` on the host and a
watcher SSH session with a read-only shell. Neither answers the questions people actually arrive
with, at a glance and from a link.

People come to SuperBench web for three reasons, in this order:

1. **What did the agent do?** The diff against the base branch per repository, the files, and the
   last checkpoint and whether the forge has it.
2. **Is it stuck or working?** Who holds the lease and for how long, the last write, the saved
   logs, and the agent's terminal live, watch-only.
3. **What is using my host?** Every bench they may see, its size and holder, and the benches that
   need a person.

Three audiences: the workspace operator arriving from a SuperPipeline card link; a standalone user
with no SuperPipeline at all; and whoever runs the host.

`bench attach` is the same live terminal from a person's own machine.

The rule from the architecture holds throughout: **looking is free, writing takes the lease.**

## Goals

0. **Bench history, first.** `benchd` keeps an event log of every bench: leases, checkpoints,
   setup, recovery, reclaim and archive attempts. Today it keeps only each bench's current state
   (see section 0). The Timeline, "held for" and the "needs a person" numbers all read it, and
   SuperWitness can later consume it.
1. A read-only web app, served by the bench host itself, with the pages in the mockups: benches on
   a host; a bench page with Changes (default), Timeline, Files, Logs and Terminal tabs; the
   "needs a person" treatment; the no-access page; phone width.
2. Sign-in through the browser with Accounts (OIDC), and a way in for listed-key users with no
   OIDC issuer.
3. Every view is checked against the existing watch grants (per bench, card or board) by `benchd`,
   on every request.
4. A live, watch-only view of the lease holder's terminal output, in the browser and through
   `bench attach` from a terminal.
5. A SuperPipeline card's bench link opens the bench page directly.
6. Works standalone: no AgentPod, SuperPipeline or Accounts needed on the host.
7. Off by default; off costs nothing.

## Non-goals (this design)

- **Any writing from the web.** No take-over button that acts, no file edits, no reclaim button.
  The page shows the command instead.
- **`bench take`** (a person taking the lease to type). Phase 3, with typing. See "Calls made".
- **Typing in `bench attach`.** Watch-only for everyone in Phase 2, including the lease holder (the
  holder already has a writer shell).
- `bench open` and `bench ide` (Phase 3).
- A host health page beyond the totals at the top of the bench list.
- The other Phase 2 projects: the SuperPipeline bench panel beyond its link, SuperWitness bench
  events, SuperDispatch locality. Each is designed on its own.
- Hosted, multi-tenant SuperBench.

## Anti-goals (failure even if it "works")

- Any page, stream or attach session that shows a bench outside the viewer's grants, or reveals
  whether such a bench exists.
- Any web or attach path that can change a bench: write a file, send a keystroke, signal a
  process, take or release a lease.
- `bench-web` deciding access. `benchd` decides; `bench-web` only carries the viewer's verified
  identity and renders what `benchd` returns.
- Secrets on the page: `.env` and other files the bench marks as secret, environment variables,
  tokens, private keys. A leaked bench secret through a "read-only" viewer is still a leak.
- A suite dependency in SuperBench. The SuperPipeline link is a consumer feature only.
- Reachable on a host whose operator never turned it on.
- Hand-picked colours. Every colour, font and radius comes from vibekit.

## Constraints

- Charter conditions (2026-11-15, amended 2026-11-22): dependency points suite → SuperBench only;
  SuperBench enforces every guarantee; CI proves standalone; flags off cost nothing.
- `benchd` runs unprivileged; privileged work only through `bench-quota` and `bench-payload`.
  Reads of a bench's files run as the payload user through the existing read-only watcher mode.
- The remote access design (2026-11-24) and its M1–M6 build: SSH door, per-lease certificates,
  watch grants with scopes and coordinator ceilings, listed keys, OIDC issuers, per-source rate
  limits on failed authentication, session caps, audit in `remote_sessions`.
- Activation through `activation.json` and the installer's rules (`--managed --upgrade`).
- UI: vibekit (npm), SuperBench accent `cyan` (hue 173). The Console vibe is the default look.
  Implementation carries the product vibe.
- Linux amd64 hosts; Go for the server; Node only as a build tool for the page assets, as `web/`
  already uses it.
- Shipped code and docs never name local agents, hosts or teams. The product word is "workspace".

## Approaches considered

| | Approach | Trade-off |
|---|---|---|
| **A (chosen)** | The host serves the web: a new unprivileged `bench-web` process, separate from `benchd`, asking `benchd` over its socket for read-only views. Browser sign-in with Accounts. Off by default. | Card links open straight in a browser, and it works standalone. Cost: a second listener to secure and run. Keeping it out of `benchd` keeps the new listener away from anything that can change a bench. |
| B | A local page: `bench web` on the person's laptop, reaching the host over their existing SSH access. | Safest (no new listener, no new sign-in). But card links work only for someone already running it, and host runners must install the CLI to look at anything. |
| C | A hosted web app, like SuperPipeline. | Every host must be reachable from our cloud and the app becomes a central service. Breaks "works standalone" and easy self-hosting. Dropped. |

The operator chose **A** on 2026-12-03.

## Design

### 0. Bench history (built and released first)

Today a bench is one current-state record (`benches(key, record)`). A lease has no taken-at time,
only the latest checkpoint is kept, and automatic archive results go to a report callback and are
not stored (`internal/autoarchive/manager.go`). Nothing in the pages below that speaks of the past
can be shown honestly without a log.

- **Table** `bench_events`, added by a schema migration: id (monotonic), bench key, bench
  generation, time (UTC), kind, lease ID and generation (when there is one), holder (when there is
  one), and a small JSON detail object with a fixed shape per kind. No tokens, secrets or file
  contents, ever.
- **One recording point.** Every bench state change already goes through `benchstate.Update`
  (`internal/benchstate/update.go`), which captures the records before the callback and validates
  the transition after it, in the caller's transaction. Events are derived there from the
  before/after difference and inserted in the same transaction: a change that fails or rolls back
  records nothing, and no event exists without its change. The migration writer does not record (it
  changes format, not state). `internal/benchstate/registration.go` is not a recording point.
- **Kinds (fixed list):** `history_started`, `created`, `recovered`, `setup_completed`, `ready`,
  `archived`, `reclaimed`, `reaped`, `phase_changed`, `leased` (holder, lease ID), `lease_renewed`
  (token generation advanced), `stop_requested`, `released`, `checkpoint_recorded` (sha per
  repository), `checkpoint_confirmed` (the forge has it), `archive_refused`. There is no
  `setup_failed`: setup failures are in setup receipts and run history. There is no `deleted`: bench
  rows are never deleted, and `reaped` is the end of a bench. The names follow the event list in the
  architecture (created, leased, checkpointed, released, recovered, archived), so a later
  SuperWitness export maps one to one.
- **Recorded explicitly** (no state change): `archive_refused`, with its reason. Identical
  consecutive refusals for one bench fold into one row carrying a count, first-seen and last-seen;
  a different reason or a success starts a new row. 1 318 refusals are one row.
- **First event on upgrade:** one `history_started` per existing bench, so the page can say
  "history starts here" instead of implying nothing happened before.
- **Keeping:** events live as long as the bench record, and bench records are never deleted. A cap
  of 10 000 rows per bench drops the oldest beyond it and counts them (`dropped`).
- **Reading:** `bench events [--limit N] [--before ID] <key>`, a local read of the state, newest
  first, paged: `{"events":[...],"next":N,"dropped":N}`. The socket operation (protocol v2), readable
  by whoever may read the bench's status today, comes with the web read-operations work; the web
  relay reads it through section 1's checks.
- **Derived values:** "held since" is the time of the current lease's `leased` event; "stuck for"
  is the first-seen of the open `archive_refused` row.
- **Tests:** each kind is recorded exactly once for its transition; a rolled-back transaction
  records nothing; the fold rule; the upgrade marker; the cap; no token or secret value in any
  detail (property test over random transitions).
- Released on its own (v0.0.9) and run on staging and then the bench host before the web work
  depends on it.

### 1. Processes and trust

```
browser ──HTTPS──► bench-web ──unix socket──► benchd ──bench-payload (read-only)──► bench
                     │  renders, holds web sessions        │  decides every access
                     └─ never reads bench files            └─ audits every view and stream
terminal ──SSH (watcher certificate)──► benchd  (bench attach)
```

- **`bench-web`** is a new binary in the release, run as its own system user
  (`superbench-web`), with its own systemd unit. It has no access to bench files, the state
  database or the CA key. Its only power is a socket connection to `benchd` as a fixed peer uid
  that `benchd` recognises as the web front end.
- `benchd` treats that peer as a **relay**, not as a principal: every call from it carries a web
  session handle, and `benchd` evaluates the call against the principal bound to that handle. The
  relay uid itself has no grants. A compromised `bench-web` can see only what currently signed-in
  viewers can see, never more, and cannot write.
- New socket operations (protocol v2, all read-only) — names left to the builder:
  - open a web session from a verified identity; close it; list a session's visible benches;
  - bench summary ("Now" panel); changes (per repository, with the compare mode); one file's diff;
    file tree; one file's contents; saved logs list; one log; timeline page;
  - subscribe to a bench's live terminal mirror and its "Now" changes.
- Every operation re-checks the grant at call time. A grant removed or expired ends the view on
  the next call and closes open streams within one second.

### 2. Sign-in

- **Accounts or any configured OIDC issuer.** `bench-web` runs the authorization code flow with
  PKCE as an OIDC client of the issuer (client id and redirect URI in its config; registered with
  the issuer by the operator). It passes the ID token to `benchd`, which verifies it with the
  existing `remoteoidc` verifier and issuer list, maps the claim to a principal exactly as for SSH,
  and returns a web session handle. `bench-web` never decides who someone is.
- **Listed keys, no issuer.** `bench web-login <host>` on the person's machine signs a one-time
  login request with their listed key over the existing credential door. `benchd` returns a
  single-use link, valid 60 seconds, which the CLI opens in the browser. Same principal, same
  grants.
- **Audiences.** An issuer in the remote policy gains an optional list of extra audiences, so
  one issuer entry accepts both the CLI's audience and `bench-web`'s client id. (Today each issuer
  has one `Audience`, and a second entry with the same issuer URL is never reached.) The browser
  flow sends a nonce and `benchd` checks it; the verifier gains that check.
- **Web sessions:** a random handle in an `HttpOnly`, `Secure`, `SameSite=Strict` cookie; idle
  timeout 30 minutes, absolute limit 8 hours. A session's issuer-rule grants last at most 15
  minutes, as a watcher certificate's do. Before they lapse, the page quietly signs in again
  (`prompt=none` through the issuer) and `benchd` verifies the new ID token (a new token, so the
  replay check still holds). If the issuer session has ended, the viewer is asked to sign in.
  `bench-web` stores no refresh tokens. Sign-out ends the session at `benchd`. Sessions are kept by
  `benchd` in memory; a restart signs everyone out. Listed-key sessions last the full 8 hours,
  re-checked against the key list on every call.
- Failed sign-ins count against the existing per-source rate limit. Web sessions count against
  the existing session caps.

### 3. Network

- Off unless `activation.json` turns on `web` (requires `remote_access`, `remote_watchers`, and at
  least one of `remote_keys` or `remote_oidc`).
- `web_address`: the address `bench-web` binds. A loopback address may serve plain HTTP (for a
  reverse proxy in front); any other address requires `web_tls_cert` and `web_tls_key` files, and
  `bench-web` refuses to start without them.
- Public exposure follows the SSH door's rule: a non-private `web_address` is refused unless
  `remote_access_public` is also on.
- Security headers on every response: a strict Content-Security-Policy (self only; no inline
  script; fonts from the bundled files), `frame-ancestors 'none'`, `Referrer-Policy: no-referrer`,
  no caching of bench content.

### 4. What each page reads

The JSON shapes are the treaty contract `superbench.observation.v1`, today *proposed* and mirrored
in `web/contract`. It covers the bench list, latest checkpoint, directory listing, file contents,
a diff and run logs. Nothing consumes it yet, so it is **extended while still v1**, before it is
accepted: timeline (from section 0), Now, the three compare modes, the "hidden" marker, needs a
person, host totals, watchers and the stream frames. The treaty PR lands first (producer before
consumer); then the codec and models in `web/` become the page's data layer.

- **Benches on a host.** Only benches inside the viewer's grants. Host totals (disk, benches held)
  show only to a principal holding a host-wide watch grant (a new `host` scope, operator-only;
  coordinators cannot grant it). Everyone else sees their own benches with no host totals. "Needs
  you" lists benches in a state that needs a person (see 6).
- **Changes (default tab).** Per repository, changed files against the base branch, with three
  compare modes: working tree vs base, last checkpoint vs base, working tree vs last checkpoint.
  Diffs come from git run as the payload user in the read-only mode. Limits: 2 MB of diff per file,
  2 000 files per bench; beyond that the page says so and gives the `bench attach` route.
- **Files.** The checkout tree, read-only. Tracked and untracked files are listed; git-ignored
  directories (for example `node_modules`) collapse into one "ignored" row per directory and are not
  walked. Never shown: files matching the host's secret patterns (default `.env`, `.env.*`,
  `*.pem`, `*.key`, `id_*`; set in the remote policy file), whose names appear with a "hidden"
  marker and no contents, wherever they are. Text files up to 1 MB; binary files show size and
  type only.
- **Logs.** Saved setup and run logs `benchd` already keeps, newest first, with exit codes. Each
  shown up to its last 1 MB. The page states that logs show what ran, not whether anything runs now.
- **Timeline.** The bench's history (section 0), plus saved runs and setup receipts. Watch sessions
  (from the audit) appear only when the viewer turns that filter on. Paged, newest first. Before
  the upgrade it shows "history starts here".
- **Now panel.** Holder, held since (section 0), last write, last checkpoint and its confirmation,
  and whether a terminal is live. "Last write" is the time of the most recent input on any writer
  session of the bench. The session layer keeps it in memory (today only a total is written when a
  session ends); after a `benchd` restart it reads "unknown" until the next input.

### 5. The live terminal (web and `bench attach`)

- There is no tmux session to share: agents work through writer SSH sessions (shell or exec) or
  supervised runs. `benchd` already carries every byte of both. So the terminal is a **mirror**:
  `benchd` copies the output of the holder's writer sessions and supervised runs for that bench
  into a per-bench ring buffer (256 KB) and fans it out to watchers. Input is never mirrored and
  watchers have no input path at all.
- Each exec command appears with a header line (its recorded name, as the audit already keeps).
  A PTY shell's output is passed through as-is.
- Web: one-way Server-Sent Events from `bench-web`, rendered with a terminal emulator library in a
  read-only mode. Pause scrolling is client-side.
- **`bench attach <card-or-bench-id>`**: the CLI gets a watcher certificate through the existing
  remote credential flow and opens an SSH session on a fixed subsystem (`superbench-attach`) that
  `benchd` serves from the same ring buffer. Ctrl-C or `~.` leaves. Watch-only for everyone in
  Phase 2.
- The page and `bench attach` both show how many people are watching and their display names to
  everyone who can see the bench. Watching is audited (kind `web` and `attach` in
  `remote_sessions`).
- Mirrors start when the first watcher arrives and stop when the last leaves; with nobody watching,
  nothing is copied.

### 6. "Needs a person"

A bench needs a person when `benchd` has a recorded reason it cannot settle on its own:

- automatic archive refused for longer than one hour, by the open `archive_refused` row
  (section 0; the staging case of 2026-12-02);
- held for reconciliation (holder lost);
- setup failed and no lease is held;
- storage over its quota.

The page says what is wrong in plain words, whether anything is lost (the last confirmed
checkpoint), and the exact command that fixes it, run on the host. Commands shown are real ones
only (`bench workspace reclaim`, `bench workspace remote-grant add`, and so on); the builder checks
each against the CLI.

### 7. No access

Every bench URL a viewer cannot see returns the same page and the same status code (404), with
the same timing whether or not the bench exists. It names the viewer's principal and shows the
grant command for the operator to run. It never says whether the bench exists.

### 8. The page

- A single-page app built from `web/` with vibekit, bundled at release time and embedded in
  `bench-web` (`go:embed`). No CDN at runtime; fonts bundled.
- Console vibe by default; the viewer may switch vibe with vibekit's standard picker (kept in
  local storage). The Daylight artboard shows the layout holds in another vibe.
- Layouts as in the mockups, including phone width (stacked rows, the bench needing a person
  first). Keyboard: tabs 1–5, `g b` to the bench list, `y` copies a shown command.
- URLs: `/` (bench list) and `/k/<bench-key>` (bench page), with `/changes`, `/timeline`,
  `/files/<path>`, `/logs/<id>`, `/terminal` beneath. A bench key is already per card in the suite,
  so `/k/<key>` is what SuperPipeline links to. It opens the live generation of that key; if none
  is live, the newest archived one, with a note. Labels are not used for addressing.
- Polling every 10 seconds for the bench list and timeline; the Now panel and terminal stream.

### 9. SuperPipeline link

SuperPipeline already shows which repos a bench stage uses. When a workspace's host has `web` on,
the card shows "Open bench ↗" to `/k/<bench-key>` on that host. The host's web address comes from
the bench host record SuperPipeline already reads. A one-line consumer change in SuperPipeline,
after SuperBench ships. Nothing in SuperBench depends on it.

### 10. Audit and off

- Web sessions have no certificate, so they get their own audit table (`remote_web_sessions`:
  principal, how they signed in, source, start, end, end reason, bytes) rather than a fake serial
  in `remote_sessions`. Revoking or expiring a grant ends a web session through the same grant
  checks, not through certificate fencing. `bench attach` uses a watcher certificate and is a row
  in `remote_sessions` with a new kind `attach`. Page views are not recorded one by one.
- `bench status` shows open web sessions beside SSH sessions.
- With `web` off: no `bench-web` process starts, no socket operation from the relay uid is
  accepted, no mirror runs. CI proves both, and proves standalone use with a stock browser test
  against `benchd` and `bench-web` with no suite product.

## The work, in order

1. **Bench history** (section 0): migration, recording in `benchstate.Update`,
   archive refusals, `bench events`. Released as v0.0.9, then staging, then the bench host.
2. **Treaty:** extend `superbench.observation.v1` with the shapes above and accept it; refresh the
   mirror in `web/contract`.
3. **benchd read operations** (section 1 and 4), the `host` grant scope, web sessions, the relay
   peer, the secret and install filters, limits. Tests: grants re-checked per call; out-of-scope
   bench indistinguishable from a missing one; secrets never returned.
4. **`bench-web`** with sign-in (OIDC with extra audiences and nonce, and `bench web-login`), the
   bench list and the bench page's Changes, Files, Logs and Timeline tabs. Installer, systemd
   unit, activation flags.
5. **Live:** the mirror, last-write tracking, the Now panel stream, the Terminal tab and
   `bench attach`.
6. **Needs a person**, phone width, docs (the operator guide gains web and history sections).
7. Staging first, then production on the bench host with the operator's tag, as
   for M1–M6.
8. SuperPipeline's "Open bench" link (separate PR in that repo).

Before step 5 the plan confirms that `benchd` starts every managed run, so the mirror sees all of
its output (writer sessions are copied in `internal/remotessh/session.go`; supervised run output
in `internal/output/capture.go`).

## Decisions from the builder check (2026-12-03)

- **History did not exist.** The operator chose to build bench history properly first (section 0)
  rather than cut the Timeline down.
- **OIDC for the browser:** extra audiences per issuer, a nonce check, 15-minute grants renewed by
  a quiet re-sign-in, no refresh tokens in `bench-web` (section 2). My call.
- **Audit:** a separate `remote_web_sessions` table, no synthetic certificates (section 10). My
  call.
- **Contract:** extend `superbench.observation.v1` before accepting it; the treaty PR lands first.
  My call.
- **Secrets and installs:** secret patterns are a host setting in the remote policy file;
  installs need no setting because git-ignored directories collapse (section 4). My call.
- **Card links** address a bench by key, live generation first (section 8). My call.
- **Accounts client (operator, 2026-12-03):** each host's `bench-web` is registered with Accounts
  as a first-party client, so there is no consent page and the quiet 15-minute re-sign-in works.
  Hosts run by others use their own issuer.
- **SuperPipeline link source:** SuperPipeline keeps no bench host record, so a bench stage gets an
  optional web address for its host; the link appears once the card has a bench key. My call.
- **Reach (operator, 2026-12-03):** bench-web is reachable beyond a tailnet. Default: a public hostname
  (fleet: under `hosts.superbench.dev`) with its own Let's Encrypt certificate (TLS-ALPN-01), HSTS, and
  only issuer sign-in from public addresses (key links from private/tailnet addresses only). Alternative:
  behind an operator's reverse proxy or tunnel via `web_public_url`, trusting `X-Forwarded-For` only from a
  loopback peer. The strongest setup puts a sign-in gate at the edge in front of it.
- **Cookies:** `__Host-sb_session` and `__Host-sb_login` are `SameSite=Lax` (cross-site card links and the issuer's
  redirect must carry them); every state-changing route is a same-origin POST.
- **Paging:** the observation contract's limits (1 MiB, 100 entries per response, snapshot and
  cursor) stay; long change lists arrive in pages. My call.

## Calls made in this design (check these)

- `bench take` is not built in Phase 2. The mockups' "Take over…" shows what it will be; until
  then the page says to pause the card in SuperPipeline, or, standalone, to wait for release and
  take the lease with the existing commands.
- `bench attach` is watch-only for everyone, even the holder.
- The terminal is a mirror of writer sessions and supervised runs, not a tmux session.
- Host totals need a new operator-only `host` watch scope.
- Watcher names are visible to everyone who can see the bench.
- Listed-key users sign in with `bench web-login`, a one-time link.
- Web sessions are held in `benchd` memory: a restart signs everyone out.
- Secret patterns and size limits above are defaults, settable per host.
- History starts at the v0.0.9 upgrade; nothing older is reconstructed.
- Identical archive refusals fold into one history row with a count; 10 000 events per bench at
  most.

## Left to the builder

- Socket operation names and exact JSON, within the treaty contract.
- The page framework (keep it small; the existing `web/` is plain modules) and the terminal
  library (xterm.js or similar, read-only).
- Ring buffer and stream back-pressure details; how a slow watcher is dropped.
- How the payload read-only mode runs git diff within its fixed-policy shape.
- Test plan, including fuzzing the new socket operations and a browser test of the no-access page.

## Amendment 2026-12-07: Live over the workspace relay

Section 5 assumed `bench-web` reads `benchd` over the host's socket. Since the workspace-front
design, `bench-web` may run on another machine and reach each host through the relay subsystem on
the host's SSH door, which carries one request and one bounded reply per channel (64 KiB request,
1 MiB reply, 10 s). Live keeps section 5's behaviour and changes only the transport:

- **Long-poll with a cursor, not a held stream.** `benchd` serves `POST /v2/web/stream`: the
  request names the bench and a cursor (a byte offset into that bench's mirror); the reply carries
  the bytes after it, the new cursor, whether bytes were lost to the ring (`gap`), the watchers and
  whether the terminal is live. With nothing new, `benchd` holds the request up to 8 s. The same
  request travels the socket (standalone) and the relay (workspace) unchanged; the relay protocol
  does not change. Calls made here (check these): long-poll instead of streaming relay frames,
  because it needs no protocol change, keeps the relay's bounded replies and works in both modes
  at once; the cost is one round trip per burst of output.
- **One poller per bench in `bench-web`,** fanned out to every viewer of that bench as
  Server-Sent Events. Each viewer's grants are still checked by `benchd`: a viewer's first event,
  and one every 10 s, comes from a stream request made with that viewer's own session; a refusal
  ends that viewer's stream with `revoked`.
- **Watchers** are the web viewers whose session polled within the last 15 s plus the open
  `bench attach` sessions. The list travels in the stream reply, not in the `now` observation, so
  the closed observation contract does not change; `now.last_write` and `now.terminal_live`
  (already in it) become measured.
- **Caps.** `benchd` serves at most 8 stream requests at once (the ninth is refused `busy`); a
  front streams at most 8 benches per host at once, so half the relay's 16 channels stay free for
  page reads.
- **Version skew.** A host without `/v2/web/stream` answers 404; the Terminal tab then says the
  live terminal is not available on that host yet.
- `bench attach` is unchanged: it connects to the host's door directly with a watcher certificate.
