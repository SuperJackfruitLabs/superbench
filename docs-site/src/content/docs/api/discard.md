---
title: Discard
description: Return a held workspace to its last confirmed checkpoint over the socket, keeping what it removes.
status: wet paint
---

A held workspace whose tree has uncommitted or untracked files is refused `checkpoint` and
`release` with `409 conflict`. `discard` is the way out that needs no shell on the host: it returns
every member to the workspace's last confirmed checkpoint and keeps what it removes.

```json
{
  "version": "superbench.v2",
  "operation": "discard",
  "key": "task-1",
  "lease_token": "…",
  "request_id": "discard-task-1"
}
```

## What it does

In every member, against that member's commit in the checkpoint:

- uncommitted changes, untracked files and commits made after the checkpoint go;
- ignored files stay (they never block a checkpoint);
- the lease, its token and holder, the recorded checkpoint and the execution record stay as they
  were. Afterwards `checkpoint` and `release` work as usual.

Before it changes anything it keeps the changes, under the host's state, in
`workspace-discards/KEY/ID/`: one Git bundle per changed member (`MEMBER.bundle`), `paths.txt`
(every path `git status` listed, one per line: member, status, path) and `discard.json` (each
member's checkpoint, discarded HEAD, path count and bundle size, the time, the request id and
`admin` or the holder). The bundle's one branch, `discarded`, is a commit of the working tree whose
parents are the discarded HEAD and a commit of the index, like `git stash`. To look at it:

```sh
git clone REMOTE scratch && cd scratch
git fetch /var/lib/superbench/state/workspace-discards/KEY/ID/MEMBER.bundle discarded:restored
git checkout restored
```

At most 64 MiB of bundles are kept per discard. Changes larger than that are refused with
`409 conflict` ("the changes are too large to keep; remove them yourself or ask an
administrator") and nothing changes. A workspace keeps its 8 newest discards; `reclaim` removes
them all.

## When it refuses

Each of these is `409 conflict` and changes nothing:

- the workspace is not ready, is archived or in transfer, has a pending checkpoint or an
  initialization repair, or holds no lease;
- there is no confirmed checkpoint (its seal must recover and every member's remote task branch
  must still name the recorded commit): "workspace has no confirmed checkpoint to return to";
- anything still runs in the workspace;
- the workspace root holds entries outside its members (discard keeps only member changes);
- a member has unmerged paths (finish or abort the merge first);
- nothing differs from the checkpoint.

A wrong `lease_token` is `403 forbidden`.

## discard_admin

An operator sends `discard_admin` with `key` and `request_id`, and no token. It is accepted only on
a lease already fenced by `stop` or `stop_admin`; an administrator never discards under a live
holder. The lease keeps its token and holder.

## Receipts

Both are growth operations: the same `request_id` with the same body replays the stored answer
without discarding again; with another body it is `409 conflict`. A discard is not cancellable.
If the daemon stops between keeping the changes and resetting the tree, a retry with the same
`request_id` answers `409 operation_in_doubt` naming the retained discard; if nothing was kept, it
says so, and no file was removed. If the reset itself cannot be shown clean afterwards the answer is
`503 operation_in_doubt` with the result, so the retained `id` is never lost.

```sh
BENCH_LEASE_TOKEN=TOKEN bench workspace discard --socket SOCKET KEY
bench workspace discard_admin --socket SOCKET KEY
```
