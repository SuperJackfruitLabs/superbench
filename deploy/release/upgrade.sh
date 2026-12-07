#!/usr/bin/env bash
#
# upgrade.sh <dir>: upgrade this bench host to the release in <dir>, or roll back.
#
# <dir> holds superbench_linux_amd64.tar.gz and the release's SHA256SUMS; only the amd64
# archive's line is checked. The script runs as root on the bench host, and every deploy
# (staging and production) goes through it. It ships at the top of the release archive,
# next to the six commands and deploy/linux/, so a host runs the upgrade code of the
# version it installs.
#
# Steps: verify the archive; unpack it; refuse a downgrade; record the installed
# executables' sums; refuse when a packaged file other than the executables differs; record
# whether superbench-web is active and the holds benchd reports (as late as possible, just
# before the stop); stop benchd; back up the state directory and /etc/superbench; install
# with the archive's deploy/linux/install.py --upgrade; migrate as superbench; start; wait
# for /healthz; run the host self-check; check the holds; restart superbench-web if it was
# active. Any failure after the stop puts the previous executables, the pre-upgrade state
# and /etc/superbench back, starts benchd and waits for it to be healthy.
#
# The same build again: when the installed executables already are this build, nothing
# is stopped or backed up, but the host must still work. If benchd is not active (a run
# that died between the stop and the start), it is migrated and started; then /healthz and
# the self-check must pass, and superbench-web is started again if it is enabled. There
# is no previous build to return to: a failure (or a signal) here exits 1 only when benchd
# is still active and healthy, and 3 otherwise.
#
# Refusals before the stop (exit 1, nothing changed):
# - A downgrade: when both the installed and the new version are plain X.Y.Z and the new
#   one sorts lower. Other versions (staging's <tag>-main.<sha>) are not ordered.
# - A packaged file that differs: install.py --upgrade replaces only the executables, so a
#   release that changes a unit, the start wrapper, the sudo rule, sysusers or tmpfiles is
#   upgraded by hand (the archive's installer with --upgrade, after reviewing the changed
#   files). deploy/linux/upgrade_check.py names each file, from install.py's own list.
#
# Holds: benchd leases have no expiry; a lease ends only when it is released or reclaimed.
# Every (key, holder) pair benchd lists just before the stop must be listed after the
# start, with the same holder, or the upgrade rolls back. The one exception is the
# "initialization" holder: benchd holds that lease itself while it prepares a workspace and
# ends it on its own, so its disappearing is not a lost hold.
#
# Exit status:
#   0  upgraded, or the host already runs this build and is healthy;
#   1  not upgraded: refused before benchd stopped (nothing changed; a host whose benchd
#      does not answer is refused here), or rolled back to the previous build, which is
#      running and healthy;
#   2  usage error: wrong arguments, or not root;
#   3  the rollback failed, or a rerun of the same build left benchd unhealthy; the host
#      needs a person. The working files stay in /var/tmp/superbench-upgrade.*.
# Output: one "upgrade: <step>: <detail>" line per step on stdout; the first names the log,
# /var/backups/superbench-deploy-<ts>.log (mode 0600, always a new file), which also holds
# the output of every command run. After a failed step the last lines of that output follow
# on stdout as "upgrade: | <line>". A closed stdout (a dropped ssh channel) does not stop
# the script. The last line is
# "upgrade: done <old> -> <new>", "upgrade: rolled back to <old>" or "upgrade: ROLLBACK FAILED".
#
# Backups: the state directory goes to /var/backups/superbench-deploy-<UTC ts>, each file
# in /etc/superbench to <file>.pre-deploy-<ts>, and the replaced executables to
# /var/lib/superbench-upgrade/deploy-<ts>. After a deploy or a rollback, the newest five
# sets are kept (and the newest twenty logs); older ones are deleted by their exact names.
#
# SB_ROOT (default /) is the root every path above lives under. It exists for the tests,
# which point it at a temporary directory. systemctl, bench, curl, sudo, sleep, date and
# python3 are taken from PATH.
set -uo pipefail
umask 022
trap '' PIPE

if [ $# -ne 1 ] || [ ! -d "$1" ]; then
  echo "usage: upgrade.sh <dir>   (<dir> holds superbench_linux_amd64.tar.gz and SHA256SUMS)" >&2
  exit 2
fi
DIR="$(cd "$1" && pwd)"

R="${SB_ROOT:-/}"
R="${R%/}"
if [ -z "$R" ] && [ "$(id -u)" != 0 ]; then
  echo "upgrade.sh runs as root" >&2
  exit 2
fi

readonly ARCHIVE="superbench_linux_amd64.tar.gz"
readonly NAMES="bench benchd bench-web bench-quota bench-payload bench-sftp"
readonly STATE="$R/var/lib/superbench/state"
readonly ETC="$R/etc/superbench"
readonly SOCK="$R/run/superbench/benchd.sock"
readonly BACKUPS="$R/var/backups"
readonly UPGRADES="$R/var/lib/superbench-upgrade"
# Present from the stop until the run ends when superbench-web was active before it: a rerun
# that finishes a dead run forward starts superbench-web again only when this says it ran.
readonly WEB_MARK="$UPGRADES/web-was-active"
readonly KEEP=5
readonly KEEP_LOGS=20
readonly HEALTH_SECONDS=30

OLD="unknown"
NEW="unknown"
work=""
STOPPED=0      # benchd was stopped by this run
SAVED=0        # the state backup is complete
MIGRATED=0     # bench migrate ran (or was attempted)
WEB_ACTIVE=0   # superbench-web was active before the stop
FORWARD=0      # finishing a dead run of the same build forward (migrate, start)
ETC_COPIES=()  # files in /etc/superbench copied to <file>.pre-deploy-<ts>

TS="$(date -u +%Y%m%dT%H%M%SZ)"
# The log holds every command's output: create it new (noclobber: never an existing file
# or a symlink), readable by root only. A second run in the same second gets its pid.
new_log() { (umask 077 && set -o noclobber && : > "$1") 2>/dev/null; }
LOG="$BACKUPS/superbench-deploy-$TS.log"
mkdir -p "$BACKUPS" 2>/dev/null
if ! new_log "$LOG"; then
  LOG="$BACKUPS/superbench-deploy-$TS.$$.log"
  if ! new_log "$LOG"; then
    echo "upgrade: log: FAILED cannot create a new log in $BACKUPS"
    echo "upgrade: refused: nothing changed"
    echo "upgrade: rolled back to unknown"
    exit 1
  fi
fi
# Step lines go to the caller (fd 3) and the log; everything else goes to the log only.
exec 3>&1 >> "$LOG" 2>&1

# to_caller: copy stdin to the caller. An external cat does the writing, so a closed
# caller (a dropped ssh channel) never leaves a half-written buffer in this shell.
to_caller() { cat >&3 2>/dev/null; }

say() {
  printf 'upgrade: %s\n' "$*"
  printf 'upgrade: %s\n' "$*" | to_caller
}

# show_output: after a failed step, the last lines commands wrote to the log.
show_output() {
  grep -v '^upgrade: ' "$LOG" | tail -n 20 | sed 's/^/upgrade: | /' | to_caller
}
say "log: $LOG"

target() {
  case "$1" in
    bench|benchd|bench-web) echo "$R/usr/local/bin/$1" ;;
    *) echo "$R/usr/local/libexec/$1" ;;
  esac
}

digest() { sha256sum < "$1" | cut -d' ' -f1; }

# installed_sums: sha256sum lines for the six installed executables; fails if one is missing.
installed_sums() {
  local n f
  for n in $NAMES; do
    f="$(target "$n")"
    [ -f "$f" ] || { echo "missing $f" >&2; return 1; }
    printf '%s  %s\n' "$(digest "$f")" "$n"
  done
}

# plain_version: X.Y.Z, nothing more.
plain_version() { [[ "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; }

# older <a> <b>: true when plain version a sorts below plain version b.
older() {
  local a b i
  IFS=. read -r -a a <<< "$1"
  IFS=. read -r -a b <<< "$2"
  for i in 0 1 2; do
    [ "$((10#${a[$i]}))" -lt "$((10#${b[$i]}))" ] && return 0
    [ "$((10#${a[$i]}))" -gt "$((10#${b[$i]}))" ] && return 1
  done
  return 1
}

version_of() { "$@" version 2>/dev/null | sed -n 's/^bench //p'; }

# holds: "key<TAB>holder" for every leased bench, from benchd's own read API.
holds() {
  local out
  out="$(bench workspace status --socket "$SOCK")" || return 1
  printf '%s' "$out" | python3 -c '
import json, sys
response = json.load(sys.stdin)
if response.get("ok") is not True:
    sys.exit(1)
for item in response["result"]["benches"]:
    lease = item.get("lease")
    if lease:
        print(item["key"] + "\t" + lease["holder"])
' | LC_ALL=C sort
}

# wait_health: poll benchd's /healthz on its socket for HEALTH_SECONDS (at most 60 tries).
wait_health() {
  local tries=0 deadline=$((SECONDS + HEALTH_SECONDS))
  while [ "$tries" -lt 60 ] && [ "$SECONDS" -lt "$deadline" ]; do
    if curl -sf --max-time 2 --unix-socket "$SOCK" http://benchd/healthz >/dev/null; then
      return 0
    fi
    tries=$((tries + 1))
    sleep 0.5
  done
  return 1
}

# restart_web: superbench-web needs benchd (Requires=), so stopping benchd stopped it.
# Start it again when it was active before; fails only when that restart fails.
restart_web() {
  [ "$WEB_ACTIVE" = 1 ] || return 0
  if systemctl restart superbench-web; then
    say "web: superbench-web restarted"
    return 0
  fi
  say "web: superbench-web did not restart"
  return 1
}

# doctor: the host self-check. benchd is active, the installed bench is the expected build,
# and benchd answers its host status.
doctor() {
  local running
  systemctl is-active --quiet superbench || { echo "superbench is not active"; return 1; }
  running="$(version_of bench)"
  [ "$running" = "$1" ] || { echo "bench reports '$running', not $1"; return 1; }
  bench workspace host_status --socket "$SOCK" >&2 || { echo "bench workspace host_status failed"; return 1; }
}

# names_beyond <regex> <keep>: names in BACKUPS matching regex, oldest first, except the newest <keep>.
names_beyond() {
  local f names=()
  for f in "$BACKUPS"/superbench-deploy-*; do
    [[ "${f##*/}" =~ $1 ]] && names+=("${f##*/}")
  done
  # The names differ only in fixed-width UTC timestamps, so name order is age order.
  printf '%s\n' "${names[@]+"${names[@]}"}" | sed '/^$/d' | LC_ALL=C sort \
    | awk -v keep="$2" '{ name[NR] = $0 } END { for (i = 1; i <= NR - keep; i++) print name[i] }'
}

# prune: keep the newest KEEP backup sets and KEEP_LOGS logs; delete the rest by exact name.
prune() {
  local name old f pruned=0
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    old="${name#superbench-deploy-}"
    rm -rf -- "$BACKUPS/superbench-deploy-$old" "$UPGRADES/deploy-$old" "$STATE.failed-deploy-$old"
    for f in "$ETC"/*.pre-deploy-"$old"; do
      [ -f "$f" ] && rm -f -- "$f"
    done
    pruned=$((pruned + 1))
  done < <(names_beyond '^superbench-deploy-[0-9]{8}T[0-9]{6}Z$' "$KEEP")
  while IFS= read -r name; do
    [ -n "$name" ] && rm -f -- "$BACKUPS/$name"
  done < <(names_beyond '^superbench-deploy-[0-9]{8}T[0-9]{6}Z(\.[0-9]+)?\.log$' "$KEEP_LOGS")
  say "prune: removed $pruned old backup sets, kept $KEEP"
}

# shellcheck disable=SC2329  # invoked by the EXIT trap
on_exit() {
  # After a failure a person must look at, the working files stay for them.
  [ $? != 3 ] && [ -n "$work" ] && rm -rf -- "$work"
}

# give_up: the host needs a person.
give_up() {
  [ -n "$work" ] && say "kept: working files in $work"
  say "ROLLBACK FAILED"
  exit 3
}
trap on_exit EXIT

finish_rollback() {
  if [ "$1" = ok ]; then
    rm -f -- "$WEB_MARK"
    prune
    say "rolled back to $OLD"
    exit 1
  fi
  give_up
}

# refuse: a failure before benchd stopped. Nothing on the host changed.
refuse() {
  show_output
  say "$1: FAILED $2"
  say "refused: nothing changed"
  say "rolled back to $OLD"
  exit 1
}

# restart_unchanged: the backup failed after the stop. Nothing was installed or migrated;
# drop the partial backups and start the old build again.
restart_unchanged() {
  trap '' INT TERM HUP
  show_output
  say "$1: FAILED $2"
  local f result=ok
  rm -rf -- "$BACKUPS/superbench-deploy-$TS"
  for f in "${ETC_COPIES[@]+"${ETC_COPIES[@]}"}"; do rm -f -- "$f.pre-deploy-$TS"; done
  [ -n "${3:-}" ] && rm -f -- "$3"
  if systemctl start superbench && wait_health; then
    say "restart: benchd healthy on $OLD"
    restart_web || result=failed
  else
    say "restart: benchd is not healthy"
    result=failed
  fi
  finish_rollback "$result"
}

# rollback: a failure after benchd stopped. Put back the previous executables, the
# pre-upgrade state (if the migration may have touched it) and /etc/superbench, then start.
rollback() {
  trap '' INT TERM HUP
  show_output
  say "$1: FAILED $2"
  local n f want src result=ok
  if ! systemctl stop superbench; then
    say "rollback: benchd did not stop; leaving files alone"
    finish_rollback failed
  fi
  for n in $NAMES; do
    f="$(target "$n")"
    want="$(awk -v n="$n" '$2 == n {print $1}' "$work/prev.sums")"
    [ -f "$f" ] && [ "$(digest "$f")" = "$want" ] && continue
    src="$UPGRADES/deploy-$TS/$n"
    if [ -f "$src" ] && [ "$(digest "$src")" = "$want" ] \
        && cp -- "$src" "$f.rollback-$TS" && chmod 755 "$f.rollback-$TS" && mv -f -- "$f.rollback-$TS" "$f"; then
      say "rollback: restored $n"
    else
      rm -f -- "$f.rollback-$TS"
      say "rollback: could not restore $n from $src"
    fi
  done
  # The one verdict on the executables: all six must be the previous build again.
  if ! installed_sums | cmp -s - "$work/prev.sums"; then
    say "rollback: the installed executables are not the previous build"
    result=failed
  fi
  if [ "$MIGRATED" = 1 ]; then
    if [ "$SAVED" = 1 ] && mv -- "$STATE" "$STATE.failed-deploy-$TS" && cp -a -- "$BACKUPS/superbench-deploy-$TS" "$STATE"; then
      say "rollback: state restored from $BACKUPS/superbench-deploy-$TS (the failed state is $STATE.failed-deploy-$TS)"
    else
      say "rollback: could not restore the state directory"
      result=failed
    fi
  fi
  for f in "${ETC_COPIES[@]+"${ETC_COPIES[@]}"}"; do
    cp -a -- "$f.pre-deploy-$TS" "$f" || { say "rollback: could not restore $f"; result=failed; }
  done
  if [ "$result" != ok ]; then
    finish_rollback failed
  fi
  if ! { systemctl start superbench && wait_health; }; then
    say "rollback: benchd is not healthy"
    finish_rollback failed
  fi
  say "rollback: benchd healthy on $OLD"
  restart_web || finish_rollback failed
  finish_rollback ok
}

# shellcheck disable=SC2329  # invoked by the trap below
interrupted() {
  if [ "$FORWARD" = 1 ]; then
    forward_failed interrupted "by a signal"
  fi
  if [ "$STOPPED" = 0 ]; then
    refuse interrupted "by a signal"
  elif [ "$SAVED" = 0 ] && [ "$MIGRATED" = 0 ]; then
    restart_unchanged interrupted "by a signal"
  fi
  rollback interrupted "by a signal"
}
trap interrupted INT TERM HUP

# --- before the stop: any failure here changes nothing -------------------------------

OLD="$(version_of bench)"
[ -n "$OLD" ] || { OLD="unknown"; refuse version "the installed bench does not report its version"; }
say "installed: $OLD"

want="$(awk -v n="$ARCHIVE" '$2 == n || $2 == "*" n {print $1}' "$DIR/SHA256SUMS" 2>/dev/null)"
[ -f "$DIR/$ARCHIVE" ] || refuse verify "no $ARCHIVE in $DIR"
got="$(digest "$DIR/$ARCHIVE")"
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  refuse verify "$ARCHIVE does not match $DIR/SHA256SUMS"
fi
say "verify: $ARCHIVE matches SHA256SUMS"

mkdir -p "$R/var/tmp" || refuse unpack "cannot create $R/var/tmp"
work="$(mktemp -d "$R/var/tmp/superbench-upgrade.XXXXXX")" || refuse unpack "no temporary directory"
if ! { mkdir "$work/x" && tar -xzf "$DIR/$ARCHIVE" -C "$work/x" --no-same-owner; }; then
  refuse unpack "cannot unpack $ARCHIVE"
fi
for n in $NAMES; do
  [ -f "$work/x/$n" ] || refuse unpack "the archive has no $n"
done
[ -f "$work/x/deploy/linux/install.py" ] || refuse unpack "the archive has no deploy/linux/install.py"
NEW="$(version_of "$work/x/bench")"
[ -n "$NEW" ] || { NEW="unknown"; refuse unpack "the archive's bench does not report its version"; }
# shellcheck disable=SC2086  # NAMES is a fixed word list
(cd "$work/x" && sha256sum $NAMES) > "$work/new.sums" || refuse unpack "cannot hash the archive's executables"
say "unpack: $NEW"
if plain_version "$OLD" && plain_version "$NEW" && older "$NEW" "$OLD"; then
  refuse downgrade "$NEW is older than the installed $OLD"
fi

DATA="$(python3 -c '
import json, os, sys
path = sys.argv[1]
if not os.path.exists(path):
    print("/srv/superbench-data")
else:
    print(json.load(open(path)).get("data_root") or "/srv/superbench-data")
' "$ETC/activation.json")" || refuse config "cannot read $ETC/activation.json"
say "config: data root $DATA"

installed_sums > "$work/prev.sums" || refuse previous "an installed executable is missing; install with deploy/linux/install.py"
# forward_failed: the same-build path failed. There is no previous build to return to;
# report whether benchd is up, and exit 1 only when it is active and healthy.
forward_failed() {
  trap '' INT TERM HUP
  show_output
  say "$1: FAILED $2"
  if [ "$FORWARD" = 1 ] && systemctl is-active --quiet superbench && wait_health; then
    say "same: benchd healthy on $OLD; rerun to finish"
    say "rolled back to $OLD"
    exit 1
  fi
  say "same: benchd is not running healthy"
  give_up
}

if cmp -s "$work/prev.sums" "$work/new.sums"; then
  say "same: the installed executables already are $NEW"
  [ -e "$WEB_MARK" ] && WEB_ACTIVE=1
  if ! systemctl is-active --quiet superbench; then
    # A run that died between the stop and the start: finish it forward. Stopping benchd
    # stopped superbench-web too; the dead run's mark says whether it ran.
    FORWARD=1
    sudo -u superbench bench migrate --state "$STATE" --data "$R$DATA" || forward_failed same "bench migrate"
    say "same: migrated"
    systemctl start superbench || forward_failed same "systemctl start superbench"
    say "same: benchd started"
  fi
  wait_health || forward_failed same "/healthz did not answer within $HEALTH_SECONDS s"
  detail="$(doctor "$NEW")" || forward_failed same "doctor: $detail"
  restart_web || forward_failed same "systemctl restart superbench-web"
  FORWARD=0
  rm -f -- "$WEB_MARK"
  say "same: healthy, nothing to do"
  say "done $OLD -> $NEW"
  exit 0
fi
say "previous: recorded the installed executables' sums"

if ! differs="$(python3 "$work/x/deploy/linux/upgrade_check.py" --root "${R:-/}")"; then
  while IFS= read -r line; do
    [ -n "$line" ] && say "refused: $line; upgrade by hand"
  done <<< "$differs"
  refuse packaged "this release changes a packaged file; see deploys.md"
fi
say "packaged: the installed files match this release's"

if [ -e "$BACKUPS/superbench-deploy-$TS" ] || [ -e "$UPGRADES/deploy-$TS" ]; then
  refuse backup "a backup named $TS exists already"
fi
if ! { [ -d "$UPGRADES" ] || mkdir -m 700 "$UPGRADES"; }; then
  refuse backup "cannot create $UPGRADES"
fi

systemctl is-active --quiet superbench-web && WEB_ACTIVE=1
holds > "$work/holds.before" || refuse holds "benchd did not list its benches"
say "holds: $(wc -l < "$work/holds.before" | tr -d ' ') held before the stop"

# --- the stop: from here a failure rolls back ----------------------------------------

if [ "$WEB_ACTIVE" = 1 ]; then
  : > "$WEB_MARK" || refuse web "cannot write $WEB_MARK"
else
  rm -f -- "$WEB_MARK" || refuse web "cannot remove $WEB_MARK"
fi
STOPPED=1
systemctl stop superbench || rollback stop "systemctl stop superbench"
say "stop: benchd stopped"

cp -a -- "$STATE" "$BACKUPS/superbench-deploy-$TS" || restart_unchanged backup "copying $STATE to $BACKUPS/superbench-deploy-$TS"
SAVED=1
for f in "$ETC"/*; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  case "$f" in *.pre-deploy-*) continue ;; esac
  cp -a -- "$f" "$f.pre-deploy-$TS" || { SAVED=0; restart_unchanged backup "copying $f" "$f.pre-deploy-$TS"; }
  ETC_COPIES+=("$f")
done
say "backup: state in $BACKUPS/superbench-deploy-$TS, ${#ETC_COPIES[@]} files of $ETC as *.pre-deploy-$TS"

python3 "$work/x/deploy/linux/install.py" --bin-dir "$work/x" --root "${R:-/}" --managed \
  --upgrade --previous "$work/prev.sums" --sums "$work/new.sums" --backup "$UPGRADES/deploy-$TS" \
  || rollback install "install.py --upgrade"
say "install: replaced executables saved in $UPGRADES/deploy-$TS"

MIGRATED=1
sudo -u superbench bench migrate --state "$STATE" --data "$R$DATA" || rollback migrate "bench migrate"
say "migrate: complete"

systemctl start superbench || rollback start "systemctl start superbench"
say "start: benchd started"

wait_health || rollback health "/healthz did not answer within $HEALTH_SECONDS s"
say "health: /healthz ok"

detail="$(doctor "$NEW")" || rollback doctor "$detail"
say "doctor: active, $NEW, host status ok"

holds > "$work/holds.after" || rollback holds "benchd did not list its benches"
lost="$(LC_ALL=C comm -23 "$work/holds.before" "$work/holds.after" | awk -F'\t' '$2 != "initialization"')"
[ -z "$lost" ] || rollback holds "lost: $(printf '%s' "$lost" | tr '\t\n' '= ')"
say "holds: every hold survived"

restart_web || rollback web "systemctl restart superbench-web"

rm -f -- "$WEB_MARK"
prune
say "done $OLD -> $NEW"
exit 0
