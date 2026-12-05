#!/usr/bin/env bash
#
# deploy.sh <40-hex sha>: deploy a main commit of SuperBench to the staging plane.
#
# Runs as root on the staging host, from that commit: the staging door
# (`superbench <sha>` on the CI staging key) checks that the commit is on main in the checkout
# /opt/suite-staging/superbench and runs this file as it is in that commit.
#
# Steps:
#   1. A fresh clone of the commit under /var/tmp/superbench-deploy/<sha>. It is a clone, not a
#      worktree, so the build container sees a whole repository with the one directory mounted.
#   2. The release build: scripts/release.sh v0.0.0-main.<short sha>, in the public Go image the
#      CI's check job matches (Go from go.mod's toolchain line; the build needs nothing else), with
#      the Go caches in the volume superbench-ci-gocache. The result is dist/ with the archive and
#      SHA256SUMS, as a release ships them.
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
# Output: "deploy: <step>: <detail>" lines, upgrade.sh's own lines between them. The last line is
# "deploy: staged <short sha>" or "deploy: FAILED: <why>".
# Exit status: 0 staged; upgrade.sh's status when it fails (1 rolled back, 3 needs a person);
# 1 any other failure (the build, or the front); 2 usage.
set -euo pipefail
umask 022

readonly CHECKOUT=/opt/suite-staging/superbench
readonly WORK_ROOT=/var/tmp/superbench-deploy
# golang:1.26.4, the image CI's Go matches. A commit that moves go.mod's toolchain must move this.
readonly GO_IMAGE=golang:1.26.4@sha256:f96cc555eb8db430159a3aa6797cd5bae561945b7b0fe7d0e284c63a3b291609
readonly GO_CACHE=superbench-ci-gocache
readonly FRONT_ENV=/etc/superbench-front/deploy.env

log() { echo "deploy: $*"; }
fail() { echo "deploy: FAILED: $*"; exit "${2:-1}"; }

if [ $# -ne 1 ] || ! [[ "$1" =~ ^[0-9a-f]{40}$ ]]; then
  echo "usage: deploy.sh <40-hex sha>" >&2
  exit 2
fi
readonly SHA=$1 SHORT=${1:0:7}
[ "$(id -u)" = 0 ] || { echo "deploy.sh runs as root" >&2; exit 2; }

# One deploy at a time on this host; a run's leftovers are cleared by the next one.
install -d -m 700 "$WORK_ROOT"
exec 9>"$WORK_ROOT/.lock"
flock -w 1800 9 || fail "another deploy held $WORK_ROOT/.lock for 30 minutes"
find "$WORK_ROOT" -mindepth 1 -maxdepth 1 -type d -exec rm -rf {} +
readonly WORK=$WORK_ROOT/$SHA

log "commit: $SHA"
git clone -q --no-checkout "$CHECKOUT" "$WORK/src" || fail "cannot clone $CHECKOUT"
git -C "$WORK/src" -c advice.detachedHead=false checkout -q --detach "$SHA" || fail "no commit $SHA in $CHECKOUT"
log "commit: $(git -C "$WORK/src" log -1 --format='%h %s')"

want=$(awk '$1 == "toolchain" { sub(/^go/, "", $2); print $2 }' "$WORK/src/go.mod")
case "$GO_IMAGE" in
  "golang:$want@"*) ;;
  *) fail "go.mod wants Go ${want:-?}, but this script builds with $GO_IMAGE" ;;
esac

log "build: scripts/release.sh v0.0.0-main.$SHORT in $GO_IMAGE"
if ! docker run --rm --name "superbench-ci-$SHORT" \
  -v "$WORK/src:/w" -v "$GO_CACHE:/root/.cache" -w /w \
  -e GOCACHE=/root/.cache/go-build -e GOMODCACHE=/root/.cache/mod -e GOTOOLCHAIN=local \
  "$GO_IMAGE" bash scripts/release.sh "v0.0.0-main.$SHORT"; then
  fail "the release build failed"
fi
readonly DIST=$WORK/src/dist
[ -s "$DIST/superbench_linux_amd64.tar.gz" ] && [ -s "$DIST/SHA256SUMS" ] || fail "the build left no archive in $DIST"

log "upgrade: upgrade.sh from the built archive"
install -d -m 700 "$WORK/upgrade"
tar -xzf "$DIST/superbench_linux_amd64.tar.gz" -C "$WORK/upgrade" upgrade.sh || fail "the archive has no upgrade.sh"
set +e
bash "$WORK/upgrade/upgrade.sh" "$DIST"
status=$?
set -e
[ "$status" = 0 ] || fail "upgrade.sh exited $status" "$status"

# The front. deploy.env is KEY=VALUE lines, read here, never sourced.
if [ ! -f "$FRONT_ENV" ]; then
  log "front: no $FRONT_ENV, skipped"
  rm -rf "$WORK"
  log "staged $SHORT"
  exit 0
fi
FRONT_UNIT="" FRONT_USER="" FRONT_BIN="" FRONT_URL=""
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

readonly NEW_BIN=/usr/local/bin/bench-web
head -c 4 "$NEW_BIN" | grep -q $'\x7fELF' || fail "front: $NEW_BIN is not an executable"
if cmp -s "$NEW_BIN" "$FRONT_BIN" && user_systemctl is-active -q "$FRONT_UNIT"; then
  log "front: $FRONT_BIN is already this build and $FRONT_UNIT is active; not restarted"
  front_check || fail "front: the check failed"
  rm -rf "$WORK"
  log "staged $SHORT"
  exit 0
fi

had_prev=0
if [ -f "$FRONT_BIN" ]; then cp -p "$FRONT_BIN" "$WORK/front-prev"; had_prev=1; fi
{ install -o root -g root -m 755 "$NEW_BIN" "$FRONT_BIN.new" && mv -f "$FRONT_BIN.new" "$FRONT_BIN"; } \
  || fail "front: cannot replace $FRONT_BIN"
log "front: $FRONT_BIN replaced; restarting $FRONT_UNIT as $FRONT_USER"
if user_systemctl restart "$FRONT_UNIT" && front_check; then
  rm -rf "$WORK"
  log "staged $SHORT"
  exit 0
fi

if [ "$had_prev" = 1 ]; then
  log "front: putting the previous bench-web back"
  { install -o root -g root -m 755 "$WORK/front-prev" "$FRONT_BIN.new" && mv -f "$FRONT_BIN.new" "$FRONT_BIN"; } \
    || fail "front: the new bench-web failed its check, and the previous one could not be put back"
  if user_systemctl restart "$FRONT_UNIT" && front_check; then
    fail "front: the new bench-web failed its check; the previous one is back and answers"
  fi
  fail "front: the new bench-web failed its check, and the previous one does not answer either"
fi
fail "front: the new bench-web failed its check, and there was no previous one to put back"
