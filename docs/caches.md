# Repository cache settings

Repository setup and supervised commands select cache locations from
`.bench/config.toml`. Existing configurations keep shared cache defaults. Each
boolean selects sharing: `true` uses the host's shared store, and `false` keeps
that cache inside the checkout. It does not disable the package manager's cache.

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
```

All five settings default to `true`. Unknown keys, path strings, nonboolean
values and duplicate keys are rejected by the bounded TOML reader. The repository
cannot supply an arbitrary cache directory through this table. Repository
[quota requests](quotas.md) and [archive policy](automatic-archive.md) are supported.

## Locations and command behavior

| Setting | Shared location under data | Checkout-local location | Environment |
| --- | --- | --- | --- |
| `pnpm` | `store/pnpm` | `.bench/cache/pnpm` | `npm_config_store_dir`; clone imports |
| `npm` | `store/npm` | `.bench/cache/npm` | `npm_config_cache` |
| `bun` | `store/bun` | `.bench/cache/bun` | `BUN_INSTALL_CACHE_DIR` |
| `playwright` | `store/playwright` | `.bench/cache/playwright` | `PLAYWRIGHT_BROWSERS_PATH` |
| `go` | `store/go-build`, `store/go-mod` | `.bench/cache/go-build`, `.bench/cache/go-mod` | `GOCACHE`, `GOMODCACHE` |

Setup hooks and the main command inherit these paths. pnpm hooks receive the
store setting and `npm_config_package_import_method=clone`, matching frozen
setup's explicit store/import arguments. Recognized inherited cache overrides,
including uppercase npm aliases, are replaced; the lease token is still stripped.
Frozen pnpm/npm setup uses the same selected paths. An ordinary shell opened
outside `bench run` does not inherit this environment merely by obtaining a
cooperative lease. Use managed setup/run for these defaults.

The engine reads one configuration inside each stage's acquisition transaction
for both its command plan and cache selection. Preparation handoffs validate
that same parsed configuration; successful setup still rechecks the file after
fencing/sealing before recording its receipt. Changing any configuration bytes,
including cache settings, invalidates once reuse for the previous configuration.
Changing selection does not delete the old cache.

## Checkout-local caches and quotas

When any cache is checkout-local, the repository should ignore its generated
files explicitly:

```gitignore
.bench/cache/
```

SuperBench never edits `.gitignore`, hides tracked changes or deletes untracked
cache files to make a checkpoint pass. Without the ignore rule, generated output
can block checkpoint/release and leave a stopped lease with its files preserved.
Review and commit the intended ignore configuration using that held lease.

On managed XFS hosts, checkout-local caches inherit the bench quota. Shared
caches remain under the separately capped store project. Selecting a private
cache cannot increase either cap or change root allocation policy. Existing
symlinks and nondirectory cache prefixes are refused before launching the command;
they are never replaced or removed. Tracked files in `.bench/cache/` also
refuse private-cache execution; that namespace cannot silently become a cache
over existing source files. Cache directories themselves are generated
artifacts, not authoritative lease or setup-receipt state.

## On a Fresh workspace

A Fresh workspace (created while `fresh_payload` is on) uses neither location
above. Each member's own caches live in its runtime home inside the bench,
`.superbench-runtime/MEMBER/home/.cache/superbench/<name>`, outside the
checkout, so they are never committed and count against the bench's quota. The
settings travel to the payload helper as typed modes
(`internal/payloadcache`, `superbench.payload-caches.v1`), never as paths or
raw environment; the helper derives the variables from the runtime home it
verified, after dropping to the payload account.

### The shared read-only store

A host can also keep one shared package store for every Fresh bench,
`<data>/payload-store/`, with `pnpm/`, `npm/` and `go-mod/` beneath it. It is
off until the operator gives it a budget (below). With it, `true` or an unset
setting uses the store, and `false` keeps the bench's own cache.

- **Who writes it.** Only `superbench-cache`, a system account the installer
  creates: no login, no home, no sudo rule, its own group. The store is owned by
  it, group `superbench-payload`, mode `2750`: the payload account reads it,
  nobody else can list it, and nothing a bench runs can write it. The account
  keeps its fetch records, locks and scratch directories in `.fetch/`, `0700`.
- **What goes in.** Before a Fresh member's setup stage, `benchd` reads the
  member's lockfile and `package.json` (or `go.mod` and `go.sum`) from its own
  mirror at the workspace's commit, never from the bench, and asks the payload
  helper to fetch them. The helper checks the daemon's scope, the account and
  the store, drops to `superbench-cache` for good and runs, in a private scratch
  directory holding only those files, with scripts off and the toolchains on the
  fixed `PATH` `/usr/local/bin:/usr/bin:/bin`:

  | Manager | Fetch, as `superbench-cache` | Install, as the payload, offline |
  | --- | --- | --- |
  | pnpm | `pnpm fetch --store-dir <store>/pnpm` | `pnpm install --frozen-lockfile --offline --store-dir <store>/pnpm --package-import-method clone-or-copy` |
  | npm | `npm ci --ignore-scripts --cache <store>/npm`, then the scratch goes | `npm ci --offline --cache <store>/npm --logs-dir <own npm cache>/_logs` |
  | Go | `go mod download` with `GOMODCACHE=<store>/go-mod`, the public proxy and checksum database only, no VCS, `GOTOOLCHAIN=local` | `GOPROXY=file://<store>/go-mod/cache/download,https://proxy.golang.org,direct`, `GOFLAGS=-mod=readonly`, the bench's own `GOMODCACHE` and `GOCACHE` |

  Only lockfiles whose every package is a registry tarball pinned by an
  integrity hash are fetched: a Git, `file:`, directory or Git-hosted
  dependency, a workspace link in `package-lock.json`, npm workspaces, or a
  `pnpm-lock.yaml` line that does not read plainly falls back. For pnpm only
  `package.json`'s `packageManager` (a released `pnpm@x.y.z`) reaches the
  scratch directory, so the fetch uses the pnpm the repository pins and the
  store's layout matches the install's.
- **Once per lockfile.** A fetch records the lockfile's digest; another bench
  on the same lockfile fetches nothing. Fetches of one digest wait on each other.
- **Checked on the way out.** pnpm and npm install from a store they cannot
  write (proven on a real host: both read it as is), and every manager checks
  what it reads against the lockfile's or `go.sum`'s hashes. A tampered entry
  fails the install instead of reaching the bench.
- **Only the setup install reads it for pnpm and npm.** Afterwards the bench's
  pnpm and npm caches stay its own and writable, so `npm install` of a new
  package works as before. pnpm records the store a `node_modules` was linked
  from: to add a package to a pnpm member prepared from the store, reinstall it
  against the bench's own store first, `pnpm install --config.confirmModulesPurge=false`.
  Go reads the store first for every payload, so a new module still downloads,
  into the bench's own module cache.

### Falling back

Each member's setup log opens with one line per manager saying which path it
took and why, for example:

```
superbench: caches: npm: the host's shared package store (fetched for this lockfile, offline)
superbench: caches: npm: this bench's own cache, online ([caches] npm = false)
superbench: caches: go: this bench's own cache, online (the store's fetch failed: ...)
```

The bench's own cache, online, as without the store, is used when: the setting
is `false`; the host has no store; the bench's lockfile or `package.json`
differs from the commit; the store's policy refuses the lockfile; the fetch
fails, the store's quota is full included; or the manager has no store (Bun,
Playwright).

### Turning the store on

The store is its own XFS project (102) with its own caps, beside `store/` and
`mirrors/`. Add both budgets to `/etc/superbench/storage.json` (or the
installer's budgets file on a new host), then allocate it once as root:

```json
"PayloadStoreBytes": 21474836480,
"PayloadStoreInodes": 2000000
```

```sh
/usr/local/libexec/bench-quota apply shared payload-store
```

The budgets are reserved from the data volume like the other shared caps, so a
host must have room for them. They are not part of the ledger's pinned
binding: adding them changes no existing allocation. Once allocated, the store's
row pins them, and changing them later needs the same explicit migration as any
other cap. Without a budget, `apply shared payload-store` refuses and nothing
changes. No collection of old store entries runs in this version; the quota
bounds the store, and a full store only means fetches fail and benches fall back.

These settings configure defaults for trusted commands. Explicit command flags
can override tool configuration, and a process sharing the same uid can access
other directories. This is not filesystem or tenant isolation. Root/host policy
and the cooperative execution boundary remain unchanged.

## Compatibility and verification

State schema 10 and the local socket request shapes are unchanged. A published
producer without these settings rejects the new cache keys before running hooks
or the requested command; it must not silently fall back to shared storage. No
suite consumer deployment is implied by this repository configuration change.

Required checks passed on Linux and macOS. The actual Linux daemon/CLI drill
uses pnpm's reported store path and import setting, checks cross-bench shared
reuse, per-bench cache persistence, once invalidation, parent override removal,
linked-prefix refusal and unignored-output preservation. It probes Playwright's
selected directory with fixture files; it does not install or launch a browser.
The XFS drill performs a real frozen pnpm install into a private store, fills that
cache to its bench cap and confirms the shared store stays writable. The
unprivileged systemd installation also verifies private settings through setup,
run, read-only archive and reviewed reap.

Recorded results: [caches-output.txt](caches-output.txt).
