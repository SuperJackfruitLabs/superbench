# Caches on a Fresh workspace

Issue #159. Status: approach chosen by the operator on 2026-12-09: a read-only shared store filled by a
separate account (B), built on per-bench caches (C) as its first step and its fallback.

## Why

`remote_access` requires `fresh_payload`, so every host that serves remote work prepares workspaces on the
Fresh (payload-user) path. That path refuses lockfile-driven setup and any `[caches]` setting
(`freshtree.Frozen`, `freshtree.Environment`, the `payloadstage` environment scan): a JavaScript
repository cannot be prepared without hand-written hooks, and every workspace downloads its dependencies
again. Saving that disk and time is what a bench host is for.

## Goals

- On a Fresh workspace, lockfile-driven setup works as on a legacy one (`pnpm-lock.yaml`,
  `package-lock.json`), and `[caches]` is honoured.
- Packages fetched once serve every bench on the host, without any bench being able to change what
  another bench reads.
- Go modules too (`go.sum` present), through the same store.

## Non-goals

- No change to legacy workspaces or the daemon's `store/`.
- No shared Go build cache, Bun cache or Playwright browsers in this version: they are per-bench.
- No collection of old store entries in this version; the store's quota bounds it.

## Anti-goals

- A cache any bench can write and another bench then trusts.
- Running a repository's install scripts as anything but the payload user inside its own bench.
- Reading a bench's tree as the daemon or the cache account.
- A cache path, uid or raw environment carried in the payload request.

## Approaches considered

- **A. One store the payload user can write.** Fastest to build, but every bench shares one uid, so it is a
  lasting channel for one bench to plant a package another trusts; the Go build cache is unverified.
  Rejected.
- **B. A read-only store filled by a separate account (chosen).** Only lockfile-pinned, hash-checked
  content enters it, fetched without scripts by an account no bench controls.
- **C. Per-bench caches only.** Safe and small, but nothing is shared. Kept as step 1 and B's fallback.

## Step 1 (one PR): lockfile setup and `[caches]` on Fresh, per-bench

- `freshtree.Frozen` returns the same frozen command as the legacy path (`setup.FrozenCommandFor`) instead
  of `ErrCache`, with paths from `payloadcache` in the bench's own tree (`<checkout>/.bench/cache/*`,
  untracked; or under the bench runtime HOME if that is cleaner — builder's call, it must count against
  the bench's quota and never be committed).
- `freshtree.Environment` accepts `[caches]`. On Fresh in step 1, every selection is per-bench; `true`
  and unset mean "shared when the store exists" and fall back to per-bench until step 2.
- The cache environment reaches the payload as a typed, bounded value (the existing
  `superbench.payload-caches.v1` `Modes`), never as raw environment or paths. The helper derives the
  variables itself after its layout and boundary checks, after the credential drop
  (`payloadexec` `Environment`). The `payloadstage` scan keeps refusing raw cache variables.
- The refusal message from #162 (`ErrFreshCache`) goes, along with the docs that describe it.

## Step 2 (one PR, after step 1): the shared read-only store

**The account and the store.** The installer creates a system account, `superbench-cache` (no login, no
home, no sudo), and `<data>/payload-store/{pnpm,npm,go-mod}` owned by it, readable by the payload
account (group or mode; builder's call) and writable by no one else. The store is its own XFS project
with its own cap from host policy, like `store/`.

**Filling it.** Before a Fresh member's lockfile setup, the daemon reads the lockfile (and
`package.json` or `go.mod`/`go.sum`) from the member's mirror at the workspace's commit — committed
content, never the bench's tree — and asks a fixed-policy fetch route to run as `superbench-cache` in a
private scratch directory holding only those files:

| Manager | Fetch | Payload install |
|---|---|---|
| pnpm | `pnpm fetch --store-dir <store>/pnpm` (no scripts) | `pnpm install --frozen-lockfile --offline` from the store |
| npm | `npm ci --ignore-scripts --cache <store>/npm` in scratch, then drop scratch | `npm ci --offline --cache …` |
| Go | `go mod download` with `GOMODCACHE=<store>/go-mod` | `GOPROXY=file://<store>/go-mod/cache/download`, `GOFLAGS=-mod=readonly`, a per-bench `GOMODCACHE` and `GOCACHE` |

Every manager checks content against the lockfile's or `go.sum`'s hashes. The fetch has network; the
payload install runs offline against the store. A fetch is skipped when the store already holds the
lockfile's digest (record it); concurrent fetches of one digest wait on each other.

**Reading it.** If a manager cannot install from a store it cannot write (pnpm and npm may write index
or temporary files), the builder proves it on a real host and then picks one of: a writable per-bench
layer seeded from the store (copy or XFS reflink into the bench), or a per-bench store the install fills
offline from the shared one. Whatever is picked, the shared store stays read-only to the payload, and
the per-bench part counts against the bench's quota.

**Falling back.** A fetch that fails, a full store, a manager not listed, or a `false` in `[caches]`:
step 1's per-bench cache, online. The setup result says which path was used and why, per member.

## Security

- Nothing a bench can write is read by another bench through the cache.
- The cache account never runs repository code: no scripts, no builds; only the manager's fetch.
- The daemon reads lockfiles from its own mirrors only.
- The payload request gains only the typed `Modes` value; the helper derives paths and variables itself.

## Tests

- Step 1: a Fresh workspace with `pnpm-lock.yaml`, with `package-lock.json`, and with `[caches] npm =
  false` prepares; the caches land in the bench and count against its quota; raw cache variables are
  still refused; the existing refusal tests are replaced.
- Step 2 (privileged, real helper and accounts):
  - Two benches on one lockfile: the second fetches nothing.
  - The payload cannot write any file in the store; the cache account cannot read a bench's tree.
  - A tampered store entry is caught by the manager's hash check and the install fails, not succeeds.
  - Fallback on a failed fetch, a full store and a `false` setting.
- Revert-proof each guard.

## Left to the builder

The exact helper route, where per-bench caches live, how the store is made readable to the payload, the
per-bench read strategy for pnpm and npm (proved on a host), the digest record format, and the quota
default.
