---
title: Remote access
description: An opt-in SSH door onto one bench. The lease holder writes; read-only watchers need a grant. Off by default, certificate-only, sessions cut with the lease or the grant. Not isolation of untrusted code.
status: wet paint
---

Remote access lets the holder of a lease reach that one bench over SSH from another machine on the
fleet network. It is **off by default**, and while it is off `benchd` opens no TCP listener at all.
It is an experimental addition, built for trusted callers on trusted repositories, and it is **not
isolation of untrusted code**.

## Turning it on

These settings in `/etc/superbench/activation.json` (see the pilot installation guide for the whole
file) turn on the door; `remote_watchers` and `remote_keys` are further switches below:

| Setting | Meaning |
| --- | --- |
| `remote_access` | `true` starts the fleet listener. It requires `fresh_payload`, and the file is refused without it. |
| `remote_fleet_address` | The one address the listener binds, as an IP and port in the string form `"ADDRESS:PORT"`. A wildcard address, a zero port or a zone is refused. It is required with `remote_access` and refused without it. |

With remote access on, `benchd` checks four requirements at start, before it opens the CA, the
host key or the listener, and **exits** if one is missing, naming it:

- a kernel with `mount_setattr` (Linux 5.12 or later), which `benchd` probes;
- a `/var/tmp` that is a directory, not a symlink;
- a `/dev/shm` that exists as a directory;
- a data root and a state root that are not `/tmp`, `/var/tmp` or `/dev/shm` and not under one of
  them, compared by path.

Each session mounts its own tmpfs over those three directories, which is why. The fleet address
does not have to exist when `benchd` starts: it starts and listens on that exact address even
before the tailnet brings it up, and accepts connections from the moment the address arrives. Any
other remote-access failure at start, such as an address already in use, also **stops `benchd`**:
it does not start without the door it was told to open.

The release that adds remote access also adds state schema 31, and the one that adds watchers adds
schema 32. An activated `benchd` never migrates. So **every activated host must migrate on each of
these upgrades, whether or not remote access or watchers will be turned on**: with the unit stopped, run `bench migrate --state <state> --data <data>` as the
service account, then start it. Without that step an activated `benchd` refuses to start. The
upgrade is one-way once the new `benchd` has started on schema 31, unless the state backup taken
before it is restored. The pilot installation guide has the steps.

## Certificates

`benchd` keeps its own certificate authority. Nothing else signs a door certificate.

- A **writer certificate** lasts 30 minutes. Its principal is `b-<bench id>`, where the bench id is
  the workspace's id, and it carries the extension `superbench-lease@superbench.dev`, which names
  the lease ID and generation it was issued for.
- Only an operator on the Unix socket can ask for one this way (a listed key asks the door instead; see Key list below), with `POST /v2/remote/credentials` or
  `bench workspace remote-credential`, presenting the lease token and the public key to certify.
  The caller keeps the private key. The key must be a bare `ssh-ed25519` or `ecdsa-sha2-nistp256`
  key, not one of `benchd`'s own; an ed25519 key that is not a valid point, or has small order
  (signatures under it can be forged without a private key), is refused.
- A **renewal** is the same request over the socket. It extends connections that are already open.
- A certificate stops working when its lease generation changes, when the lease ends, and after a
  restart of `benchd`: certificates are refused after a restart and must be asked for again.

```sh
bench workspace remote-credential --socket /run/superbench/benchd.sock \
  --public-key ./agent_ed25519.pub --certificate-out ./agent_ed25519-cert.pub fix-login
```

The reply also carries the address, the host key and its fingerprint, and `working_directory`, the
absolute path every session starts in. Pin the host key; do not accept it on first use.

## What a session can do

The door accepts certificates and nothing else: no passwords, no keys without a certificate. A
session may:

- run a command (`exec`);
- open a shell with a PTY;
- use SFTP, served by `bench-sftp`, an installed helper at `/usr/local/libexec/bench-sftp`.

```sh
ssh -i ./agent_ed25519 -o CertificateFile=./agent_ed25519-cert.pub \
  -o UserKnownHostsFile=./bench_known_hosts -p PORT b-<bench id>@ADDRESS 'git status'
```

Refused: port forwarding of every kind, agent forwarding, X11, and any subsystem other than SFTP.

Each session runs in its own private mount namespace that shows only its bench, a PID namespace
with a private `/proc`, an IPC namespace and private `/tmp`, `/var/tmp` and `/dev/shm`. A
seccomp filter denies creating user namespaces. This keeps one remote caller from wandering into
another bench by accident. It is a boundary for trusted callers; it is not isolation of untrusted
code.

## Sessions are the lease's remote execution

A live remote session is recorded as the lease's remote execution, the way a supervised run is its
local one. So `checkpoint`, `release`, `stop` and `stop_admin` fence the sessions first: they are
cut, and their leftover processes are killed, before the operation goes on. A holder cannot keep a
shell open across a release.

## Egress

A writer's session has the same network access a supervised run has, and supervised runs have no
network isolation today. A watcher's session has no network (see Watchers below). Remote access adds a way in; it does not add or remove any restriction on what the
bench can reach.

## Audit and status

`benchd` records each certificate issued and each session opened and closed: key, bench, source
address, the kind of session, the command name, bytes in and out, and why it ended.

```sh
bench workspace remote-status --socket /run/superbench/benchd.sock [key]
```

prints the listener address and host key fingerprint, the live remote executions, and those audit
rows, for one key or for all of them.

## Watchers

A **watcher** looks at a bench without holding its lease. It can run commands such as `git log`,
`ls` and `cat`, open a shell and read over SFTP, and it cannot write: the session is read-only at
the kernel, so a write fails whatever the command is. It also has no network, so it cannot ask a
service on the host to write for it. It is for a person or a tool that needs to see
what an agent is doing, not for changing it.

### Turning it on

Watchers are off by default. Set `remote_watchers` to `true` in `/etc/superbench/activation.json`;
it requires `remote_access`, and the file is refused without it. With it off, the grant and watch
routes answer `watchers_off`, no certificate is issued and no policy file is read.
Watchers also need state schema 32, so migrate before the first start of the new release (see the
pilot installation guide).

Watchers need the data root reachable at one place only. No other mount may show the data root, or
part of it, outside its own path: not a bind mount of it or of a directory above it, not the same
volume mounted twice, not an ostree host's `/sysroot`. A watcher runs as the payload account, which
owns every bench, so through such a mount it could write its bench and read every other one. With
`remote_watchers` on, `benchd` checks its mount table at start; if it finds such a mount, or cannot
read the table, it serves writers but no watcher, the grant and watch routes answer
`watchers_off`, and one log line names the mount.

Two limits of that check, which are host requirements too. It runs only at start: a bind or mount
made later reaches every later watcher session, so after changing mounts, restart `benchd`. And it
compares device numbers, so it does not detect a view of the data under another device: a bindfs or
other FUSE mount, an overlayfs with the data root or a directory above it in a layer, an NFS or
virtiofs re-export of it, or a loop or snapshot mount of its volume. Do not make one.

### Grants

Nobody watches without a **grant**: a record that a principal may read some benches. A grant has:

- a **principal**, the name of who watches, such as `agentpod:usr_1` or an email address (1 to 128
  characters, starting with a letter or digit and otherwise using only letters, digits and `._@:+-`);
- a **scope**, either `bench:<id>` for one workspace, or `label:<key>=<value>` for every workspace
  that carries that label (see Labels below). On the command line, naming a workspace key instead
  of a scope means `bench:` of that workspace;
- a **mode**, which is `read`. A `write` grant is refused;
- an **expiry**, a whole-second UTC time. An operator grant may have none.

Two kinds of caller may add one, always over the Unix socket:

- an **operator** (a uid in `BENCHD_OPERATOR_UIDS`): any grant, with or without an expiry, and may
  list and remove any grant. An operator's grant stays after that uid leaves
  `BENCHD_OPERATOR_UIDS`; remove it with `remote-grant remove`;
- a **suite coordinator**, named in the ceiling file below: only within its ceiling, always with an
  expiry no later than its `max_grant_hours`, and it sees and removes only the grants it made.

```sh
bench workspace remote-grant --socket /run/superbench/benchd.sock add \
  --principal alice@example.com --expires 8h fix-login
bench workspace remote-grant --socket /run/superbench/benchd.sock list [--principal P] [KEY]
bench workspace remote-grant --socket /run/superbench/benchd.sock remove GRANT_ID
```

`--expires` is a duration counted from now. Adding a grant needs no lease. While `remote_watchers` is off, both the grant routes and the watch
route answer `404 watchers_off`, so no grant can be added until it is on.

### Labels

A workspace may carry up to 8 **labels**, set when it is created or recovered with `--label
key=value` (repeatable). Labels are immutable: a later create or recover of the same workspace with
other labels keeps the stored ones. A label key is lowercase, starts with a letter, uses only `a-z`, digits and `_.-`, and has at most
32 characters; a value starts with a letter or digit, uses letters, digits and `_.:-`, and has at most
128 characters.

A label grant covers every workspace with that label, now and later. The same-creator rule binds every
coordinator grant, label or bench scope: the coordinator must itself have set the labels it grants
on. No operator grant has such a rule, and an operator's label grant covers any workspace with the label, one re-created
under the same label included.

### The coordinator ceiling file

A suite coordinator is a uid on the socket that the root-owned file `/etc/superbench/remote-policy.json`
names, with the label selectors it may grant within. `benchd` reads it at start, and again on `remote-policy reload` (see Key list below), only when
`remote_watchers` or `remote_keys` is on; a missing file means no coordinators. A grant outside the ceiling is
refused with `forbidden`. A suite node whose uid is an operator and has no entry in the file grants
as an operator, outside any ceiling, so give every coordinator an entry. A ceiling bounds which
workspaces a coordinator may grant on, not where their contents came from: a coordinator that is
also an operator can `recover` another workspace's checkpoint under its own labels and then grant on
it.

Coordinator grants bind by the coordinator's **name** in this file. Renaming a coordinator, or
changing its uid, re-scopes its label grants, and a grant made under the old name stops covering
anything it did before. A bench-scope grant made by a coordinator fails closed the same way: it
stops covering once its coordinator no longer matches. An operator's grants do not depend on the
file. The pilot installation guide has the file format.

### Certificates and sessions

`remote-watch` asks for a **watcher certificate** for one workspace and one principal, under the
grant that covers them:

```sh
bench workspace remote-watch --socket /run/superbench/benchd.sock \
  --principal alice@example.com --public-key ./watch_ed25519.pub \
  --certificate-out ./watch_ed25519-cert.pub fix-login
```

The public key may be `ssh-ed25519` or `ecdsa-sha2-nistp256`. The certificate lasts **15 minutes**,
backdated one minute for clock skew, and names the grant. Only an operator, or a coordinator under its own grants, may ask. The reply carries the address, the host
key, `grant_id`, `grant_expires_at` and `working_directory`. Asking again with the same key renews
connections that are already open, for as long as the grant stands. The new certificate names the
longest-lived grant that covers the workspace now; a connection opened under another grant is not
renewed by it and ends with its own certificate, so reconnect with the new one. No lease token is needed and none
is looked at.

```sh
ssh -i ./watch_ed25519 -o CertificateFile=./watch_ed25519-cert.pub \
  -o UserKnownHostsFile=./bench_known_hosts -p PORT b-<bench id>@ADDRESS 'git log --oneline -5'
```

A watcher session is the writer session with one fixed difference: its bench is mounted read-only.
`scp` is refused and SFTP writes, renames and directory creation are refused. Its home and
temporary directory are a private `/tmp`, and git runs with `GIT_OPTIONAL_LOCKS=0` so that
`git status` does not try to write. A watcher never sees another bench.

A watcher's session has its own network namespace with only loopback up. It reaches no service
that listens on the host's loopback or on an abstract Unix socket: not another bench's, and not a
writer's on the same bench, which could otherwise write for it. A read-only mount alone does not
stop a connection to a Unix socket that has a file, so a watcher's session cannot create one that
could: its seccomp filter refuses `socket` with `AF_UNIX` or `AF_VSOCK` (vsock ignores the network
namespace), and allows `socketpair` only for an `AF_UNIX` stream pair, which cannot be pointed at a
name. So it reaches no socket file, stream or datagram, neither one an agent's process created in
the bench nor a host service's under `/run` or `/dev/log`. Pipes, stream socketpairs, the session's
own SSH channel and SFTP are unaffected.

**A watcher sees the whole workspace root, not only the checked-out files.** That includes the
runtime homes and any file the agent left there. Grant watching only to people who may read all of
it.

At most 8 watcher sessions are open per bench, counted separately from writer sessions.

### What cuts a watcher

These end a watcher's open sessions, each within about a second:

- the grant is removed, or expires;
- a coordinator's ceiling no longer covers the bench (a narrowed ceiling takes effect at the next
  `remote-policy reload`, or when `benchd` next starts: the file is not watched);
- the workspace is archived;
- the workspace is reclaimed, including idle reclaim;
- the workspace is transferred;
- the certificate expires;
- the workspace is in any other state that is not watchable (not ready, a pending transfer or an
  initialization repair);
- `benchd` stops or restarts, which ends every watcher.

These do **not** cut a watcher: `release`, `stop` and `stop_admin`. The lease is not what a watcher
holds.

### Status and audit

`bench workspace remote-status` shows each session with `access` (`read` or `write`), `grant_id` and
`principal`, so an audit row says who watched and under which grant. For a writer, `access` is
`write` and the other two are empty. Certificates carry no secret; principals and grant IDs are
public.

## Key list

The key list lets a remote caller get a certificate **without access to the Unix socket**. The
operator names the caller's public key in the policy file, and the key asks the SSH door for its own
certificate. It is **off by default**.

### Turning it on

Set `remote_keys` to `true` in `/etc/superbench/activation.json`; it requires `remote_access`, and
the file is refused without it. It needs no schema change and no `bench migrate`. With it off, the
`credential` user is refused, `keys` entries are ignored and no key can get a certificate.

`remote_keys` alone serves **write** requests. A **read** request (a watcher certificate) also needs
`remote_watchers`: without it the door answers `watchers_off`. Both switches read the same policy
file.

### The `keys` entries

`/etc/superbench/remote-policy.json` (root:root, mode 0644, the file the coordinator ceiling uses)
takes an optional `keys` array beside `coordinators`:

```json
{
  "version": "superbench.remote-policy.v1",
  "coordinators": [],
  "keys": [
    {
      "name": "alice-laptop",
      "principal": "alice",
      "public_key": "ssh-ed25519 AAAA... alice@laptop",
      "grants": [
        {"mode": "read", "scope": "label:team=web"},
        {"mode": "write", "scope": "bench:0123456789abcdef0123456789abcdef"}
      ]
    }
  ]
}
```

- `name` is lowercase letters, digits and `-`, starting with a letter, up to 32 characters, and
  unique. `principal` follows the watcher grant rules above. `public_key` is one bare `ssh-ed25519`
  or `ecdsa-sha2-nistp256` public key line (a trailing comment is dropped), and no two entries may
  share a key. At most 128 keys.
- `grants` is optional, at most 32 per key. Each is `{"mode": "read" | "write", "scope": ...}` with
  the scope forms of a watcher grant, `bench:<id>` or `label:<key>=<value>`. A key with no grants is
  certified for nothing. A key-list grant never expires and covers any workspace carrying the label,
  as an operator's label grant does.
- A key with a `write` grant needs a principal that is also a valid lease holder name, which allows
  only `A-Za-z0-9_.:/-` (starting with a letter or digit). The file is refused otherwise: a
  principal with `@` or `+` can have read grants only.
- Unknown fields, duplicate names and a malformed entry refuse the whole file, and a refused file
  keeps the policy that is running.

A key may use **its own** key-list grants, and the operator's socket grants for its own principal
(`remote-grant add --principal alice`). It never uses a coordinator's grants.

Principals are free text: nothing ties `alice` to a person. The operator must not give a key the
principal of a suite coordinator or of a lease holder it does not mean, because a key whose
principal is the lease's holder can write to that lease's bench.

### Asking for a certificate

A listed key connects to the SSH door as the user `credential`, with that key and no certificate,
and runs exactly one command, `read KEY` or `write KEY`, where `KEY` is the workspace key. The door
answers with a JSON reply on stdout and closes. The `credential` user has no shell, no SFTP and
reaches no bench; at most 8 such connections are open at once and each lasts at most 30 seconds.
Those are the only bounds: there is **no per-key rate limit**, so a listed key can ask again as often
as it can connect. Every issued certificate writes an audit row (see `remote-status`); refused
requests are not audited.

- **read** gives a watcher certificate, as `remote-watch` does, under one of the key's read grants.
  It needs `remote_watchers`.
- **write** gives a writer certificate, and needs the workspace's **lease held with the key's
  principal as its holder**, and one of the key's write grants covering the workspace. The door
  checks the holder first: asking to write without the lease held for that principal answers
  `not_holder`, even for a key that has no write grant, and only then `forbidden`.

**Only the key that authenticated is certified.** The door certifies that public key and no other;
there is no way to ask for a certificate for a different key. The certificate lasts 30 minutes for a
writer and 15 for a watcher, backdated one minute for clock skew, and names its grant and
principal. The reply carries the certificate, `user` (the bench's SSH user), the address, the host
key and fingerprint, `mode`, `principal`, `grant_id`, `valid_before` and `working_directory`.
Renew by asking again with the same key before `valid_before`: that extends connections that are
already open, as a renewal over the socket does. A listed writer's certificate also stops when the
lease ends or changes generation, when its grant stops covering the workspace, or when the key
is removed.

With plain `ssh` and `jq`, pinning the host key in a `known_hosts` file first (for a port other than
22 the line starts `[ADDRESS]:PORT`):

```sh
ssh -o BatchMode=yes -o IdentitiesOnly=yes -o UserKnownHostsFile=./bench_known_hosts \
  -i ./alice_ed25519 -p PORT credential@ADDRESS read fix-login > reply.json
jq -r .result.certificate reply.json > ./alice_ed25519-cert.pub
ssh -i ./alice_ed25519 -o CertificateFile=./alice_ed25519-cert.pub \
  -o UserKnownHostsFile=./bench_known_hosts -p PORT "$(jq -r .result.user reply.json)@ADDRESS" 'git log --oneline -5'
```

A refusal is a reply with `"ok": false` and an `error` with a `code`: `forbidden` (key not listed,
or no grant covers the workspace), `not_holder`, `watchers_off`, `workspace_not_found`, `conflict`
(the workspace is not usable for remote access), `invalid_request` or `unavailable`.

The same request with the `bench` client, which runs the stock `ssh` itself and writes the
certificate next to the key (`--certificate-out` changes where):

```sh
bench workspace remote-credential --remote ADDRESS:PORT --identity ./alice_ed25519 \
  --known-hosts ./bench_known_hosts --mode write fix-login
```

`--mode` is `read` (the default) or `write`. `--remote` cannot be combined with `--socket`,
`--public-key` or `--token`, and `--known-hosts` is required: `ssh` checks the host key.

### Changing the list: `remote-policy`

```sh
bench workspace remote-policy --socket /run/superbench/benchd.sock show
bench workspace remote-policy --socket /run/superbench/benchd.sock reload
```

Both are for an operator on the socket (never a uid the file names as a coordinator) and answer
`policy_off` while both `remote_watchers` and `remote_keys` are off. `show` prints the switches, the
coordinators and each key by name, principal and fingerprint (never the key itself) with its grants
and their IDs. `reload` re-reads the file under the same checks as at start and, if it is refused,
keeps the policy that is running and says why. Key-list grants are not in `remote-grant list` and
cannot be removed over the socket: the file owns them.

A reload applies at once to new requests, and the sweep that runs about every second cuts what the
new list no longer covers:

- A removed key, or one whose name, key, principal or a grant changed, loses the grants it had: its
  **watcher and writer sessions** are cut, its certificates stop admitting, and the door refuses it.
  An unchanged entry keeps its grants and sessions.
- A removed writer's **leftover processes** (anything it detached from its session) are not killed by
  the cut. They end at `release` or `stop`, which fence the lease's remote
  execution.
- A coordinator's changed ceiling or removed entry takes effect the same way, with no restart.

**Edit the file in place; never move it away before a reload.** A reload while
`/etc/superbench/remote-policy.json` is missing is not refused: a missing file means an empty
policy, so the reload succeeds, drops every coordinator and every key, and the next sweep cuts their
sessions and certificates. To remove the file's contents on purpose, write an empty policy
(`{"version": "superbench.remote-policy.v1", "coordinators": []}`) rather than deleting the file; to change it, replace it atomically with a
complete file.

Removing a key cuts only the certificates issued **under that key's key-list grants**. An operator's
socket watch never uses a key-list grant, so an operator who wants a watcher must have an operator
grant (`remote-grant add`), and a watcher certificate issued under an operator grant lives until that
grant is removed or its certificate expires, whatever happens to the key. To cut everything for a
person, remove the key and the operator grants for the principal.

## Known limits

These are documented follow-ups, not built:

- A supervised run shares the host's process view, so it can still reach a live session's bench
  through `/proc` and ptrace. The reverse direction is closed; this one is not.
- A writer's session and every supervised run share abstract Unix sockets and loopback networking
  with the payload account's other processes on the host. A watcher's session does not: it has its
  own network namespace and no Unix socket that can reach a name. A writer is not kept from a Unix socket
  file it can open, such as one under `/run`.
- There is no per-bench connection cap, no per-source limit before authentication and no rate
  limiting. The listener serves the fleet address only; these are needed before a public one.
- Session limits are not configurable yet. A bench takes at most 8 writer sessions at once, a fixed
  number, and at most 8 watcher sessions, counted separately, and a session has no wall-clock limit. Only the certificate bounds a connection (30 minutes for a
  writer, 15 for a watcher), and renewal extends it: without bound for a writer, and for a watcher
  only while its grant stands.
- The host key fingerprint is printed by `bench workspace remote-status` and returned with each
  certificate, not by `bench host-status`.
- Renewal is a new request, on the Unix socket or, for a listed key, to the door; there is no renew
  request on an open session's SSH connection.

## Not built yet

OIDC authentication, the public listener, and the harness wiring that asks for certificates
automatically. A suite coordinator can ask through its node; the harness wiring ships in its own
release. A caller without access to the Unix socket needs a key in the operator key list: there is
no other way in from the network. A writer certificate over the socket needs the lease token. A
watcher certificate over the socket is issued only to an operator or a suite coordinator: a
coordinator only under grants it made, and a uid in `--reader-uids` (which stays local-only status)
cannot watch. `remote_access_public` and an `issuers` entry in the policy file are refused as
unknown.
