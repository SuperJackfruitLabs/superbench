#!/usr/bin/env bash
#
# deploy.sh <40-hex sha>: deploy a main commit of SuperBench to the staging plane.
#
# Runs as root on the staging host, from that commit: the staging door
# (`superbench <sha>` on the CI staging key) checks that the commit is on main in the checkout
# /opt/suite-staging/superbench and runs this file as it is in that commit.
#
# Steps:
#   1. A fresh clone of the commit under /var/tmp/superbench-deploy/<sha>, with the
#      repository's tags. It is a clone, not a worktree, so the build container sees a whole
#      repository with the one directory mounted. The build is refused when the docker root or
#      /var/tmp has less than 3 GiB free.
#   2. The release build: scripts/release.sh v<last tag>-main.<short sha> (v0.0.0-main.<short sha>
#      when the commit has no tag behind it), in the public Go image the CI's check job matches
#      (Go from go.mod's toolchain line; the build needs nothing else), with the Go caches in the
#      volume superbench-ci-gocache. The result is dist/ with the archive and SHA256SUMS, as a
#      release ships them.
#   3. The upgrade: upgrade.sh taken from the built archive (not from the checkout), on dist/.
#      Its exit status ends this script when it is not 0.
#   4. The workspace front, when /etc/superbench-front/deploy.env exists (the estate writes it;
#      without it the front is skipped with a line saying so). The front runs its own copy of
#      bench-web (FRONT_BIN); the copy is replaced by the bench-web just installed when they
#      differ, and the front's web unit (FRONT_UNIT, a `systemctl --user` unit of FRONT_USER)
#      restarted. Then FRONT_URL/healthz must answer "ok" and FRONT_URL/ must send a signed-out
#      viewer to FRONT_URL/signin. If not, the previous copy goes back, the unit is restarted on
#      it, and the script exits 1.
#
# Output: "deploy: <step>: <detail>" lines, upgrade.sh's own lines between them, and the build's
# output. The first line names the log, /var/tmp/superbench-deploy/<UTC ts>-<short sha>.log,
# which gets everything; a closed stdout (a dropped ssh channel) does not stop the deploy, and the
# log still gets the rest. The last line is "deploy: staged <short sha>" or
# "deploy: FAILED: <why>". A failed run's directory stays until the next run.
# Exit status: 0 staged; upgrade.sh's status when it fails (1 rolled back, 3 needs a person);
# 1 any other failure (the build, the disk, or the front); 2 usage.
set -euo pipefail
umask 022
trap '' PIPE

readonly CHECKOUT=/opt/suite-staging/superbench
readonly WORK_ROOT=/var/tmp/superbench-deploy
# golang:1.26.4, the image CI's Go matches. A commit that moves go.mod's toolchain must move this.
readonly GO_IMAGE=golang:1.26.4@sha256:f96cc555eb8db430159a3aa6797cd5bae561945b7b0fe7d0e284c63a3b291609
readonly GO_CACHE=superbench-ci-gocache
readonly FRONT_ENV=/etc/superbench-front/deploy.env
readonly MIN_FREE=$((3 * 1024 * 1024 * 1024))
readonly KEEP_LOGS=20

log() { printf 'deploy: %s\n' "$*" 2>/dev/null || true; }
fail() { log "FAILED: $1"; exit "${2:-1}"; }

# free_ok <dir>: the filesystem holding <dir> has at least MIN_FREE bytes available.
free_ok() {
  local avail
  avail=$(df -P -B1 "$1" | awk 'NR == 2 { print $4 }')
  [ -n "$avail" ] && [ "$avail" -ge "$MIN_FREE" ] && return 0
  log "disk: $1 has $((${avail:-0} / 1024 / 1024)) MiB free, under the 3 GiB a build needs"
  return 1
}

deploy() {
  local sha=$1 short=${1:0:7} work=$WORK_ROOT/$1
  local status want tag version url

  # One deploy at a time on this host; a run's leftovers are cleared by the next one.
  exec 9>"$WORK_ROOT/.lock"
  flock -w 1800 9 || fail "another deploy held $WORK_ROOT/.lock for 30 minutes"
  find "$WORK_ROOT" -mindepth 1 -maxdepth 1 -type d -exec rm -rf {} +

  log "commit: $sha"
  free_ok /var/tmp || fail "not enough disk for the build"
  free_ok "$(docker info -f '{{.DockerRootDir}}' 2>/dev/null || echo /var/lib/docker)" \
    || fail "not enough disk for the build"
  git clone -q --no-checkout "$CHECKOUT" "$work/src" || fail "cannot clone $CHECKOUT"
  git -C "$work/src" -c advice.detachedHead=false checkout -q --detach "$sha" \
    || fail "no commit $sha in $CHECKOUT"
  log "commit: $(git -C "$work/src" log -1 --format='%h %s')"
  # The clone has the checkout's tags; the published ones too, when the remote answers.
  url=$(git -C "$CHECKOUT" remote get-url origin 2>/dev/null || true)
  # A remote that does not answer within a minute is skipped, not waited on.
  if [ -n "$url" ] && ! GIT_TERMINAL_PROMPT=0 timeout 60 git -C "$work/src" fetch -q --tags "$url" 2>/dev/null; then
    log "commit: could not fetch tags from $url; using the checkout's"
  fi
  # The last release tag, vX.Y.Z exactly: not a pre-release (vX.Y.Z-rc1) or another v-name.
  tag=$(git -C "$work/src" describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*-*' \
    --exclude 'v*[!0-9.]*' HEAD 2>/dev/null || true)
  version=${tag:-v0.0.0}-main.$short

  want=$(awk '$1 == "toolchain" { sub(/^go/, "", $2); print $2 }' "$work/src/go.mod")
  case "$GO_IMAGE" in
    "golang:$want@"*) ;;
    *) fail "go.mod wants Go ${want:-?}, but this script builds with $GO_IMAGE" ;;
  esac

  log "build: scripts/release.sh $version in $GO_IMAGE"
  docker rm -f "superbench-ci-$short" >/dev/null 2>&1 || true
  if ! docker run --rm --name "superbench-ci-$short" \
    -v "$work/src:/w" -v "$GO_CACHE:/root/.cache" -w /w \
    -e GOCACHE=/root/.cache/go-build -e GOMODCACHE=/root/.cache/mod -e GOTOOLCHAIN=local \
    "$GO_IMAGE" bash scripts/release.sh "$version"; then
    fail "the release build failed; $work is left for the next run"
  fi
  local dist=$work/src/dist
  [ -s "$dist/superbench_linux_amd64.tar.gz" ] && [ -s "$dist/SHA256SUMS" ] \
    || fail "the build left no archive in $dist"

  log "upgrade: upgrade.sh from the built archive"
  install -d -m 700 "$work/upgrade"
  tar -xzf "$dist/superbench_linux_amd64.tar.gz" -C "$work/upgrade" upgrade.sh \
    || fail "the archive has no upgrade.sh"
  set +e
  bash "$work/upgrade/upgrade.sh" "$dist"
  status=$?
  set -e
  [ "$status" = 0 ] || fail "upgrade.sh exited $status" "$status"

  front "$work"
  rm -rf "$work"
  log "staged $short"
}

# front <work>: refresh the workspace front from deploy.env; KEY=VALUE lines, read, never sourced.
front() {
  local work=$1 line front_uid had_prev=0
  local FRONT_UNIT="" FRONT_USER="" FRONT_BIN="" FRONT_URL=""
  if [ ! -f "$FRONT_ENV" ]; then
    log "front: no $FRONT_ENV, skipped"
    return 0
  fi
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      FRONT_UNIT=*) FRONT_UNIT=${line#*=} ;;
      FRONT_USER=*) FRONT_USER=${line#*=} ;;
      FRONT_BIN=*) FRONT_BIN=${line#*=} ;;
      FRONT_URL=*) FRONT_URL=${line#*=} ;;
    esac
  done < "$FRONT_ENV"
  [[ "$FRONT_UNIT" =~ ^[A-Za-z0-9@._-]+\.service$ ]] || fail "front: FRONT_UNIT '$FRONT_UNIT' in $FRONT_ENV is not a unit name"
  [[ "$FRONT_USER" =~ ^[a-z_][a-z0-9_-]*$ ]] && id -u "$FRONT_USER" >/dev/null 2>&1 \
    || fail "front: FRONT_USER '$FRONT_USER' in $FRONT_ENV is not a user here"
  [[ "$FRONT_BIN" =~ ^/[A-Za-z0-9/._-]+$ ]] && [ -d "$(dirname "$FRONT_BIN")" ] \
    || fail "front: FRONT_BIN '$FRONT_BIN' in $FRONT_ENV is not a path in an existing directory"
  [[ "$FRONT_URL" =~ ^https://[A-Za-z0-9.-]+(:[0-9]+)?$ ]] || fail "front: FRONT_URL '$FRONT_URL' in $FRONT_ENV is not https://<host>"
  front_uid=$(id -u "$FRONT_USER")

  user_systemctl() {
    (cd / && runuser -u "$FRONT_USER" -- env XDG_RUNTIME_DIR="/run/user/$front_uid" \
      DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$front_uid/bus" systemctl --user "$@")
  }
  # /healthz answers "ok", and / sends a signed-out viewer to /signin; within about a minute.
  front_check() {
    local health to
    for _ in $(seq 1 30); do
      health=$(curl -s -m 5 "$FRONT_URL/healthz" || true)
      to=$(curl -s -m 5 -o /dev/null -w '%{http_code} %{redirect_url}' "$FRONT_URL/" || true)
      if [ "$health" = ok ] && [[ "$to" == "302 $FRONT_URL/signin"* ]]; then
        log "front: $FRONT_URL/healthz ok; / -> ${to#302 }"
        return 0
      fi
      sleep 2
    done
    log "front: $FRONT_URL/healthz '${health:-no answer}'; / '${to:-no answer}'"
    return 1
  }

  local new_bin=/usr/local/bin/bench-web
  head -c 4 "$new_bin" | grep -q $'\x7fELF' || fail "front: $new_bin is not an executable"
  if cmp -s "$new_bin" "$FRONT_BIN" && user_systemctl is-active -q "$FRONT_UNIT"; then
    log "front: $FRONT_BIN is already this build and $FRONT_UNIT is active; not restarted"
    front_check || fail "front: the check failed"
    return 0
  fi

  if [ -f "$FRONT_BIN" ]; then cp -p "$FRONT_BIN" "$work/front-prev"; had_prev=1; fi
  { install -o root -g root -m 755 "$new_bin" "$FRONT_BIN.new" && mv -f "$FRONT_BIN.new" "$FRONT_BIN"; } \
    || fail "front: cannot replace $FRONT_BIN"
  log "front: $FRONT_BIN replaced; restarting $FRONT_UNIT as $FRONT_USER"
  if user_systemctl restart "$FRONT_UNIT" && front_check; then
    return 0
  fi

  [ "$had_prev" = 1 ] || fail "front: the new bench-web failed its check, and there was no previous one to put back"
  log "front: putting the previous bench-web back"
  { install -o root -g root -m 755 "$work/front-prev" "$FRONT_BIN.new" && mv -f "$FRONT_BIN.new" "$FRONT_BIN"; } \
    || fail "front: the new bench-web failed its check, and the previous one could not be put back"
  if user_systemctl restart "$FRONT_UNIT" && front_check; then
    fail "front: the new bench-web failed its check; the previous one is back and answers"
  fi
  fail "front: the new bench-web failed its check, and the previous one does not answer either"
}

# The whole body is in functions, read before anything runs: the file can change under a
# running deploy without changing what it does.
main() {
  if [ $# -ne 1 ] || ! [[ "$1" =~ ^[0-9a-f]{40}$ ]]; then
    echo "usage: deploy.sh <40-hex sha>" >&2
    exit 2
  fi
  [ "$(id -u)" = 0 ] || { echo "deploy.sh runs as root" >&2; exit 2; }
  install -d -m 700 "$WORK_ROOT"
  local logfile old
  logfile=$WORK_ROOT/$(date -u +%Y%m%dT%H%M%SZ)-${1:0:7}.log
  (umask 077 && : > "$logfile")
  # Older logs beyond the newest KEEP_LOGS, by their exact names (the names sort by age).
  while IFS= read -r old; do
    [ -n "$old" ] && rm -f "$WORK_ROOT/$old"
  done < <(find "$WORK_ROOT" -maxdepth 1 -type f -name '*.log' -printf '%f\n' | LC_ALL=C sort | head -n "-$KEEP_LOGS")
  # tee -p keeps writing the log when stdout closes.
  { log "log: $logfile"; deploy "$1"; } 2>&1 | tee -p -a "$logfile"
  exit "${PIPESTATUS[0]}"
}

main "$@"
