# Grouped workspace API

The v2 producer and CLI are implemented and locally verified. They do not enable
suite consumers or claim that the Developer Experience board pilot has run. The
accepted host-local boundary remains in Charter; the grouped request and response
extensions are proposed treaty data. Existing scalar v1 callers remain supported.

The response schema, client/producer corpus and runtime obligation list are pinned
to treaty `2d2761be201c00c53f25b039a9703192983e5199`, extending the original
response proposal merged through [treaty #34](https://forge.superjackfruit.com/SuperJackfruitLabs/treaty/pulls/34)
with the reclaim vectors and phases of [treaty #49](https://forge.superjackfruit.com/SuperJackfruitLabs/treaty/pulls/49),
the workspace labels, and the `discard` and `discard_admin` operations.
`scripts/sync-workspace-responses.py` reads committed Git objects; tests verify
the exact revision and five file hashes, and run the reclaim corpus. Request and scalar-v1 pins remain
independent. Merging a proposed contract does not establish consumer acceptance.

An outgoing original-ref transfer reports optional `transfer_state` as
`relinquishing` or `transferred`. Its initialization `phase` can remain `ready`,
but `ready_for_acquisition` is false and no source grant is allowed. Transferred
archive/reap inventory retains the same availability marker. Ordinary responses
omit it, preserving their existing bytes. Updated v2 clients accept both shapes;
older strict clients reject the added field safely. This proposed extension adds
no operation or network authority and does not enable a suite consumer.

## CLI

Grouped operations use `bench workspace OP`; existing top-level commands retain
their scalar behavior. Flags precede the workspace key. `--socket` selects v2 on
the daemon; omitting it uses local administrative state/data. API operations print
a validated response envelope, including an authorized retained grant on failure.
Growth request IDs are printed to stderr; use `--request-id` to preserve one
across an interrupted socket reply. The client never automatically retries or
falls back to v1.

For example, `members.json` contains the canonical repository array:

```json
[
  {"name":"app","repository":"/absolute/path/to/app.git"},
  {"name":"library","repository":"/absolute/path/to/library.git"}
]
```

```sh
bench workspace create --socket /run/superbench/api.sock \
  --repositories members.json --checkpoint-repository app \
  --request-id create-task-1 task-1
bench workspace run --socket /run/superbench/api.sock \
  --holder run-1 --repository-name app --request-id run-task-1 \
  task-1 -- go test ./...
bench workspace status --socket /run/superbench/api.sock task-1
```

Creation/recovery require warm initialization. Recovery takes `--source FILE`
with the exact repository, bench ID, seal commit and manifest digest, plus an
explicit repository allowlist. `--repository-name` selects a run/setup member;
omitted run uses the root and omitted setup prepares every member.
`BENCH_LEASE_TOKEN` supplies a held owner capability for subsequent commands.

`plan-reap` and `reap --plan FILE --approve DIGEST` are local administration only.
They print a concrete Plan and redacted workspace inventory respectively.
Review the complete plan and nonrecoverable bytes before approval. A local
`archive --archive-grace DURATION` can explicitly choose the initial retention
deadline; zero is an explicit waiver. It cannot shorten a previously persisted
deadline, and the socket does not accept a grace override.

Local direct execution does not provide the daemon's exact HTTP receipt replay
for lease/run/setup. Creation identity remains deterministic for the supplied request
ID; a later owner's inventory cannot become a new creation grant. Use the daemon
when durable response replay across client disconnects is required. Standalone
laptop preparation still needs its own supported execution backend.

## Transport and ownership

`POST /v2/operations` uses the same private Unix socket and kernel peer-UID
authorization as v1. Request bodies and durable growth responses are bounded to
64 KiB; read-only responses are bounded to 1 MiB. The proposed, default-off
[finite I/O profile](finite-io.md) is the only exception, for one run. A global inventory that cannot
fit returns unavailable rather than dropping registrations. V2 status includes
both scalar and grouped records with an explicit kind. V2 mutations refuse
scalar records; callers must use their original API for those records.

Responses expose compact lifecycle observations. They omit repository URLs,
private member paths, command arguments/environment, raw manifests, continuation
secrets and history. An authorized creation/recovery or newly granted owner can
receive the bounded workspace root. Status does not disclose lease tokens.

The operations adapter authorizes a grant separately from response projection.
Supplying a current token never causes it to be exported again. Successful
administrative stop can return the retained owner capability only after fencing
has succeeded and continuation has been revoked. That capability does not revive
the stopped writer or make stopped initialization restartable.

A checkpoint or release refused because the tree has uncommitted or untracked
files returns `409 conflict` with a message that names what to clean:

```text
workspace has uncommitted or untracked files; commit or remove them before checkpoint or release: api/src/__pycache__/app.cpython-312.pyc, .cache and 4 more
```

It names at most the first five offending paths, as `git status` reports them,
and counts the rest; the whole message stays within 256 bytes. Paths are
relative to the workspace root: a member's paths start with the member name
when the workspace has several, and a stray top-level entry is named alone. Git
quotes unusual names. Ignored files (`.gitignore`, the repository's
`info/exclude`) are not offending. No file content and no absolute path is
included. In a Fresh workspace the payload helper reports only that the root
holds an unregistered entry, so a stray root entry there keeps the message
without paths. The code and status are the ones clients already match.

## Discard

`discard` (`key`, `lease_token`, `request_id`) returns a held workspace to its last
confirmed checkpoint; `discard_admin` (`key`, `request_id`) does the same for an operator, only on
a lease already fenced by `stop` or `stop_admin`. Both are growth operations with durable receipts,
and neither is cancellable.

Preconditions, each a `409 conflict` that changes nothing: the workspace is ready, not archived, not
in transfer, with no initialization repair and no pending checkpoint; it holds a lease; the recorded
checkpoint is confirmed (the seal recovers and every member's remote task branch names the recorded
commit), or the refusal is "workspace has no confirmed checkpoint to return to"; the execution is
stopped with an empty scope (the gate checkpoint uses); the root holds no entry outside the members;
no member has unmerged paths; something differs from the checkpoint. It takes the same host lock and
operation guard as checkpoint and release, and fences remote writer sessions first.

For each member, against its checkpoint commit `C`, it captures without moving HEAD or changing a
file: the full `status --porcelain=v1 -z --untracked-files=all` list, the index as a tree, and the
working tree as a tree (`add -A`, which respects the ignore rules, then the index's own tree is read
back). The daemon writes two commits in a private quarantine that borrows the member's mirror
objects: the index commit (parent HEAD) and the discarded-state commit (parents HEAD and the index
commit, like `git stash`), and bundles that branch, `discarded`, `--not C`. A Fresh member's new
objects reach the quarantine as one pack from the payload helper. At most 64 MiB of bundles per
discard (the export cap); over that the discard refuses with "the changes are too large to keep;
remove them yourself or ask an administrator" and nothing changes. Everything is written under
`<state>/workspace-discards/<key>/.staging-<id>/`, synced, and renamed to `<id>/` (mode 0700): one
`MEMBER.bundle` per changed member, `paths.txt` and `discard.json`. Only then, under a second owner
check, does it run `reset --hard C` and `clean -fd` (never `-x`) in every member, and re-inspect: the
tree must be clean with HEAD at `C` in every member, or the answer is `503 operation_in_doubt` with
the result and the retained id. A workspace keeps its 8 newest discards; `reclaim` removes them all.

Legacy members run these through the daemon's own Git. Fresh members run them through the payload
helper's discard route (`payloadgit.Discard`): it accepts a fenced lease, unlike the owner route
export uses, and runs exactly the capture vectors, `read-tree` of one object ID, `pack-objects
--revs --stdout` over object IDs `--not C`, `reset --hard C` with `C` bound from the checkpoint, and
`clean -fd`; any other argument vector is a policy refusal.

The workspace row does not change: the lease, its token and holder, the checkpoint, the execution and
the retained runs stay as they were. The result is the workspace and a `discard` object: `id`,
`retained` (the directory), and for every member in name order `name`, `checkpoint`,
`discarded_head`, `paths` (the count) and `first_paths` (up to five, as the dirty refusal names
them; fewer when they would not fit the growth response). A retry of an interrupted discard with
the same request id answers `409 operation_in_doubt` naming the retained discard, or saying nothing
was kept and no file was removed.

The operator path for a dirty stopped lease is now over the socket:

```sh
bench workspace stop_admin --socket SOCKET KEY
bench workspace discard_admin --socket SOCKET KEY
BENCH_LEASE_TOKEN=TOKEN bench workspace release --socket SOCKET KEY
bench workspace reclaim --socket SOCKET KEY                     # optional
```

A stopped ready owner whose tree holds files the checkpoint refuses, and that must keep them in a
commit rather than discard them (or whose root holds a stray entry, which discard does not remove),
still has root's local renewal: a stopped owner can checkpoint and release once the files are gone,
but it can never launch the run that commits or removes them. `bench workspace renew_admin KEY` is
root's local answer; it is not a socket operation. It requires real and effective UID 0, a ready workspace
without archive, transfer, initialization repair or pending checkpoint, an owner
stopped with its continuation revoked, a stopped and empty execution scope, and
no active daemon operation on the key. It then retires the stopped token and
saves a successor lease for the same holder with a new token and a fresh
continuation, carrying the stopped execution and retained runs over unchanged.
The state transition admits exactly that change and still never clears a stop on
the same token. The successor's `grant_token` and `root_path` go to stdout only.
That path:

```sh
bench workspace stop_admin --socket SOCKET KEY
bench workspace renew_admin --state STATE --data DATA \
  --cgroup-root CGROUP_ROOT --mirror-timeout TIMEOUT KEY
BENCH_LEASE_TOKEN=NEW_TOKEN bench workspace run --socket SOCKET --holder HOLDER KEY -- COMMAND
BENCH_LEASE_TOKEN=NEW_TOKEN bench workspace release --socket SOCKET KEY   # only if still held
bench workspace reclaim --socket SOCKET KEY                                # optional
```

`renew_admin` opens state directly rather than calling the daemon, so it has no
`--socket` and must be given the `--state`, `--data`, `--cgroup-root` and
`--mirror-timeout` that `benchd` runs with. Without them it reads the CLI's own
default roots under the caller's config and cache directories, finds no such
workspace there, and refuses with `unknown workspace`. That refusal always means
the state it read has no workspace for `KEY`: the wrong `--state`, or a mistyped
key. The other verbs go through the daemon with `--socket`; run locally instead,
they need the same roots.

`COMMAND` commits or removes the files. `run` checkpoints and releases on exit
zero unless `--checkpoint=false`.

## Preparation and completion

Creation and recovery initialize the whole repository vector and confirm its
genesis remotely before reporting ready. A failed partial initialization retains
its durable identity and owner. Ordinary acquisition prepares the workspace once
under its new lease. Run and setup acquire raw ownership first and perform their
own preparation, avoiding duplicate acquisition hooks.

Run selects a member or the workspace root. Omitted or true `checkpoint` means a
successful payload is followed by a complete-vector checkpoint and release;
false retains ownership. A failed payload or checkpoint preserves the owner and
available execution evidence. Successful setup also confirms a complete-vector
checkpoint and releases. Selecting one setup member does not permit claiming
initialization ready without the other members' preparation proofs.

Recovery currently creates a fresh workspace and distinct task refs. Original
task-ref ownership transfer is separate pending work. Archive freezes the whole
workspace; deletion still requires a concrete reviewed local reap plan and the
persisted grace deadline. A socket archive request never approves deletion.

## Durable request identity

Growth operations bind the authenticated UID, API version, operation, request ID
and canonical request body. Completed receipts replay their exact historical
bytes before mutable ownership preflight, including after release, a new owner
or archive. A replayed historical capability does not restore an ended lease.
Current backend ownership checks still govern subsequent actions.

An active receipt returns `in_progress`; interrupted or uncertain work returns
`operation_in_doubt` without redispatch. Receipt-capacity exhaustion blocks new
growth but leaves stop, checkpoint, release and archive available. A missing
creation receipt whose core identity already exists also requires reconciliation;
it cannot silently resume partial initialization. Completion requires updating
the owned running receipt. Persistence failure preserves an uncertain identity
and can return an independently authorized retained grant for reconciliation.

Request receipts are not collected automatically. Retiring response payloads
requires durable replay protection; deleting completed rows is not collection.

## Verification boundaries

The shared response corpus distinguishes client-observable wire checks from
producer-only grant, fencing and complete-inventory evidence. Strict response
parsing cannot independently prove that a host fenced a writer. Producer checks
and actual managed execution drills must supply that evidence separately.

Current HTTP tests exercise real Git repositories and SQLite through the handler,
including mixed inventory privacy, lifecycle operations, UID/body/version receipt
conflicts, exact historical replay, capacity, failed completion persistence and
missing creation receipts. These handler tests do not establish real Unix peer
authentication, managed cgroup execution, CLI behavior or a deployed pilot;
separate runtime verification supplies that evidence.

The managed Linux daemon/CLI drill passed with actual XFS project quotas, cgroups,
kernel peer credentials, two repositories and an independently confirmed remote
checkpoint vector. It covers fresh/stale selected setup, partial initialization,
partial publication and retry, stopped detached descendants, historical request
replay, distinct-ref recovery, concrete reviewed reap, mixed inventory and receipt
capacity reconciliation. See [verification evidence](workspace-api-output.txt)
for source hashes, exact scope and remaining obligations.

If a daemon is killed before it seals an aggregate payload's log, administrative
stop fences the retained execution and revokes continuation; release refuses the
missing outcome. Local reviewed [history reconciliation](history-reconciliation.md)
can then record an explicit unknown outcome from the exact stopped execution and
observed capture or absence. It preserves replay protection and never fabricates
successful setup. See its [verification evidence](history-reconciliation-output.txt).
Local reviewed [initialization repair](initialization-repair.md) uses a separate
approved epoch; historical service receipts never acquire its fresh capability.
