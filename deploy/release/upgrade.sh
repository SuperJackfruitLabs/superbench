#!/usr/bin/env bash
#
# upgrade.sh <dir>: upgrade this bench host to the release in <dir>, or roll back.
#
# <dir> holds superbench_linux_amd64.tar.gz and the release's SHA256SUMS. The script runs
# as root on the bench host, and every deploy (staging and production) goes through it.
# It ships inside the release archive, next to the six commands and deploy/linux/, so a
# host runs the upgrade code of the version it installs.
#
# Steps: verify the archive against SHA256SUMS; unpack it; stop here when the installed
# executables already are this build; record the installed executables' sums and the
# holds benchd reports; stop benchd; back up the state directory and /etc/superbench;
# install with the archive's deploy/linux/install.py --upgrade; migrate as superbench;
# start; wait for /healthz; run the host self-check; check every hold survived.
# Any failure after the stop puts the previous executables, the pre-upgrade state and
# /etc/superbench back, starts benchd and waits for it to be healthy.
#
# Exit status:
#   0  upgraded, or the host already runs this build;
#   1  not upgraded: refused before benchd stopped (nothing changed), or rolled back to
#      the previous build, which is running and healthy;
#   3  the rollback failed; the host needs a person.
# Output: one "upgrade: <step>: <detail>" line per step. The last line is
# "upgrade: done <old> -> <new>", "upgrade: rolled back to <old>" or "upgrade: ROLLBACK FAILED".
#
# Backups: the state directory goes to /var/backups/superbench-deploy-<UTC ts>, each file
# in /etc/superbench to <file>.pre-deploy-<ts>, and the replaced executables to
# /var/lib/superbench-upgrade/deploy-<ts>. A successful deploy keeps the newest five sets
# and deletes older ones by their exact names.
#
# SB_ROOT (default /) is the root every path above lives under. It exists for the tests,
# which point it at a temporary directory. systemctl, bench, curl, sudo, sleep and python3
# are taken from PATH.
set -uo pipefail
umask 022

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
readonly KEEP=5

OLD="unknown"
NEW="unknown"
TS=""
work=""
STOPPED=0      # benchd was stopped by this run
SAVED=0        # the state backup is complete
MIGRATED=0     # bench migrate ran (or was attempted)
ETC_COPIES=()  # files in /etc/superbench copied to <file>.pre-deploy-<ts>

say() { echo "upgrade: $*"; }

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

# wait_health: poll benchd's /healthz on its socket for about 30 s.
wait_health() {
  local i
  for i in $(seq 1 60); do
    if curl -sf --max-time 2 --unix-socket "$SOCK" http://benchd/healthz >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

finish_rollback() {
  if [ "$1" = ok ]; then
    say "rolled back to $OLD"
    exit 1
  fi
  say "ROLLBACK FAILED"
  exit 3
}

# refuse: a failure before benchd stopped. Nothing on the host changed.
refuse() {
  say "$1: FAILED $2"
  say "refused: nothing changed"
  say "rolled back to $OLD"
  exit 1
}

# restart_unchanged: the backup failed after the stop. Nothing was installed or migrated;
# drop the partial backups and start the old build again.
restart_unchanged() {
  trap '' INT TERM HUP
  say "$1: FAILED $2"
  local f result=ok
  [ -n "$TS" ] && rm -rf -- "$BACKUPS/superbench-deploy-$TS"
  for f in "${ETC_COPIES[@]+"${ETC_COPIES[@]}"}"; do rm -f -- "$f.pre-deploy-$TS"; done
  systemctl start superbench || result=failed
  if [ "$result" = ok ] && wait_health; then
    say "restart: benchd healthy on $OLD"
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
      result=failed
    fi
  done
  if [ "$result" = ok ] && ! installed_sums | cmp -s - "$work/prev.sums"; then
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
  if systemctl start superbench && wait_health; then
    say "rollback: benchd healthy on $OLD"
    finish_rollback ok
  fi
  say "rollback: benchd is not healthy"
  finish_rollback failed
}

# shellcheck disable=SC2329  # invoked by the trap below
interrupted() {
  if [ "$STOPPED" = 0 ]; then
    refuse interrupted "by a signal"
  elif [ "$SAVED" = 0 ] && [ "$MIGRATED" = 0 ]; then
    restart_unchanged interrupted "by a signal"
  fi
  rollback interrupted "by a signal"
}
trap interrupted INT TERM HUP
trap '[ -n "$work" ] && rm -rf -- "$work"' EXIT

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

installed_sums > "$work/prev.sums" || refuse previous "an installed executable is missing; install with deploy/linux/install.py"
if cmp -s "$work/prev.sums" "$work/new.sums"; then
  say "same: the installed executables already are $NEW; nothing to do"
  say "done $OLD -> $NEW"
  exit 0
fi
say "previous: recorded the installed executables' sums"

DATA="$(python3 -c '
import json, os, sys
path = sys.argv[1]
if not os.path.exists(path):
    print("/srv/superbench-data")
else:
    print(json.load(open(path)).get("data_root") or "/srv/superbench-data")
' "$ETC/activation.json")" || refuse config "cannot read $ETC/activation.json"
say "config: data root $DATA"

holds > "$work/holds.before" || refuse holds "benchd did not list its benches"
say "holds: $(wc -l < "$work/holds.before" | tr -d ' ') held before"

TS="$(date -u +%Y%m%dT%H%M%SZ)"
if [ -e "$BACKUPS/superbench-deploy-$TS" ] || [ -e "$UPGRADES/deploy-$TS" ]; then
  refuse backup "a backup named $TS exists already"
fi
if ! { mkdir -p "$BACKUPS" && { [ -d "$UPGRADES" ] || mkdir -m 700 "$UPGRADES"; }; }; then
  refuse backup "cannot create the backup directories"
fi

# --- the stop: from here a failure rolls back ----------------------------------------

STOPPED=1
systemctl stop superbench || rollback stop "systemctl stop superbench"
say "stop: benchd stopped"

cp -a -- "$STATE" "$BACKUPS/superbench-deploy-$TS" || restart_unchanged backup "copying $STATE to $BACKUPS/superbench-deploy-$TS"
SAVED=1
for f in "$ETC"/*; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  case "$f" in *.pre-deploy-*) continue ;; esac
  ETC_COPIES+=("$f")
  cp -a -- "$f" "$f.pre-deploy-$TS" || { SAVED=0; restart_unchanged backup "copying $f"; }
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

wait_health || rollback health "/healthz did not answer within 30 s"
say "health: /healthz ok"

# The host self-check: benchd is active, runs the new build and answers its host status.
systemctl is-active --quiet superbench || rollback doctor "superbench is not active"
running="$(version_of bench)"
[ "$running" = "$NEW" ] || rollback doctor "bench reports '$running', not $NEW"
bench workspace host_status --socket "$SOCK" > "$work/host-status.json" || rollback doctor "bench workspace host_status failed"
say "doctor: active, $NEW, host status ok"

holds > "$work/holds.after" || rollback holds "benchd did not list its benches"
lost="$(LC_ALL=C comm -23 "$work/holds.before" "$work/holds.after")"
[ -z "$lost" ] || rollback holds "lost: $(printf '%s' "$lost" | tr '\t\n' '= ')"
say "holds: every hold survived"

# Keep the newest KEEP backup sets; delete older ones by their exact names.
sets=()
for f in "$BACKUPS"/superbench-deploy-*; do
  [[ "${f##*/}" =~ ^superbench-deploy-[0-9]{8}T[0-9]{6}Z$ ]] && [ -d "$f" ] && sets+=("${f##*/}")
done
# The names differ only in their fixed-width UTC timestamps, so name order is age order.
mapfile -t sets < <(printf '%s\n' "${sets[@]+"${sets[@]}"}" | LC_ALL=C sort | sed '/^$/d')
pruned=0
for ((i = 0; i + KEEP < ${#sets[@]}; i++)); do
  old="${sets[$i]#superbench-deploy-}"
  rm -rf -- "$BACKUPS/superbench-deploy-$old" "$UPGRADES/deploy-$old" "$STATE.failed-deploy-$old"
  for f in "$ETC"/*.pre-deploy-"$old"; do
    [ -f "$f" ] && rm -f -- "$f"
  done
  pruned=$((pruned + 1))
done
say "prune: removed $pruned old backup sets, kept $KEEP"

say "done $OLD -> $NEW"
exit 0
