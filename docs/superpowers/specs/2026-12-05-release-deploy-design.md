# SuperBench deploys itself: staging on every merge, production on every tag

## Intent

Today a SuperBench `v*` tag only publishes binaries. Production (the bench host and the
workspace front at bench.superbench.dev) is upgraded by hand, so it drifts: the front ran
v0.0.10 while the bench host ran v0.0.11. The operator wants SuperBench to ship the way the
other suite products do: a merge to `main` deploys staging, a tag deploys production, with no
hand steps. The deploy itself must be tested continuously, not trusted on first use.

## Goals

- A push to `main` upgrades staging (the staging bench host and its workspace front) to that
  commit, through the same upgrade script production uses.
- A `v*` tag upgrades the production bench host and the production front to that release,
  from the release's own published files, after the release workflow's gate passes.
- Every deploy: verifies checksums, backs up state and configuration, installs, migrates,
  starts, runs the health and doctor checks, and rolls back to the previous binaries and the
  pre-upgrade state if any check fails. A failed deploy leaves the host on the old version and
  working, and fails the workflow loudly.
- Holds survive a deploy: a bench held before is held by the same holder after, and its holder
  can renew the lease. The staging deploy asserts this on every run.
- The front always runs the same version as its bench host after a deploy.

## Non-goals

- Waiting for idle benches or quiet windows. Decided: upgrade anyway; an agent's open
  connection to its bench drops for the ~10 s benchd is down and reconnects.
- Deploying anything other than the bench host and the front (pilot hosts, other people's
  installs). Self-hosters keep `install.py --upgrade`.
- Changing how releases are built or published.

## Anti-goals

- A deploy that can leave the host half-upgraded (new binaries, old state or the reverse)
  without rolling back.
- A CI key that can do anything but the one forced command.
- Production fetching unpinned or unverified binaries.

## Constraints

- The suite's shared release workflow (`.github/workflows/release.yml`, same file as the other
  products) already supports a deploy step: `deploy: {ssh_command: <product>}` in
  `.github/release-config.json`, or a `.github/release/deploy.sh` hook, plus
  `deploy_from_release` (the release goes out as a pre-release so the host can download its
  files, and back to a draft if the deploy or smoke fails), `smoke` and `rollback`.
- Staging deploy pattern (SuperDispatch, SuperExchange): `.github/workflows/staging.yml` on push
  to main runs `ssh root@$STAGING_HOST <product> <sha>`; the key is forced to estate's
  `/usr/local/sbin/staging-deploy` (provision 301), which runs `deploy/staging/deploy.sh` from
  that commit of `/opt/suite-staging/<product>`. Gated by repository variable `STAGING_DEPLOY=on`.
- Production doors: estate provision 302 (front host) and 303 (the VM host) install
  `/usr/local/sbin/prod-deploy`, forced command `<product> v<x.y.z>`, which runs the product's
  release script from the tag. 303 fetches it from raw.githubusercontent.com at the tag (public
  repo). The production bench host is a VM reached from the VM host; the production front runs on
  the front host (the estate's front provisioning, a rootless pod that pins bench-web's version and checksum).
- The staging bench host and the staging front are both on the staging host (the estate's staging-front provisioning sets
  up the front).
- The binary installer `deploy/linux/install.py --upgrade --previous <sums> --sums <sums>
  --backup <dir>` already checks the installed binaries are the expected previous version and
  saves what it replaces. `bench migrate` is one-way.
- No Go/npm on the operator's own machine. GitHub runs deploys; forge runs CI.
- Shipped code and docs never name local hosts, agents or teams. Host names live in estate and
  in repository variables, not in SuperBench.

## Approaches considered

- **A (chosen by the operator): one upgrade script; staging runs it on every merge, production
  on every tag.** The script is exercised dozens of times on staging before a tag uses it.
- B: rehearse once on staging by hand, then enable production. Less to build, but drift between
  releases shows up first on the production host.
- C: test only in CI against a fake root. Fast, but never touches a real benchd, real holds or
  a real migration. Kept as a small add-on for the rollback logic only.

## Design

### One upgrade core, two front doors

- `deploy/release/upgrade.sh <dir>`: runs on a bench host as root. `<dir>` holds
  `superbench_linux_amd64.tar.gz` and `SHA256SUMS`. Steps: verify sums → record installed
  binary sums as "previous" → record holds (key, holder, lease) → stop benchd → back up state
  dir and `/etc/superbench` → `install.py --upgrade` → `bench migrate` → start → wait for
  `/healthz` → doctor → check holds survived and a held bench's lease is renewable (or the
  read-only equivalent; see builder notes) → print the new version. Any failure after stop:
  stop benchd, restore previous binaries from the installer's backup and the state backup,
  start, confirm health, exit non-zero. Logs a one-line summary per step.
- `deploy/staging/deploy.sh <sha>` (run by the staging door): build the release archive for that
  commit in the CI image on the staging host (as `scripts/release.sh` does today), call
  `upgrade.sh`, then refresh the staging front with the new bench-web.
- `deploy/production/release.sh v<x.y.z>` (run by the VM host's door): download the release's
  `superbench_linux_amd64.tar.gz` and `SHA256SUMS` from the GitHub release, copy them to the
  bench host and run that tag's `upgrade.sh` there.
- The production front: a second door call. The release workflow's `.github/release/deploy.sh`
  hook runs the VM host's door for the bench host, then the front host's door (`superbench-front
  v<x.y.z>`), which upgrades bench-web in the front pod to the release's binary (checksum from the
  release's SHA256SUMS instead of a hand-edited pin) and checks `/healthz` and the sign-in
  redirect. If the front step fails, the front rolls back to its previous image; the bench host
  stays upgraded (bench-web older than benchd is a supported pairing today).
- `smoke`: `https://bench.superbench.dev/healthz`.

### Estate

- 301: add `superbench` to the staging door's products, and its checkout under
  `/opt/suite-staging/superbench`.
- 303: add `superbench` to the VM host's door.
- 302: add `superbench-front` to the front host's door; the front provisioning gains a mode that takes a version from the
  release instead of its pinned constant.
- Keys: the existing door keys; SuperBench's GitHub repo gets STAGING_* and PROD_* secrets and
  variables (operator pipes them in, as for the other products) plus a second known-hosts/key
  pair for the front host if the hook needs one.

### Tests

- Staging, every merge: the deploy itself, with the holds check and doctor as hard gates.
- Rollback, proven on staging once before production is switched on: a deliberately failing
  build (doctor fails) must leave staging on the old version, healthy, with holds intact.
- CI (forge): `upgrade.sh`'s rollback logic against a fake root with stub binaries (install,
  failing migrate, failing health) — asserts the restored files and exit status.

### Rollout

1. SuperBench PR (scripts, workflows, config, docs) and estate PR (doors); operator merges.
2. Turn on staging (`STAGING_DEPLOY=on`); watch a few merges deploy; run the rollback drill.
3. Turn on production deploy in release-config; the next tag (v0.0.12, carrying the web
   polish) is the first automatic production deploy.

## Left to the builder

- Exact holds check: the daemon's own API for listing holds versus reading the state DB
  read-only; renewal check only if a non-destructive way exists.
- How the staging deploy builds (reusing the CI image already on the staging host).
- Whether the production front step is a hook calling two doors or the the VM host script calling
  on to the front host (prefer whatever needs fewer new keys without widening any key's power).
- Timeouts, log format, where backups are kept and how many.

## Answers and calls (from the builder check)

- **Facts:** the front provisioning scripts (staging 320, production 327) are on estate's `main`
  (read them from `origin/main`, not a stale checkout). Releases already publish `SHA256SUMS`
  next to `superbench_linux_amd64.tar.gz`; the name has no version and the sums cover every binary
  including `bench-web`, so no release change is needed. The GitHub repository is public, so the
  VM host's door can fetch scripts from it at the tag.
- **Call — reaching the bench VM:** the VM host already reaches the bench VM as root over SSH for
  hand upgrades. The deploy does not reuse that key. The VM host's door script mints its own key,
  forced on the bench VM to one command (`superbench-upgrade v<x.y.z>`), which downloads the
  release itself, verifies it and runs `upgrade.sh` from the tarball. The tarball carries
  `upgrade.sh`, so the bench VM runs the code of the version it installs and fetches nothing else.
- **Call — two hosts for production:** the release hook calls two doors: the VM host's
  (`PROD_SSH_KEY`, `PROD_KNOWN_HOSTS`, `PROD_HOST`) and the front host's (`FRONT_SSH_KEY`,
  `FRONT_KNOWN_HOSTS`, `FRONT_HOST`). The front host's door already exists for other products,
  and the front step reuses its key. Claude pipes the secrets in, as for the other products.
- **Call — the staging host:** benchd runs directly on the staging host as a systemd service, as
  root, and only SuperBench uses it, so stopping it affects nothing else. The staging deploy
  builds in a container from a CI image named for this purpose (`superbench-ci`), built from the
  repository's own CI definition.
- **Call — rollback drill:** no hidden failure switch in shipped scripts. The drill deploys a
  commit from a throwaway branch whose doctor check fails on purpose. The staging door accepts
  any fetched commit.

## As built

Where the shipped code differs from the design above:

- **The front step runs from GitHub.** A `front` workflow, started by a successful `Release` run
  (or by hand with a published tag), calls the front host's own door. The release hook does not
  call two doors, and the VM host holds no key to the front host. The `FRONT_DEPLOY` repository
  variable turns it on.
- **No `smoke`.** `upgrade.sh`'s own checks are the release's gate: `/healthz`, the host
  self-check and the holds.
- **Production deploy is off in this change.** `.github/release-config.json` has no `deploy` or
  `deploy_from_release` yet. A one-line follow-up turns tag deploys on, after the hosts' doors are
  provisioned, the production settings are set and the staging rollback drill has passed. Until
  then a tag only publishes the release.
- **The doctor is a three-part host self-check.** There is no host-local `bench doctor`. The
  check is: `superbench` is active, the installed `bench` reports the new build, and
  `bench workspace host_status` answers over benchd's socket.
- **The holds rule.** Leases have no expiry. Every (key, holder) pair `bench workspace status`
  lists just before the stop must be listed after the start, with the same holder, or the upgrade
  rolls back. benchd's own `initialization` lease is exempt, because it ends by itself. No
  renewal check is made: there is no non-destructive way to renew.
- **Preflight refusals before the stop** (exit 1, nothing changed):
  - **A downgrade.** Both versions are plain `X.Y.Z` and the new one sorts lower.
  - **A changed packaged file.** A packaged file other than the six executables differs from the
    archive's, judged by `deploy/linux/upgrade_check.py` with `install.py`'s own list. Such a
    release is upgraded by hand, as the deploys page describes.
- **The release archive carries `deploy/linux/`** (the installer and its files) beside `upgrade.sh`,
  because `install.py` reads its sibling files and the production bench host fetches nothing else.
