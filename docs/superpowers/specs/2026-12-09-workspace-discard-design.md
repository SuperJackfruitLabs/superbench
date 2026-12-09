# Discard: return a held workspace to its last checkpoint

Issue #158. Status: design, for approval.

## Why

A workspace whose tree holds uncommitted or untracked files is refused checkpoint and release
(409), and the lease stays held. That refusal is right. What is missing is a way out that needs no
shell on the host. A board stage that runs an agent on a bench cannot recover when the agent ends
its turn with stray files: once it has asked the agent to clean up and failed, the workspace waits
for root on the host, and holds its station meanwhile. With several cards in flight this is the
likeliest way a host fills with held benches. AgentPod's remote stages will call this after their
retries (agentpod#978).

## Goals

- One socket operation that returns every member of a held workspace to its last confirmed
  checkpoint: uncommitted changes, untracked files and commits made after the checkpoint go.
  Ignored files stay (they never block a checkpoint).
- Nothing is deleted without being kept: what it removes is retained under state, bounded, and
  named in the response. If it cannot be retained within the bound, nothing is removed.
- Callable by the holder (lease token) and by an administrator after `stop_admin`, both over the
  socket. Root on the host is no longer needed for a dirty stopped lease.
- The lease stays with its holder, unchanged. The caller then checkpoints (unchanged) or releases
  as usual.
- A durable receipt, like every growth operation: a retried request replays its answer.

## Non-goals

- No partial discard (one member, one path). All or nothing.
- No restore command. The retained data is for a person or a later feature; this design only keeps
  it and says where.
- No change to checkpoint, release or the dirty refusal.
- `renew_admin` stays as it is.

## Anti-goals

- A discard that deletes something it could not keep.
- A discard that changes the recorded checkpoint, the lease token, the holder, retained runs or the
  execution record.
- A discard while anything still runs in the workspace.

## The operation

Two operations, as with `stop` and `stop_admin`:

| Operation | Fields | Who |
|---|---|---|
| `discard` | `key`, `lease_token`, `request_id` | the holder |
| `discard_admin` | `key`, `request_id` | an operator uid, only on a lease already fenced by `stop`/`stop_admin` |

Both are growth operations (request id, durable receipt, replay). Both need a new oneOf branch in
treaty's `schemas/superbench/operation.v2.json`, request and response fixtures, and a re-pin here.
Treaty first, then SuperBench (as #91 → #155).

### Preconditions (refuse with 409 conflict otherwise, nothing changed)

- The workspace is `ready`, not archived, not in transfer, no initialization repair pending, no
  pending checkpoint.
- A recorded checkpoint exists and is confirmed (`Lifecycle.confirm`: the seal recovers and every
  member's remote task branch equals the recorded commit). Refusal text: "workspace has no
  confirmed checkpoint to return to".
- The execution is stopped and its scope is empty (the same `Stopped` gate checkpoint uses).
  `discard_admin` also requires `StopRequested` (an administrator never discards under a live
  holder).
- The same session lock and operation guard as checkpoint and release.

### What it does

For each member, against the member's recorded checkpoint commit `C`:

1. Capture: the full `status --porcelain=v1 -z --untracked-files=all` list, and a "discarded state"
   commit made with a temporary index (`add -A` respecting ignores, `write-tree`, `commit-tree` with
   HEAD as parent; HEAD and the real index untouched). Bundle it `--not C` into the retained set.
   This keeps tracked changes, untracked files and any commits after `C`, byte for byte, in one
   format git already reads.
2. If the bundles together exceed the bound (64 MiB per discard, the existing export cap), refuse
   with 409 and change nothing: "the changes are too large to keep; remove them yourself or ask an
   administrator". The holder can still `run` a cleanup.
3. Only after every member is captured and retained durably: `reset --hard C`, then `clean -fd`
   (never `-x`). Then re-inspect: the tree must be clean and HEAD must equal `C` in every member,
   or the operation reports `operation_in_doubt` with the retained id (the receipt keeps it).

Legacy trees run these through the daemon's managed git. Fresh trees run them through the payload
helper with a new pinned route: exact argument vectors for the capture, `reset --hard <C>` with `C`
validated as a commit id, and `clean -fd`; nothing else. It must accept a fenced lease
(`StopRequested`), unlike the owner route used for export, and only for these vectors.

Stray entries at a Fresh workspace root (outside every member) are captured into the retained set
as a tar by the helper and then removed, under the same bound. A builder may instead refuse them in
the first version if the helper cannot do this safely; the refusal must name it.

### Retained data

`<state>/workspace-discards/<key>/<discard-id>/`: one bundle per member, `paths.txt` (the full
status list), and `discard.json` (members, `C`, the discarded HEAD, sizes, time, caller holder or
`admin`). Mode 0700. At most 8 discards per workspace (the oldest goes) and none survive `reclaim`.
Retention collection must treat this directory as owned, not orphan.

### Response

A `Mutation` with a new `discard` object: `id`, the retained directory, and per member `name`,
`checkpoint` (C), `discarded_head`, `paths` (count) and the first 5 paths (the dirty message's rule).
No file content. Fits the growth response limit.

### State

The persisted workspace row does not change: same checkpoint, lease, token, holder, execution and
retained runs. `ValidateTransition` needs no new clause. The receipt and `discard.json` are the
record.

## CLI and docs

- `bench workspace discard KEY` (token from `BENCH_LEASE_TOKEN`, add it to the token-carrying ops)
  and `bench workspace discard_admin KEY`.
- `docs/workspace-api.md`: the operation, preconditions, retention, and the dirty stopped lease
  path rewritten as `stop_admin` then `discard_admin`, with `renew_admin` kept for the rest.
- Docs site: operations table, `reference/bench.md`, CHANGELOG.

## Tests that prove it

- Discard on a dirty legacy and Fresh workspace: tree clean, HEAD = C, checkpoint then release
  succeed; the retained bundle restores the exact discarded state (fetch + checkout in a scratch
  repo shows the same files).
- Commits after the checkpoint are discarded and retained.
- Ignored files survive.
- No confirmed checkpoint, pending checkpoint, running execution, archived, transfer: refused,
  tree byte-identical.
- Over the bound: refused, tree byte-identical.
- `discard_admin` on an unfenced lease: refused. After `stop_admin`: succeeds; token and holder
  unchanged.
- Same request id replays; same id with another body is 409.
- The Fresh route refuses any other argument vector (revert-proof).
- Crash between retention and reset: a retry with the same request id answers in doubt with the
  retained id, and the tree is either untouched or fully reset, never half (members reset only
  after all are retained; re-inspection decides).

## Approaches considered

1. **Discard operation with retained bundles (chosen).** Exact restore is possible, git-native,
   reuses the export cap and bundle path, needs one narrow helper route.
2. **Discard keeping only a patch and file list.** Simpler capture, but a binary or untracked file
   would be lost or mangled, which breaks "nothing deleted without being kept".
3. **Let `run` clean up after `stop_admin`** (relax the fence). Removes the operator step but gives
   an administrator arbitrary execution on a fenced lease, and keeps nothing.

## Left to the builder

The exact helper route shape, the discard id format, the receipt body layout within the treaty
schema, and whether root-level stray entries are retained or refused in the first version.

## Order of work

1. treaty: schema branches for `discard` and `discard_admin`, response `discard` object, fixtures.
2. SuperBench: re-pin, operation, legacy then Fresh path, CLI, docs. One PR.
3. AgentPod #978 uses it.
