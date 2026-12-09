---
title: bench CLI
description: Every bench command and flag as cmd/bench defines them on main. Flags precede the key; output is JSON.
status: wet paint
---

`bench` is the command-line front door. Every command takes its flags **before** the task key.
Output is JSON. With `--socket`, an operation goes to `benchd` and prints the versioned API result;
without it, the command works directly on the local state and data directories and prints the
engine's own format. This page is checked against `cmd/bench` when the docs build.

`bench version` prints `bench` and the release's version without its "v" for a release build, and
`bench dev` for a build from a branch. [Install](/start/install/) gets the latest release build; it
is not a supported installation.

## Bench lifecycle

| Command | What it does |
| --- | --- |
| `create` | Register a task worktree from `--repo` on its task branch and prepare it. |
| `recover` | Rebuild a bench from its remote-confirmed task branch (`--repo`, `--branch`) into empty state. |
| `lease` | Grant the bench to `--holder` and print its token once. Refreshes the shared mirror first. |
| `checkpoint` | Push the existing HEAD without force and confirm the remote has exactly that commit. |
| `release` | Free the bench. Needs a clean, checkpointed, still-confirmed worktree. |
| `status` | Read one bench, or all of them. Read-only; never migrates. |
| `run` | `bench run [flags] KEY -- COMMAND [ARGS]`: lease and run one fenced command (Linux). |
| `stop` | Fence the holder's supervised execution; `--admin` stops it without the token (local operator). |
| `setup` | Run the repository's preparation in a fenced execution (Linux). |

## Local administration

These work on local state only, as the trusted service owner, with the same `--state` and `--data`
the daemon uses.

| Command | What it does |
| --- | --- |
| `create-cold` | Register a checkout without setup. Never a fallback from a failed `create`. |
| `recover-cold` | Recover without setup. |
| `lease-repair` | A maintenance lease that skips the mirror refresh. |
| `migrate` | Upgrade the state schema explicitly. |
| `configure-host` | Record host storage settings: quota helper, free-space minimums, log budgets. |
| `host-status` | Read host storage and admission state. |
| `archive` | Freeze a released, clean, confirmed bench read-only (`--archive-grace`). |
| `plan-reap` | Print the concrete deletion plan for an archived bench. |
| `reap` | Delete exactly the approved plan (`--plan`, `--approve`) after the grace period. |
| `archive-run` | One sweep of automatic archive candidates (`--limit`, `--after-key`). |
| `history` | Run history for one bench, or all. |
| `events` | The event log of one bench, newest first; see below. |
| `inspect-log`, `adopt-log`, `reconcile-log` | Inspect, adopt or reconcile a retained run log. |
| `plan-collect`, `collect`, `resume-collect`, `cancel-collect`, `collections` | Reviewed log collection. |
| `retention-preview`, `retention-enable`, `retention-disable`, `retention-status`, `retention-run`, `retention-ack-pending` | The automatic log retention policy, off until enabled. |
| `prepare-local`, `acknowledge-local-preparation`, `local-preparation-status` | Cooperative preparation without Linux fencing. |
| `handoff` | Reviewed cross-host transfer: `offer`, `inspect-export`, `begin-export`, `continue-export`, `import`, `continue-import`. |
| `mirror-clones` | Reviewed collection of unpublished mirror clones: `inspect`, `collect`, `inspect-root-removal`, `reconcile-root-removal`, `forget`. |
| `workspace` | Grouped workspace operations; see below. |
| `version` | Print the build's version. |

`--request-id` is accepted only by `create`, `recover`, `lease`, `run` and `setup`, the operations
the daemon replays.

## Flags

The scalar commands share one flag set. Defaults that depend on the OS use Go's user directories:
the config directory for state and the cache directory for data (on Linux `~/.config` and
`~/.cache` unless the XDG variables say otherwise; on macOS `~/Library/Application Support` and
`~/Library/Caches`).

| Flag | Default | Meaning |
| --- | --- | --- |
| `--state` | `<config dir>/superbench/state` | Authoritative state, outside bench data. |
| `--data` | `<cache dir>/superbench/data` | Mirrors and checkouts. |
| `--socket` | (none) | Local benchd Unix socket; operation output uses the versioned API shape. |
| `--request-id` | (none) | Stable ID for replaying an accepted service request. |
| `--repo` | (none) | Git remote URL or absolute path. |
| `--branch` | `bench/<key>` | Task branch. |
| `--base` | `main` | Base branch. |
| `--holder` | (none) | Lease holder. |
| `--token` | `$BENCH_LEASE_TOKEN` | Lease token; prefer the environment variable. |
| `--cgroup-root` | `/sys/fs/cgroup/superbench` | Delegated Linux cgroup-v2 root for fenced execution. |
| `--checkpoint` | `true` | Checkpoint and release a successful supervised command. |
| `--admin` | `false` | Local operator: stop a supervised execution without its holder token. |
| `--offline` | `false` | Offline frozen dependency setup. |
| `--mirror-timeout` | `2m0s` | Deadline for mirror clone, validation and fetch; the socket uses the daemon's setting. |
| `--quota-helper` | `/usr/local/libexec/bench-quota` | Fixed-policy quota helper. |
| `--quota-policy` | (none) | Policy override for direct root testing and administration. |
| `--min-data-free` | `67108864` | Minimum free bytes on the data filesystem. |
| `--min-state-free` | `1048576` | Minimum free bytes on the state filesystem. |
| `--max-log-bytes` | `1048576` | Maximum captured output bytes per command. |
| `--max-logs-bytes` | `67108864` | Maximum retained and reserved run-log bytes. |
| `--max-log-files` | `4096` | Maximum retained run logs before admission stops. |
| `--archive-grace` | `168h0m0s` | Local archive retention before reviewed reap; zero explicitly waives it. |
| `--plan` | (none) | Private reviewed administrative plan JSON. |
| `--approve` | (none) | Exact `Digest` of the reviewed plan. |
| `--limit` | `100` | History, collection and events result limit (events: 1 to 1000). |
| `--before` | `0` | `events` only: list events with an ID below this; `0` is the newest. |
| `--after-key` | (none) | Archive sweep cursor from the previous report's `Next` field. |
| `--older-than` | `168h0m0s` | Minimum time since release and log seal. |
| `--metadata-older-than` | `720h0m0s` | Minimum time since prior log collection. |
| `--max-collect-bytes` | `67108864` | Maximum log bytes per automatic collection cycle. |
| `--enable-automatic` | `false` | Approve future automatic collections under the reviewed policy. |
| `--acknowledge-stopped-writers` | `false` | Operator confirms legacy log writers were stopped. |

## bench events

`bench events [--limit N] [--before ID] <key>` reads the event log of one bench from local state. It
prints `{"events":[...],"next":N,"dropped":N}`, newest first. To read the next page, pass `next` as
`--before`. An unknown key prints an empty page. State older than schema 33 is refused with an error
that names `bench migrate`.

Each event has an `id`, `key`, bench `generation`, time `at`, `kind`, the lease ID, lease generation
and holder when there is one, a small `detail` object, a `count` and `last_at`. No lease token or
file content is ever recorded. The kinds:

`history_started`, `created`, `recovered`, `setup_completed`, `ready`, `phase_changed`, `leased`,
`lease_renewed`, `stop_requested`, `released`, `checkpoint_recorded`, `checkpoint_confirmed`,
`archived`, `reclaimed`, `reaped`, `archive_refused`.

- History starts at the upgrade that adds the event log (state schema 33). Each bench that already existed gets one
  `history_started` event at the upgrade, so nothing earlier is implied.
- Identical consecutive archive refusals for one bench fold into one row, with `count` and `last_at`.
  A different reason, or a success, starts a new row; refusals fold only when the reason text is
  identical.
- A bench keeps at most 10 000 events. The oldest are dropped first, including `history_started` and
  `created`, and `dropped` counts them.
- Setup failures are in setup receipts and run history, not here.

## bench attach

```sh
bench attach --socket PATH --principal P [--public-key FILE] --identity FILE KEY
bench attach --remote HOST:PORT --known-hosts FILE [--oidc | --id-token-file FILE] --identity FILE KEY
```

`attach` shows a bench's [live terminal](/concepts/live-terminal/) in your own terminal. It is
watch-only: the host discards anything you type and refuses a terminal. Leave with Ctrl-C (`~.`
does not work, because no terminal is allocated).

It first gets a watcher certificate the way `bench workspace remote-credential` does. On the host,
`--socket` and `--principal` ask `benchd` through the socket, with the public key from `--public-key`
(default: `--identity` plus `.pub`). From another machine, `--remote` names the SSH door, and
`--known-hosts` and `--identity` are required, with `--oidc` (an ID token on standard input) or
`--id-token-file` for a host that signs viewers in through an issuer. Then it runs the stock `ssh`
on the subsystem `superbench-attach` with no standard input, trusting only the host key from the
credential, offering the watcher's key and certificate with agent keys and connection sharing
(`ControlMaster`) turned off, in batch mode. `IdentityFile` lines in your ssh config may still be
offered. `--identity` must be a private key file with no group or
other access.

Falling behind the output ends the session with `superbench: you fell behind; attach again`, and
`attach` exits 1. An attach session is audited as kind `attach` in `remote-status` and counts
against the bench's 8 watcher sessions.

## bench web-login

```sh
bench web-login --door HOST:PORT --identity FILE --known-hosts FILE [--open]
```

`web-login` gets a one-time sign-in link for SuperBench web with a key in the operator key
list, for hosts where web is on. It runs the stock `ssh` as the user `credential` against the SSH
door at `--door`, with `--identity` (the private key, never a `.pub`), and checks the host key
against `--known-hosts`. All three are required. It prints the link: `WEB_PUBLIC_URL/key-login#CODE`
when the host sets `web_public_url`, otherwise `https://WEB_ADDRESS/key-login#CODE` (plain `http`
only for a loopback web address without TLS files). With `--open` it also opens the
link in the browser (`open` on macOS, `xdg-open` elsewhere).

- The code works once, within 60 seconds. It is in the link's fragment, so it does not reach server
  logs or the `Referer` header.
- The web session that opens carries only read grants: the same ones the key watches with over SSH,
  meaning its own key-list read grants and the operator's read grants for its principal. A write
  grant is never carried. A key with no read grant gets no link (`forbidden`).
- One principal gets at most 10 links a minute; past that the door answers `rate_limited`.
- With web off the door answers `web_off`.

## bench workspace

`bench workspace OP [flags] [key]` runs grouped operations. `--socket` selects the v2 API on the
daemon; without it, the command uses local state. The client never retries on its own or falls back
to v1.

Operations: `create`, `recover`, `lease`, `setup`, `run`, `checkpoint`, `release`, `stop`,
`stop_admin`, `discard`, `discard_admin`, `archive`, `reclaim`, `status`, `host_status`, `plan-reap`, `reap`, the local root-only
`renew_admin`, and the reviewed local procedures `inspect-history`, `reconcile-history`, `inspect-initialization`,
`claim-initialization`, `continue-initialization`, `inspect-transfer`, `begin-transfer`,
`continue-transfer`, `inspect-missing-transfer`, `begin-missing-transfer`,
`continue-missing-transfer`, `inspect-root-removal` and `reconcile-root-removal`.

| Flag | Meaning |
| --- | --- |
| `--repositories` | File containing the canonical repositories JSON array. |
| `--checkpoint-repository` | Logical checkpoint coordinator member. |
| `--source` | File containing the exact recovery source JSON object. |
| `--repository-name` | Selected member; omitted, `run` uses the root and `setup` uses all members. |
| `--holder` | Workspace-wide lease holder. |
| `--token` | Holder token; ordinary operations accept `BENCH_LEASE_TOKEN`. |
| `--request-id` | Reuse this growth request ID after an interrupted reply. |
| `--socket` | benchd Unix socket; uses v2 only. |
| `--initialize` | Warm initialization is mandatory (default `true`). |
| `--checkpoint` | Checkpoint and release a successful payload (default `true`). |
| `--quota-bytes` | One total workspace budget, bounded by host policy. |
| `--offline` | Offline frozen setup. |
| `--archive-grace` | Local archive grace; zero explicitly waives retention (default `168h0m0s`). |
| `--plan` | Concrete reviewed local administration manifest file. |
| `--approve` | Exact reviewed plan `Digest`. |
| `--repair-id` | Explicit local initialization repair identity. |
| `--rerun-once` | Review uncertain once hooks for these comma-separated members. |
| `--transfer-id` | Explicit reviewed local transfer identity. |
| `--target` | Fresh destination key for reviewed local transfer. |
| `--disposition-id` | Fresh identity for explicit current empty-directory removal. |
| `--cgroup-root` | Delegated local cgroup root (default `/sys/fs/cgroup/superbench`). |
| `--mirror-timeout` | Local managed git deadline (default `2m0s`). |
| `--state`, `--data` | Local state and data, with the same defaults as above. |

### Remote access operations

`remote-credential`, `remote-status`, `remote-grant`, `remote-watch` and `remote-policy` talk to the
daemon's `/v2/remote/*` routes and need `--socket`, except `remote-credential --remote`, which asks the
SSH door; see [Remote access](/concepts/remote-access/).

```sh
bench workspace remote-credential --socket SOCKET --public-key FILE [--certificate-out FILE] [--token TOKEN] KEY
bench workspace remote-status --socket SOCKET [KEY]
bench workspace remote-grant --socket SOCKET add --principal P [--expires 8h] (--scope SCOPE | KEY)
bench workspace remote-grant --socket SOCKET list [--principal P] [KEY]
bench workspace remote-grant --socket SOCKET remove GRANT_ID
bench workspace remote-watch --socket SOCKET --principal P --public-key FILE [--certificate-out FILE] KEY
bench workspace remote-policy --socket SOCKET show|reload
bench workspace remote-credential --remote HOST:PORT --identity FILE --known-hosts FILE [--mode read|write] [--id-token-file FILE|-] [--certificate-out FILE] KEY
```

`remote-credential` takes the lease token from `--token` or `BENCH_LEASE_TOKEN`, writes the
certificate to `--certificate-out` (mode 0644) when given, and prints the certificate, address and
host key as JSON. `remote-status` prints the listener, the live remote executions and the audit; each
session row names its `access`, `grant_id` and `principal`. While `web` or `web_relay` is on it also
lists the open web sessions (`web_sessions`): `principal`, `method`, `source`, `via` (`socket` or
`relay:<name>`) and `started_at`, never a handle.

`remote-grant add` takes a principal and either `--scope` (`bench:ID`, `label:KEY=VALUE` or `host`)
or a workspace key, never both. `host` is read access to every bench on the host, now and later, plus
the host's totals; only an operator may add it, and a coordinator asking for it is refused
`forbidden`. For example, to let a person who signs in through an issuer named `accounts` see the
whole host: `remote-grant add --principal accounts:SUB --scope host`. `--expires` is a duration, so `8h` expires eight hours from now; without it
the grant never expires, which only an operator may ask for. `remove` takes the grant ID. While
`remote_watchers` is off, all three `remote-grant` verbs and `remote-watch` answer `watchers_off`. `remote-watch`
asks for a 15-minute read-only certificate for one principal on one workspace under a grant that
covers it, takes no lease token, and accepts an `ssh-ed25519` or `ecdsa-sha2-nistp256` key.

`remote-policy show` prints the remote policy in force: the `remote_keys` and `remote_watchers`
switches, the coordinators and each listed key by name, principal and fingerprint with its grants
and their IDs. `remote-policy reload` re-reads `/etc/superbench/remote-policy.json` and applies it
without a restart, cutting what the new list no longer covers; a file that is refused keeps the
running policy. Both are for an operator and answer `policy_off` only while `remote_watchers`,
`remote_keys` and `remote_oidc` are all off.

`remote-credential --remote` is for a key in the operator key list, or, with `--id-token-file`, any key and an OIDC token, from a machine with no access to
the socket. It runs the stock `ssh` as the user `credential` with `--identity` (the private key,
never a `.pub`), checks the host key against `--known-hosts` (required), asks for `--mode` `read`
(the default, a watcher certificate) or `write` (a writer certificate, with the lease held for the
key's principal), writes the certificate to `--certificate-out` (default: the identity file name
plus `-cert.pub`, mode 0644) and prints the reply as JSON. It cannot be combined with `--socket`,
`--public-key` or `--token`.

With `--id-token-file` (a file not readable by group or others, or `-` for standard input) it asks
for the same certificate with an OIDC token, as `oidc read|write KEY`, and works for a key that is
not in the key list; see [OIDC issuers](/concepts/remote-access/#oidc-issuers).

`create` and `recover` take `--label key=value`, repeatable up to 8 times. Labels are set once and
never change; a label grant can then cover every workspace that carries one.

### A stopped lease that cannot release

A run can stop with files the checkpoint refuses, such as untracked files in a member.
`release` then returns `409 conflict` ("workspace has uncommitted or untracked files; commit or
remove them before checkpoint or release: PATH, PATH and N more", naming up to five offending paths
relative to the workspace root), and the stopped owner cannot run again: a stop revokes its launch
authority for good. Over the socket, no root needed:

```sh
bench workspace stop_admin --socket SOCKET KEY      # fences the run; the lease stays held and stopped
bench workspace discard_admin --socket SOCKET KEY   # back to the last checkpoint; the changes are kept
BENCH_LEASE_TOKEN=TOKEN bench workspace release --socket SOCKET KEY
```

`discard_admin` keeps what it removes under the state's `workspace-discards/KEY/ID/` and prints its
`id`; see [Discard](/api/discard/). The holder can do the same with its own token:
`BENCH_LEASE_TOKEN=TOKEN bench workspace discard --socket SOCKET KEY`.

A stray entry at the workspace root, outside every member, is not discarded. For that, and for work
that must be committed rather than thrown away, root's local `renew_admin` remains:

```sh
bench workspace stop_admin --socket SOCKET KEY   # fences the run; the lease stays held and stopped
bench workspace renew_admin --state STATE --data DATA \
  --cgroup-root CGROUP_ROOT --mirror-timeout TIMEOUT KEY   # prints grant_token and root_path
export BENCH_LEASE_TOKEN=NEW_TOKEN               # the grant_token renew_admin printed
bench workspace run --socket SOCKET --holder HOLDER KEY -- COMMAND
bench workspace release --socket SOCKET KEY      # only if the lease is still held
bench workspace reclaim --socket SOCKET KEY      # optional, for a Fresh workspace
```

`renew_admin` is a local verb, not a socket call: it opens state directly, so it has no `--socket`.
Without `--state` and `--data` it uses the CLI's own defaults under the caller's config and cache
directories, not the daemon's. Pass the same `--state`, `--data`, `--cgroup-root` and
`--mirror-timeout` that `benchd` runs with; on a packaged host the state is
`/var/lib/superbench/state` (see [Files and paths](/reference/files-and-paths/)) and the data root is
the one the storage policy names. A refusal of `unknown workspace` means there is no workspace for
`KEY` in the state it read: usually the wrong `--state`, otherwise a mistyped key.

`renew_admin` issues a new token, with fresh launch authority, to the same holder. It takes no flags
beyond `--state`, `--data`, `--cgroup-root` and `--mirror-timeout`, and it refuses with a fixed message
unless the caller's real and effective user IDs are 0, the workspace is ready with no archive,
transfer, initialization repair or pending checkpoint, its owner was stopped and its run is stopped,
and no daemon operation is active on it. The old token stays stopped and is refused afterwards.
`COMMAND` is the fix: commit the files or remove them. `run` checkpoints and releases on exit zero by
default; otherwise `checkpoint` and `release` with the new token finish the job. The other verbs here
go through the daemon with `--socket`; run locally instead, they need the same `--state` and `--data`.
