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
file) turn on the door; `remote_watchers`, `remote_keys` and `remote_oidc` are further switches below:

| Setting | Meaning |
| --- | --- |
| `remote_access` | `true` starts the fleet listener. It requires `fresh_payload`, and the file is refused without it. |
| `remote_fleet_address` | The one address the listener binds, as an IP and port in the string form `"ADDRESS:PORT"`. A wildcard address, a zero port or a zone is refused. It is required with `remote_access` and refused without it. |
| `remote_access_public` | `true` starts a second, public listener beside the fleet one ([Public listener](#public-listener)). It requires `remote_access` and `remote_public_address`. |
| `remote_public_address` | The public listener's address, in the same `"ADDRESS:PORT"` form and with the same rules as the fleet address: a specific IP, never a wildcard, a nonzero port, no zone. It must differ from the fleet address, including that address in its IPv4-mapped form. It is required with `remote_access_public` and refused without it. |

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

Refused: port forwarding of every kind, agent forwarding, X11, any subsystem other than SFTP, and
every environment variable except the four that name who a writer's commits are by.

A bench's checkout outlives its holders, so a git identity in its config names whoever set it
first. A writer's client sends its own instead, and git prefers it to the checkout's config:

```sh
GIT_AUTHOR_NAME='Fix Agent' GIT_AUTHOR_EMAIL=fix-agent@agents.example \
GIT_COMMITTER_NAME='Fix Agent' GIT_COMMITTER_EMAIL=fix-agent@agents.example \
  ssh -o SendEnv=GIT_AUTHOR_NAME -o SendEnv=GIT_AUTHOR_EMAIL \
  -o SendEnv=GIT_COMMITTER_NAME -o SendEnv=GIT_COMMITTER_EMAIL ... 'git commit'
```

Each is optional, sent once, before the session starts, and at most 256 bytes of printable text
with no `<`, `>` or surrounding space. A shell or exec gets them; SFTP and watchers get none.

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

A watcher also sees the bench's [live terminal](/concepts/live-terminal/): in SuperBench web, or
from its own machine with [`bench attach`](/reference/bench/#bench-attach). That is the output of
the writer's sessions and of supervised runs, copied read-only. A watcher's keyboard has no path to
the bench. An attach session is audited like the others, with the kind `attach`, and counts against
the 8 watcher sessions a bench takes.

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
and runs exactly one command, `read KEY` or `write KEY` (or, with `remote_oidc`, `oidc read|write KEY`; see [OIDC issuers](#oidc-issuers)), where `KEY` is the workspace key. The door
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
`policy_off` only while `remote_watchers`, `remote_keys` and `remote_oidc` are all off. `show` prints the switches, the
coordinators, each key by name, principal and fingerprint (never the key itself) with its grants
and their IDs, and under `relays` each relay entry by name and fingerprint, in file order. `reload` re-reads the file under the same checks as at start and, if it is refused,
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

## OIDC issuers

OIDC issuers let a caller with **no listed key and no socket access** get a certificate by
presenting a short-lived signed token (a JWT) from an identity provider the operator trusts. It is
**off by default**, and **nothing is trusted by default**: each issuer is one entry the operator
writes, and an identity provider the file does not name is refused. An organisation's own identity
provider, for example the suite's account service, is just one such issuer; benchd knows nothing
about any provider and needs none.

### Turning it on

Set `remote_oidc` to `true` in `/etc/superbench/activation.json`; it requires `remote_access`, and
the file is refused without it. It needs no schema change and no `bench migrate`. benchd then reads
`/etc/superbench/remote-policy.json` (same checks as for the key list) and the optional `issuers`
array in it. A **read** request also needs `remote_watchers`: without it the door answers
`watchers_off`, before the token is spent. With `remote_oidc` off, `issuers` is parsed, so a
malformed entry still refuses the file, but it is never consulted: no key set is fetched and an
unlisted key is refused at authentication exactly as before. With `remote_oidc` on and no `issuers`
entry, the door answers `oidc_off`.

### The `issuers` entries

```json
{
  "version": "superbench.remote-policy.v1",
  "coordinators": [],
  "issuers": [
    {"name": "idp", "issuer": "https://id.example.com",
     "audience": "https://h-0f3a9c.hosts.example",
     "jwks_uri": "https://id.example.com/keys",
     "max_token_seconds": 900,
     "rules": [
       {"match": {"sub": "user-1234"},
        "grants": [{"mode": "write", "scope": "label:team=web"}]},
       {"match": {"groups": "bench-readers", "tier": "staff"},
        "grants": [{"mode": "read", "scope": "label:team=web"}]}
     ]}
  ]
}
```

- `name` is lowercase letters, digits and `-`, up to 32 characters, and unique. It becomes the
  front of every principal the issuer produces. `issuer` is an `https://` URL, compared exactly
  with the token's `iss`, and unique. At most 8 issuers.
- `audience` is 1 to 256 printable ASCII characters. The token's `aud` must equal it or, when `aud`
  is an array, contain it. Give each bench host its own audience (an opaque value, not the host's
  name): a token minted for one host is then useless at another. That holds only while each token
  carries one audience: a token whose `aud` lists several hosts is accepted once at **each** of them,
  because each host remembers only its own tokens. Have the issuer mint one audience per token.
- Exactly one of `jwks_uri` (an `https://` URL of the issuer's published key set) or `jwks` (the
  key set inline, as a JWK Set object of 1 to 16 keys, checked when the file is loaded: a set with no usable key, or a key carrying private members, refuses the whole file). Inline keys
  suit a host with no outbound network; rotating them means editing the file and reloading.
- `max_token_seconds` is 60 to 3600, default 900. A token whose `exp - iat` is larger is refused.
- `rules` is 0 to 64 entries. Each has a `match` of 1 to 8 claim names with string values (a claim
  name is `[A-Za-z_][A-Za-z0-9_]{0,63}`, and `iss`, `aud`, `exp`, `nbf`, `iat` and `jti` cannot be
  matched) and 1 to 32 `grants`, written exactly as in the key list: `{"mode": "read" | "write",
  "scope": "bench:<id>" | "label:<key>=<value>"}`. An issuer with no rules gives nobody anything.
- Unknown, duplicate, missing or mistyped fields refuse the whole file, and a refused file keeps the
  policy that is running.

**Rules.** A claim matches a rule entry when it is a string equal to the value, or an array that
contains that string. Numbers, booleans and objects never match. **All** entries of a rule must
hold for the rule to apply, and every rule that applies contributes its grants. A token that matches
no rule is a valid identity with no grant: the request is answered `forbidden`. A token with no
grant of the requested mode, from its rules or from an operator socket grant for its principal, is
answered `forbidden` **before any workspace is looked up**, so it never learns whether a workspace
exists, who holds its lease or whether it is in use (`workspace_not_found`, `not_holder` and
`conflict` are answered only to a token holding a grant of that mode).

**Principal.** The principal is always `<issuer name>:<sub>`, here `idp:user-1234`. It must be a
valid principal (letters, digits and `._@:+-`, up to 128 characters), or the token is not accepted.
For a `write` it must also be a valid lease holder name; an issuer whose subjects are not (for
example, because they contain `@`) can be used for `read` only, and a `write` answers `forbidden`.
Subjects of different issuers never collide, because the issuer name is part of the principal.

**Principals are plain strings, shared with every other source.** A key-list entry whose principal
is `idp:user-1234` and issuer `idp`'s subject `user-1234` are **the same principal**: operator socket
grants for that principal, a lease held for it and audit rows (which record the principal, not how
it got in) do not tell them apart. Each keeps its own rule or key-list grants. That is right when
both are one person reaching the host two ways; otherwise choose issuer names that no key-list
principal, and no lease holder a coordinator uses (`agent:…`, `pipeline:…`), starts with followed
by `:`. An issuer whose subjects users can choose themselves (a self-registration provider) should
match a claim the provider controls, not `sub` alone.

### Asking for a certificate

The caller needs a key pair of its own (the certificate is issued for the key that logged in) and a
token whose audience is the host's. The token is the command's standard input:

```sh
ssh -i KEY -o UserKnownHostsFile=KNOWN_HOSTS -p PORT credential@HOST oidc write WORKSPACE < token
```

or, with the wrapper that also writes the certificate beside the key:

```sh
bench workspace remote-credential --remote HOST:PORT --identity KEY --known-hosts KNOWN_HOSTS \
  --mode write --id-token-file - WORKSPACE < token
```

`--id-token-file` takes a file (a regular file, not readable by group or others) or `-` for
standard input. The token never goes on a command line or in the environment. The door reads at most
8 KiB of it until end of input, trims trailing whitespace, and answers a JSON reply on stdout. Any
key may run `oidc read WORKSPACE` or `oidc write WORKSPACE` as the `credential` user, listed or not,
while `remote_oidc` is on and an issuer is configured; an **unlisted** key may run nothing else: no
`read KEY`, no shell, no SFTP, no forwards, no second command.

- A token is **single use**. benchd remembers a verified token until 60 seconds after its `exp`; a
  second presentation is refused. Ask the issuer for a new token each time.
- **At most 32 live tokens per principal.** A principal that already has 32 remembered tokens (not
  yet past `exp` plus 60 seconds) is refused `unavailable`, with a message saying it is asking too
  often, until its oldest ones expire; other principals are unaffected. The cap counts tokens over their
  lifetime, not per minute: with `max_token_seconds` at 3600 it is about 32 tokens an hour, so a
  shorter `max_token_seconds` raises the rate. A token that matches no rule
  still counts, so one caller cannot fill the shared memory and lock others out.
- The certificate is a watcher's (15 minutes at most) or a writer's (30 minutes at most), for that
  one workspace and key, as under the key list.
- **Rights last only as long as the certificate.** Claims are proven only at the moment the token is
  presented. The grants the rules give are held in memory for the certificate's life and no longer.
  A claim that changes at the identity provider (a group removed, an account disabled) takes effect
  at the latest when the current certificate expires, because the next request needs a new token
  that no longer matches. To end access sooner, remove the rule or the issuer and reload (below).
  Operator socket grants for the same principal (`remote-grant add --principal idp:user-1234`) also
  count, and persist until removed; only the rule grants end with the certificate.
- **Renewal** is asking the door again with a fresh token.
- **Writes still need the lease.** A `write` certificate is issued only while the workspace's
  lease is held with the principal (`idp:user-1234`) as holder. The caller never sees the lease or
  its token.
- **Any refusal after the token verifies spends it** (`forbidden`, `not_holder`, `workspace_not_found`,
  `conflict`). Take the lease first, then ask, and get a fresh token for each attempt.
- A request for a workspace that does not exist is answered `workspace_not_found` only after the
  token verified and only to a principal holding a grant of that mode, so a caller without a good
  token, or with one that earns nothing, learns nothing about which workspaces exist.

### What a token must be

A compact signed token (JWS) of at most 8 KiB, signed with one of three algorithms: `EdDSA`
(Ed25519 keys), `ES256` (P-256 keys, raw signature) or `RS256` (RSA keys of 2048 to 8192 bits).
Anything else is refused, including `none`, the `HS` family, a token whose header names a different
algorithm than its key, and any header with `crit`, `jku`, `x5u`, `jwk` or `x5c`. The key is picked
by `kid`; with no `kid` it is used only when the key set has exactly one key for that algorithm. A
key marked for a use other than signing, or for another algorithm, is never used. Duplicate JSON
keys in the header or the claims are refused. The claims need `iss` (exactly the issuer's), `aud`,
`sub` (a string), `exp` and `iat`; `nbf` is optional; the clock skew allowed is 60 seconds.

### How benchd gets the issuer's keys

- With `jwks_uri`, keys are fetched **lazily**, on the first token for that issuer, never at start.
  benchd starts and serves everything else with every issuer unreachable.
- The fetch is HTTPS only, with the system's root certificates, no proxy and **no redirects**; it
  must finish in 5 seconds, return at most 64 KiB and be `application/json` or
  `application/jwk-set+json`. Anything else is a failed fetch.
- A fetched set is used for 10 minutes. A token with an unknown `kid` triggers a refetch, at most
  once every 30 seconds per issuer. After a failed fetch there is no retry for 30 seconds.
- When the issuer cannot be reached, the last good set keeps being used for up to 24 hours, then
  tokens are refused as `unavailable`. So a signing key the issuer revokes can stay trusted for up
  to 10 minutes, or longer while benchd cannot reach the issuer.
- A reload that keeps an issuer's `jwks_uri` keeps its cache.

### Replies and logs

The reply has the same shape as a key-list reply, with the operation `oidc_credential`. Failures:

| Code | Meaning |
| --- | --- |
| `invalid_request` | Not a valid command, or more than 8 KiB of token. |
| `oidc_off` | `remote_oidc` is off, or no issuer is configured. |
| `invalid_token` | The token was not accepted. The message is always `token not accepted`; the reason is only in the log. |
| `forbidden` | The token is good but no rule or operator grant gives this mode on this workspace, or the principal is not a valid holder for `write`. The message is `no grant covers this workspace for this principal`. |
| `not_holder` | `write`, and the lease is not held for this principal. |
| `workspace_not_found` | No such workspace (after a good token only). |
| `watchers_off` | `read`, and `remote_watchers` is off. |
| `conflict` | Another request on the workspace is in the way; ask again. |
| `unavailable` | The issuer's keys cannot be had, the replay memory is full, this principal has 32 live tokens (the message says it is asking too often), or benchd cannot serve now. |

benchd logs one line per certificate, `remote oidc credential: write KEY for idp:user-1234
(SHA256:…)`, and one per refusal, `remote oidc refused: idp expired`: the policy's name for the
issuer whose URL the token's `iss` matched (`-` when it matched none, the request failed before
the token was read, or the answer is `unavailable` because the issuer's keys could not be had or the
replay memory is full, even after `iss` matched), then a class such as `malformed`, `header`, `algorithm`, `issuer`,
`unknown_key`, `signature`, `audience`, `subject`, `expired`, `not_yet_valid`, `issued_in_future`,
`lifetime`, `replayed`, `rate` (asking too often) or a reply code such as `forbidden`. The unverified
`iss` itself is never logged. The token, and every claim other than the principal, is never logged and never in a
reply or error. Every issued certificate is recorded like a key-list one (principal, grant,
fingerprint, mode; never the token; see `remote-status`); refused requests are not audited.
`bench workspace remote-policy show` lists each issuer, its rules and the state of
its key set (when it was last fetched, how many keys, the class of the last error).

### Changing issuers: reload

`remote-policy reload` applies a changed `issuers` array without a restart. The sweep that runs
about every second then cuts the sessions and certificates issued under a rule or issuer that is
gone or changed. A rule is identified by its issuer's name, URL, audience and key source and its own
content, so editing any of them is a removal plus an addition. Sessions issued under other rules,
under the key list or under operator grants are untouched.

### Limits

- **Replay memory is lost on restart.** A token already used can be accepted once more if benchd
  restarts within the token's lifetime (and 60 seconds after). The memory holds at most 32 tokens
  per principal and 4,096 in all; past either, requests are refused `unavailable` until entries
  expire. The per-principal bound keeps one caller from filling it; many principals of one issuer
  together still can, so mint this host's audience only for people who should reach it.
- **A clock stepped backwards can reopen the replay window** for a short time: remembered tokens
  expire by the clock.
- **Issuer grants are dropped on restart.** They live in memory only, with the certificate. After a
  restart, certificates already issued stop admitting new sessions, and the caller asks again.
- **The door's slots can be crowded out.** An unlisted key can hold one of the 8 door slots for up
  to 30 seconds without presenting anything. On the fleet listener, a caller that can reach it can
  crowd out the door (listed keys' `read` and `write` too); keep it on the fleet network. The public
  listener has per-source limits and its own door cap ([Public listener](#public-listener)).
- **With `remote_oidc` on and an issuer configured, any key reaches the door's `oidc` command,**
  even when no rule or grant gives anybody anything: it can hold a slot (8 at most, 30 seconds
  each) and, with a made-up `kid`, cause at most one key-set fetch per issuer every 30 seconds.
  Leave `remote_oidc` off until a rule or grant actually needs it; with it off, an unlisted key is
  refused at authentication.
- benchd checks no claim beyond those named here: an entitlement claim, say, is checked only if a
  rule's `match` names it. Whoever can write the policy file, or controls the issuer's signing keys,
  decides who gets in.

## Workspace fronts

A workspace front is a web service that serves SuperBench web for many hosts at once. It does not
reach a host through the host's socket: it holds one ed25519 key, the host lists that key as a
**relay**, and the front opens long-lived SSH connections to the host's fleet listener. A relay
carries web requests only; it is not a person, holds no grant and cannot ask for a certificate.
It stays off until the host turns on `web_relay` and lists the relay in the remote policy.
To set one up, see [Run a workspace front](/concepts/workspace-front/).

### The relay entry

A relay is an entry of the `keys` array with `"kind": "relay"`:

```json
{
  "version": "superbench.remote-policy.v1",
  "coordinators": [],
  "keys": [
    {"kind": "relay", "name": "front-1", "public_key": "ssh-ed25519 AAAA... front"}
  ]
}
```

- `name` and `public_key` are required, and nothing else. A `principal` or `grants` field refuses
  the whole file: a relay names no principal and holds no grant.
- `name` follows the key-list rule: lowercase letters, digits and `-`, starting with a letter, up
  to 32 characters, unique among relays. The key must be `ssh-ed25519`, and may appear once in the
  whole list, as a relay or as an operator key.
- At most 32 relays, counted apart from the 128 ordinary keys.
- `remote-policy show` lists them under `relays` (`name` and `fingerprint`, never the key), apart
  from `keys`; the reload's log line counts them (`N coordinators, N keys, N relays`).
- A refused file keeps the policy that is running, as for any other entry. A `benchd` that predates
  relays refuses a file holding a relay entry, so upgrade the host before adding one.

### `web_client_ids`

A front signs people in with the same issuers as the host's own web page, under its own OIDC
client. An issuer's web sign-in fields are `web_client_ids` (1 to 8 client ids),
`authorization_endpoint` and `token_endpoint`, all given or all absent:

```json
{"name": "idp", "issuer": "https://id.example.com", "audience": "https://h-0f3a9c.hosts.example",
 "jwks_uri": "https://id.example.com/keys",
 "web_client_ids": ["host-page", "front-1"],
 "authorization_endpoint": "https://id.example.com/authorize",
 "token_endpoint": "https://id.example.com/token",
 "rules": []}
```

- List **the host's own page first**. The host reports the first id to its own `bench-web` as its
  client id; the others are for fronts. Order matters, so keep it when you edit the list.
- A web ID token is accepted when its `aud` equals or contains any listed id (extra audience
  values are tolerated) and does not also hold the issuer's `audience`: a token for the SSH door is
  not a token for the web, and the reverse.
- The older single `web_client_id` is still accepted and means a one-element list. Giving both
  fields refuses the file. Ids must be distinct and differ from `audience`.

### Turning it on

`web_relay` is an activation-file switch. It needs `remote_access`, `remote_watchers`,
`remote_keys` and `remote_oidc`, and it needs neither `web` nor a web address: a host can serve a
front without serving a page of its own. With `web` also on, the host serves both.

```json
"web_relay": true
```

With `web_relay` off, a relay key is treated exactly like any unlisted key. With `web` off and
`web_relay` on, the socket's `/v2/web/*` routes answer 403 to every caller, and only relays reach
the web.

### How a front connects

- **Fleet listener only.** A relay key is accepted on the fleet (tailnet) listener and never on
  the public listener. A front outside the tailnet cannot connect.
- The front connects as the user `credential` with its relay key and may open only the
  `superbench-web` subsystem. Commands, shells, SFTP and forwarding are refused.
- Caps: 2 connections per relay key and 4 relay connections on the host (they count inside the
  door's own connection limit), and 16 concurrent channels per connection. A relay that holds idle
  connections keeps those slots until it closes them, so a stuck front can use up only its own two,
  and no more than four slots in all. A request must arrive whole within 10 seconds of its
  channel opening.
- The host sends a keepalive every 30 seconds and closes the connection after three unanswered.
- **Revocation.** `remote-policy reload` applies a changed list. A connection whose relay entry
  was removed or whose key changed is closed within a second, and its audit row ends `revoked`.
  The front reconnects only if its key is still listed.

### What a front cannot do

A web session belongs to the path that opened it. A session handle opened through one front is
refused (`forbidden`) through any other front or through the socket, and the reverse. Sign-in
limits are kept per path: each front and the socket have their own per-source tables, and a front
that relays more than 100 failed sign-ins in 10 minutes has its sign-ins answered 503 for the next
10 minutes, without touching the others. A busy front with many mistyped sign-ins can reach that
cap.

A front signs people in through an issuer only. A key sign-in code (from `bench web-login`) relayed
by a front is refused with the reply an unusable code gets and is not spent, so it still works on
the host's own page.

### Audit

Each relay connection writes one row to `remote_relay_connections`: the relay's name, its key's
fingerprint, the source address, start and end, the channels it opened and the end reason
(`closed`, `revoked`, `restart` or `limit`). No key, token, handle or request content is kept. The
rows are pruned at the same 10,000-row bound as the other audit tables. Each web session row
(`remote_web_sessions`) records its opener in `via`: `socket` or `relay:<name>`. While `web` or
`web_relay` is on, `bench workspace remote-status` lists the open web sessions under
`web_sessions`, each with its `via`; the feature `web` appears only while `web` is on. While
`web_relay` is on it also lists the open relay connections under `relay_connections`, each with
`relay`, `fingerprint`, `source`, `started_at` and the `channels` opened so far.

## Public listener

A second listener, off by default, for callers that are not on the fleet network. Set
`remote_access_public` to `true` and `remote_public_address` to a specific `"ADDRESS:PORT"`. Public
requires `remote_access`, and the address requires public. Put it behind your own firewall: the
per-source limits below slow a guesser, they do not replace a firewall.

Both listeners are the same door. They speak the same protocol under the same rules and share one
CA, one host key, one set of grants and one set of leases. A certificate issued through either
listener works on both. A lease that ends or changes generation cuts writer sessions on both listeners.
`benchd` logs `remote access: public listener on <addr>, host key <fp>` at start.

With public off there is one listener, no source table, and the fleet listener is unchanged.

### Per-source limit

Only the public listener has it. A source is the full IPv4 address (an IPv4-mapped address is
unmapped first), or the /64 prefix of an IPv6 address.

- **10 failed authentications within 10 minutes block the source for 10 minutes.** A blocked
  source's connection is accepted and closed before any SSH bytes are sent.
- **The window is fixed, not sliding.** It starts at a source's first failure and lasts 10 minutes;
  the next failure after it starts a new one. A source that fails 9 times just before its window
  ends and 9 times just after is not blocked, so it can make up to 9 unblocked tries per window.
- **A success never resets the count.** A source that fails 10 times and then succeeds once is still
  blocked on its next try inside the window.
- **Failures are:**
  - any failed handshake or authentication, including a scanner that connects and closes, or a
    client that offers wrong keys;
  - a door reply of `invalid_request`, `oidc_off` or `invalid_token` for a listed key;
  - any refusal, and any connection that ends without a reply, for a key that is not listed (only
    possible with `remote_oidc` on);
  - a door-cap refusal for an unlisted key.
- **People who share one IPv4 address can block each other.** One bad client behind a shared
  address blocks the others on it for 10 minutes.

`benchd` logs `remote public: blocked <source> for 10m after 10 failed authentications` once per
block. Nothing is logged per failure.

### The source table

The table holds up to 4096 sources. When it is full, the oldest unblocked source is dropped. A new
source is refused only when every entry is blocked; `benchd` then logs `remote public: source table
full, refusing new sources`, at most once a minute. **A per-source limit cannot stop an attack spread
over many addresses.** It bounds what one source, or one /64, can do.

### Caps

The public listener's caps sit inside the host-wide ones:

| Cap | Public | Host-wide |
| --- | --- | --- |
| All connections, authenticated or not | 32 | 64 |
| Unauthenticated connections | 8 | 16 |
| Unauthenticated connections per source | 2 | |
| Credential-door connections | 4 | 8 |
| Door connections per source | 1 | |

So the fleet listener always keeps 32 connections in all, 8 unauthenticated slots and 4 door slots,
whatever the public side is doing. A certificate holder cannot take every slot on the host through
the public listener. The per-workspace session caps (8 writer, 8 watcher) stay host-wide.

### Accepted risks

- **Outage under attack.** An attacker with many addresses (an IPv6 /48, a botnet) can keep the
  public listener's slots and source table busy, so new public sources are refused. The fleet
  listener is unaffected.
- **The limit bounds load, not guessing.** Authentication by key, certificate or signed token cannot
  be guessed anyway.
- **Shared addresses.** A shared IPv4 address (CGNAT, an office) can block itself for 10 minutes.
  Retries after a lease lapses, and a client that offers several keys, count as failures.
- **Slightly more than 10.** A source can record about 12 failures in a window, not exactly 10,
  because connections run concurrently.
- **The firewall is the real defence against a flood.** Every connection is accepted before the
  source check, and `benchd`'s file-descriptor limit is shared by both listeners.
- **No per-certificate cap.** One authorized certificate holder can take all 32 public slots and
  lock other public users out until the certificate expires. The fleet is unaffected.
- **Certificates.** While public is on, any valid certificate also works from the internet until it
  expires.

### If it fails

If the public listener cannot bind or stops, `benchd` logs `remote access: public listener stopped:
<err>`. The fleet listener and `benchd` keep running, and `public` leaves `features`. It is not
retried until `benchd` restarts. A fleet listener failure still stops `benchd`.

### Status

`bench workspace remote-status` and the certificate replies gain an optional `public_address`, and
the feature `public` while the public listener is serving. `address` stays the fleet address.

### Proof

The drill is `scripts/test-remote-public.py`; its recorded output is
`docs/remote-public-output.txt`.

## Known limits

These are documented follow-ups, not built:

- A supervised run shares the host's process view, so it can still reach a live session's bench
  through `/proc` and ptrace. The reverse direction is closed; this one is not.
- A writer's session and every supervised run share abstract Unix sockets and loopback networking
  with the payload account's other processes on the host. A watcher's session does not: it has its
  own network namespace and no Unix socket that can reach a name. A writer is not kept from a Unix socket
  file it can open, such as one under `/run`.
- There is no per-bench connection cap. The fleet listener has no per-source limit or rate limiting
  before authentication; the public listener has one ([Public listener](#public-listener)). The
  only other rate limit is the OIDC per-principal cap (32 live tokens per principal, that is per
  token lifetime), which applies after a token verifies.
- Session limits are not configurable yet. A bench takes at most 8 writer sessions at once, a fixed
  number, and at most 8 watcher sessions, counted separately, and a session has no wall-clock limit. Only the certificate bounds a connection (30 minutes for a
  writer, 15 for a watcher), and renewal extends it: without bound for a writer, and for a watcher
  only while its grant stands.
- The host key fingerprint is printed by `bench workspace remote-status` and returned with each
  certificate, not by `bench host-status`.
- Renewal is a new request, on the Unix socket or, for a listed key, to the door (an OIDC caller asks the door again with a fresh token); there is no renew
  request on an open session's SSH connection.

## Not built yet

The harness wiring that asks for certificates
automatically. A suite coordinator can ask through its node; the harness wiring ships in its own
release. A caller without access to the Unix socket needs a key in the operator key list or a token
from a trusted OIDC issuer: there is no other way in from the network. A writer certificate over the
socket needs the lease token. A watcher certificate over the socket is issued only to an operator
or a suite coordinator: a coordinator only under grants it made, and a uid in `--reader-uids` (which
stays local-only status) cannot watch.
