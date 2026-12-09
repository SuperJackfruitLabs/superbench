---
title: Repository settings
description: The .bench/config.toml file a repository commits to configure setup hooks, caches, a quota request and automatic archive.
status: wet paint
---

A repository configures its benches with `.bench/config.toml`, committed in the repository. It is
read inside the acquisition transaction, and the same parsed file drives the command plan and the
cache environment. This page is checked against `internal/setup` when the docs build.

```toml
[setup]
once = "pnpm install --frozen-lockfile"
each = "pnpm install --offline --frozen-lockfile"

[caches]
pnpm = true
npm = true
bun = true
playwright = false
go = false

[quota]
size = "4G"

[archive]
when = "branch-merged"
```

The file must be UTF-8, at most 64 KiB, a regular, unlinked `config.toml` in a physical `.bench`
directory. A pinned TOML parser rejects duplicate keys, wrong types and unknown fields, and its
errors never echo shell text. Changing any byte, comments included, changes the configuration
digest and invalidates `once` reuse.

## `[setup]`

| Key | Meaning |
| --- | --- |
| `once` | Runs on the first successful preparation of a bench, then only when the configuration changes. |
| `each` | Runs before every handoff. |

Each command is trusted shell code, at most 16 KiB with no NUL, run as the account running `bench`
or `benchd` (the payload account on a Fresh workspace), with `/bin/sh -e` in its own subshell at
the checkout. With no hooks, setup does a frozen install from exactly one pnpm or npm lockfile,
on a Fresh workspace too ([below](#on-a-fresh-workspace)). See
[Supervised runs and setup](/concepts/supervised-runs/).

## `[caches]`

| Key | Default | `true` (shared, under data) | `false` (checkout-local) |
| --- | --- | --- | --- |
| `pnpm` | `true` | `store/pnpm` | `.bench/cache/pnpm` |
| `npm` | `true` | `store/npm` | `.bench/cache/npm` |
| `bun` | `true` | `store/bun` | `.bench/cache/bun` |
| `playwright` | `true` | `store/playwright` | `.bench/cache/playwright` |
| `go` | `true` | `store/go-build`, `store/go-mod` | `.bench/cache/go-build`, `.bench/cache/go-mod` |

Only booleans are accepted; a repository cannot name a cache path. Ignore `.bench/cache/` in
`.gitignore` when any cache is checkout-local. SuperBench never edits `.gitignore` for you. A Fresh
workspace keeps its caches elsewhere ([below](#on-a-fresh-workspace)).

## On a Fresh workspace

A Fresh workspace is one created while the host's `fresh_payload` switch is on. Every host with
remote access is such a host, because `remote_access` requires `fresh_payload`. Its tree belongs
to the separate payload account. Setup there works as on this page, with one difference: where
the caches live.

- **Lockfile-driven setup.** A member with a `pnpm-lock.yaml` or `package-lock.json` and no
  `[setup]` hooks runs a frozen install, as the payload account.
- **The bench's own caches** are in the member's runtime home inside the bench:
  `.superbench-runtime/MEMBER/home/.cache/superbench/pnpm`, `npm`, `bun`, `playwright`, `go-build`
  and `go-mod`. They are outside every checkout, so they are never committed and need no
  `.gitignore` entry, and they count against the bench's quota. SuperBench sets the variables in
  the table above for the payload itself, from the runtime home it checked; a repository cannot
  pass them.
- **The host's shared read-only store**, when the host has one: `true` or an unset `pnpm`, `npm`
  or `go` key fetches the member's committed lockfile (or `go.sum`) into the store once, and the
  frozen install runs offline from it, so the next bench on the same lockfile downloads nothing.
  Go modules are read from the store first by every payload. `false` keeps the bench's own cache,
  online. `bun` and `playwright` have no store and are always the bench's own.

The store takes only registry packages pinned by integrity hashes: a lockfile with a Git, file or
directory dependency, npm workspaces, or a lockfile or `package.json` the bench changed since its
commit falls back to the bench's own cache, online, as does a failed fetch or a full store. Each
member's setup log starts with one `superbench: caches:` line per manager saying which it used and
why. After setup from the store, a pnpm member needs `pnpm install --config.confirmModulesPurge=false`
once before `pnpm add`: pnpm notes the store its `node_modules` came from, and new packages go to
the bench's own. Without a store each workspace downloads its dependencies itself on its first
setup: plan disk and time for that.
A member with no lockfile and no hooks is unchanged: setup runs nothing for it.

## `[quota]`

| Key | Meaning |
| --- | --- |
| `size` | A smaller byte cap for new benches: a positive whole number of KiB, up to 1 PiB. `K`, `M`, `G`, `T`, `P` and `KiB` to `PiB` are binary; `B` or no unit means bytes, divisible by 1024. |

The request is read from the source commit at creation and enforced only on managed Linux XFS
hosts, within the root policy's ceiling. Elsewhere it is recorded and not enforced. It never resizes
an existing bench. See [Quotas, mirrors and stores](/concepts/quotas-and-stores/).

## `[archive]`

| Key | Meaning |
| --- | --- |
| `when` | `manual` (the default) or `branch-merged`: archive read-only automatically once a checkpoint recorded as unmerged is seen merged into the remote's default branch. |

Automatic archive never deletes anything; deletion still needs a reviewed reap plan after the grace
period. See [Archive and reap](/concepts/archive-and-reap/).
