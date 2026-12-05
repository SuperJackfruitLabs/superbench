# SuperBench release deploy: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A merge to `main` upgrades staging and a `v*` tag upgrades production (bench host and workspace front), through one tested upgrade script with rollback.

**Architecture:** `deploy/release/upgrade.sh` is the only code that changes a bench host, and it ships inside the release tarball. A staging wrapper builds a commit and calls it. A production wrapper runs on the VM host and drives the bench VM through a forced-command key. The fronts follow: staging's in the same staging deploy, production's through a forced-command door on the front host. The estate repo owns every door and key; SuperBench names no hosts.

**Tech Stack:** bash, python3 (stdlib only, for tests), GitHub Actions (the shared release kit), Forgejo CI.

**Spec:** `docs/superpowers/specs/2026-12-05-release-deploy-design.md`

## Global Constraints

- Shipped SuperBench code and docs never name local hosts, agents or teams. Host names, addresses and keys live in estate and in repository variables and secrets.
- `upgrade.sh` usage is exactly `upgrade.sh <dir>`, where `<dir>` holds `superbench_linux_amd64.tar.gz` and `SHA256SUMS`. It runs as root on the bench host.
- A failed deploy leaves the host on the previous binaries with the pre-upgrade state, benchd active and healthy, and exits non-zero.
- Holds survive: every bench held before the upgrade is held by the same holder after it. Otherwise the upgrade counts as failed and rolls back.
- No hidden failure switch in shipped scripts.
- Every CI key is forced to one command. No key gains power it does not have today.
- `release.sh` builds the tarball; it must keep building identical archives from the same source (its reproducibility check).
- Commit trailers: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` and `Claude-Session: https://claude.ai/code/session_017y1PupmCQTKPDxgG3u29Y5`.
- Nothing runs Go, npm or docker on the operator's machine. Use the CI host runner `bash <scratchpad>/sbc-go.sh <worktree> <name> '<cmd>'`, which the dispatch names.

## Review Focus

1. **Failure after the migration ran.** The state is new and the binaries are old, unless rollback restores both. Test: fake-root test `migrate succeeds, health fails` → state dir equals the backup, binaries equal the previous ones.
2. **Upgrading to the version already installed** (a rerun of the same tag or commit). It should succeed and do nothing harmful, not fail the installer's previous-version check. Test: fake-root `same version` → exit 0, no backup consumed.
3. **Disk fills during the backup.** The script must stop before touching binaries. Test: fake-root where the backup copy fails → exit non-zero, binaries untouched, benchd started again.
4. **The tarball or SHA256SUMS doesn't match.** It must refuse before benchd stops. Test: fake-root with a corrupted tarball → exit non-zero, and the stub `systemctl` log shows no `stop`.
5. **The production front step fails after the bench host was upgraded.** The front rolls back to its previous binary and the workflow fails. The bench host keeps the new version. Test: front-door test with a failing `/healthz` stub → the previous bench-web is restored.

---

### Task 1: `upgrade.sh` and its fake-root test

**Files:**
- Create: `deploy/release/upgrade.sh`
- Create: `deploy/release/upgrade_test.py` (python3 unittest; runs `upgrade.sh` against a temp root with stub commands on `PATH`)
- Modify: `scripts/release.sh` (put `upgrade.sh` in the tarball at `upgrade.sh`, mode 755)
- Modify: `scripts/check-ci.py` (run `python3 deploy/release/upgrade_test.py`, as it runs `deploy/linux/install_test.py`)

**Interfaces:**
- Produces: `upgrade.sh <dir>`. Exit 0 when the host is upgraded (or already on that version). Exit 1 when it rolled back to a healthy previous version. Exit 3 when the rollback itself failed and the host needs a person. It writes one line per step to stdout, `upgrade: <step>: <detail>`, and the last line is `upgrade: done <old-version> -> <new-version>`, or `upgrade: rolled back to <old-version>`, or `upgrade: ROLLBACK FAILED`.
- Testability seams: env `SB_ROOT` (default `/`) prefixes every path. The commands `systemctl`, `bench`, `curl`, `sudo` and `python3 install.py` are found on `PATH`, so tests stub them. `SB_ROOT` is documented in the script header as the test root, not as a failure switch.

- [ ] **Step 1: Write the failing tests** in `upgrade_test.py`, one per case. Each builds a temp root holding `usr/local/bin/{bench,benchd,bench-web}`, `usr/local/libexec/{bench-quota,bench-payload,bench-sftp}`, `var/lib/superbench/state/bench.db` and `etc/superbench/activation.json`, plus a release dir with a tarball of stub binaries and its `SHA256SUMS`.
  - `test_upgrade_ok`: exit 0. The binaries match the tarball. The stub log order is `stop superbench`, migrate, `start superbench`, doctor. The last line starts `upgrade: done`.
  - `test_bad_checksum_refuses_before_stop`: exit 1. No `stop` in the log. The binaries are unchanged.
  - `test_same_version_is_noop`: exit 0, no `stop`.
  - `test_health_fails_after_migrate_rolls_back`: exit 1. The binaries equal the previous ones, `state/bench.db` bytes equal the pre-upgrade bytes, the last log entry is `start superbench`, and the last line is `upgrade: rolled back to <old>`.
  - `test_holds_lost_rolls_back`: the stub holds listing returns `[{"key":"a","holder":"h1"}]` before and `[]` after → exit 1, rolled back.
  - `test_backup_fails_stops_early`: the state dir is unreadable for the copy → exit 1, binaries untouched, benchd started.
  - `test_rollback_fails_exit_3`: health fails and the restored service also fails health → exit 3, last line `upgrade: ROLLBACK FAILED`.
- [ ] **Step 2: Run** `bash <runner> <wt> dep-t1 'python3 deploy/release/upgrade_test.py'`. Expected: FAIL (no script).
- [ ] **Step 3: Implement `upgrade.sh`.**
  - Steps, in order: verify sums; unpack to a temp dir; if the installed sums equal the new ones, exit 0; write the installed sums as `prev.sums`; record holds; stop; back up state (`/var/backups/superbench-deploy-<UTC ts>`) and `/etc/superbench` (`*.pre-deploy-<ts>`); `install.py --upgrade --previous prev.sums --sums new.sums --backup /var/lib/superbench-upgrade/deploy-<ts>`; `bench migrate` as user superbench; start; poll `/healthz` on `/run/superbench/benchd.sock` for 30 s; doctor; holds check.
  - Holds come from benchd's own read API through the `bench` CLI, a list in JSON form. Find the existing command and use it; do not read the database. The check compares `(key, holder)` pairs before and after.
  - The doctor step uses the host's existing doctor command, which `bench` already provides. Find it and do not invent one.
  - Keep the last 5 deploy backups, delete older `superbench-deploy-*` by exact path, and never glob-delete anything else.
- [ ] **Step 4: Run the tests again.** Expected: all 7 PASS. Then run the full `python3 scripts/check-ci.py` and `bash scripts/release.sh v0.0.0-test`. Expected: PASS, the tarball lists `upgrade.sh`, and the reproducibility check passes.
- [ ] **Step 5: Commit** `deploy: one upgrade script for every SuperBench deploy, with rollback`.

### Task 2: Staging deploy on every merge

**Files:**
- Create: `deploy/staging/deploy.sh`
- Create: `.github/workflows/staging.yml` (copy SuperDispatch's shape: push to main; runs only on github.com with `vars.STAGING_DEPLOY == 'on'`; `ssh -i … root@$STAGING_HOST superbench "$GITHUB_SHA"`; timeout 30 min; concurrency group `staging`)
- Create: `deploy/ci/Dockerfile` only if the repository has no CI image definition. Otherwise reuse the existing one; check `.forgejo/workflows/ci.yml` for the image the check job uses.

**Interfaces:**
- Consumes: `upgrade.sh <dir>` (Task 1).
- Produces: `deploy/staging/deploy.sh <40-hex sha>`. The staging door runs it as root from that commit, with `/opt/suite-staging/superbench` as the checkout. It exits non-zero when `upgrade.sh` does, and when the staging front check fails.

- [ ] **Step 1:** The script checks out `<sha>` into a fresh worktree under `/var/tmp/superbench-deploy/<sha>`. It builds the image `superbench-ci` from the repository's CI definition if one of that name isn't there, then runs `bash scripts/release.sh v0.0.0-main.<short sha>` inside it and calls `dist/` + `upgrade.sh` from the built tarball (not from the checkout, so staging runs exactly what a release would ship). Then it refreshes the staging front: the front's pod reads `/usr/local/bin/bench-web` (estate 320's `BENCH_WEB_BIN` default), so it restarts the front's web unit as the front's user, waits for `<front>/healthz` to return 200 and `/` to return 302 to `/signin`. Read the front's unit name and URL from `/etc/superbench-front/deploy.env`, which estate writes (Task 4); the script names no host. If that file is missing, it skips the front with a logged line.
- [ ] **Step 2: Verify by hand** on the staging host through the runner, as root, without the door: `bash deploy/staging/deploy.sh <HEAD sha>` from a copy. Expected: the last line is `upgrade: done …` and the front check passes. Then rerun the same sha. Expected: `upgrade: done` with no stop (no-op).
- [ ] **Step 3: Commit** `deploy: staging runs every main commit through the upgrade script`.

### Task 3: Production deploy on every tag

**Files:**
- Create: `deploy/production/release.sh` (run by the VM host's door as `release.sh v<x.y.z>`)
- Modify: `.github/release-config.json`: add `"deploy_from_release": true`, `"deploy": {"ssh_command": "superbench"}`, `"smoke": {"url": "https://bench.superbench.dev/healthz", "retries": 20, "delay_s": 3}`
- Create: `docs/` operations page on how SuperBench deploys (merge → staging, tag → production, what the upgrade does, rollback, the exit codes, manual fallback `install.py --upgrade`). Put it in the docs-site nav beside the existing upgrade docs, and add a CHANGELOG entry.

**Interfaces:**
- Consumes: `upgrade.sh` inside the release tarball (Task 1). Estate's targets file on the VM host (Task 4) supplies `BENCH_SSH` (the ssh destination of the bench VM's upgrade key) and `BENCH_KEY` (that key's path).
- Produces: `release.sh v<x.y.z>`. It runs `ssh -i "$BENCH_KEY" $BENCH_SSH v<x.y.z>` and passes the exit code through. That key is forced on the bench VM to `superbench-upgrade` (estate Task 4), which downloads the tag's `superbench_linux_amd64.tar.gz` and `SHA256SUMS` and runs `upgrade.sh` from that tarball.
- Produces: `.github/workflows/front.yml`.
  - It runs after the `release` workflow completes successfully for a `v*` tag, on github.com only, and only when `vars.FRONT_DEPLOY == 'on'`.
  - It runs `ssh -i … root@$FRONT_HOST superbench-front <tag>`, with secrets `FRONT_SSH_KEY` and `FRONT_KNOWN_HOSTS` and variable `FRONT_HOST`.
  - That key is the front host's existing release key, forced to its `prod-deploy` door; Task 4 adds a `superbench-front` case there.
  - It fails when the door fails.
- Ruling: the front step runs from GitHub, not from the VM host. Estate's rule is that the VM host holds no key to other hosts, so no host holds a key to another.

- [ ] **Step 1:** Write `release.sh` and `front.yml`. Validate the tag with `^v[0-9]+\.[0-9]+\.[0-9]+$` and name no host.
- [ ] **Step 2:** Write the docs page and the config change. Docs build must pass.
- [ ] **Step 3:** Run the full CI through the runner (`check-ci.py`, `check-webui.sh`, docs build). Expected: PASS.
- [ ] **Step 4: Commit** `release: a tag deploys the bench host and the workspace front`.

### Task 4: Estate doors and keys (estate repo, its own branch and PR)

**Files (estate, branch `feat/superbench-deploy` off `origin/main`):**
- Modify: `provision/301-staging-deploy.sh`: add `superbench` to `PRODUCTS`, and clone `/opt/suite-staging/superbench` from the forge URL if it is missing.
- Modify: `provision/320-staging-bench-web.sh`: write `/etc/superbench-front/deploy.env` (front web unit name, front user, public URL).
- Modify: `provision/303-*` (the VM host's door), in four parts:
  1. Add `superbench) repo=SuperJackfruitLabs/superbench; script=deploy/production/release.sh`.
  2. Mint `/root/.ssh/superbench_upgrade` and install it on the bench VM's root `authorized_keys`, forced to `/usr/local/sbin/superbench-upgrade`, through the existing root path to the VM.
  3. Write `/usr/local/sbin/superbench-upgrade` on the VM. It accepts only `v<x.y.z>`, downloads the tarball and sums into `/var/tmp/superbench-deploy/<tag>`, verifies them, unpacks only `upgrade.sh`, and execs it with that dir.
  4. Write `/etc/superbench-deploy/targets.env`.
- Modify: `provision/302-prod-deploy.sh`:
  - Write `/usr/local/sbin/superbench-front-deploy` and authorize the VM host's new public key `superbench_front` with a forced command to exactly that script.
  - The script accepts only `v<x.y.z>`. It downloads the tag's tarball and `SHA256SUMS`, verifies them, and keeps the current `bench-web` as `bench-web.prev`. It installs the new one the way 327 does (lines ~153-163), restarts the front's web unit and waits for `/healthz` 200 and the sign-in redirect.
  - On failure it restores `bench-web.prev`, restarts and exits 1.
  - It also updates `SUPERBENCH_RELEASE` and the archive sum in a state file `/etc/superbench-front/release`, so a later 327 run doesn't downgrade.
- Modify: `provision/327-prod-bench-web.sh`: if `/etc/superbench-front/release` exists, it takes `SUPERBENCH_RELEASE` and `SUPERBENCH_ARCHIVE_SHA256` from it instead of the pinned constants.
- Test: the estate repo's own checks (read its CI). Run `bash -n` on every touched script, and run shellcheck if the repo's CI does.

- [ ] **Step 1:** Make the edits above. Keep each script idempotent, as its header promises.
- [ ] **Step 2:** Run estate's CI checks locally (they are shell and python; read `.github/workflows`). Expected: PASS.
- [ ] **Step 3: Commit** one commit per script area, then stop. The controller opens the PR.

### Task 5: Rollout (controller, after both PRs merge)

- [ ] Run the merged 301 and 320 on the staging host. Set SuperBench's GitHub `STAGING_HOST`, `STAGING_SSH_KEY`, `STAGING_KNOWN_HOSTS` and `STAGING_DEPLOY=on`. Push a merge and watch the staging workflow end with `upgrade: done`.
- [ ] Hold a bench on staging before a deploy, and confirm the same holder holds it after the deploy.
- [ ] Rollback drill: deploy a throwaway branch commit whose doctor fails, through the door. Expect `upgrade: rolled back`, staging on the previous version and healthy. Delete the branch afterwards.
- [ ] Run the merged 302 and 303 on their hosts. Set `PROD_HOST`, `PROD_SSH_KEY` and `PROD_KNOWN_HOSTS`. The next tag (v0.0.12) is the first automatic production deploy; watch it, then screenshot production.
