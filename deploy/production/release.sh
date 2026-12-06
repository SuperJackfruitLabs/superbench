#!/usr/bin/env bash
#
# release.sh v<x.y.z>: deploy a SuperBench release tag to the bench host.
#
# Runs as root on the host that holds the release door. The door (`superbench v<x.y.z>` on the CI
# release key) checks that the tag's commit is on main and runs this file as it is at that commit,
# with the tag. It builds nothing and downloads nothing: it makes one forced call to the bench
# host, whose key there runs only `superbench-upgrade v<x.y.z>`. That command downloads the tag's
# linux amd64 archive and SHA256SUMS from the release, checks one against the other and runs the
# archive's own upgrade.sh, which upgrades the host or rolls it back (see deploy/release/upgrade.sh).
#
# Where the bench host is: /etc/superbench-deploy/targets.env, written by the host's provisioning.
# It is read as KEY=VALUE lines (never sourced); blank lines and # comments are skipped, and keys
# this script does not use are ignored.
#   BENCH_SSH  the ssh destination of the bench host's upgrade key (a host or an ssh alias)
#   BENCH_KEY  the absolute path of that key
# The call is exactly
#   ssh -i "$BENCH_KEY" -o BatchMode=yes -o StrictHostKeyChecking=yes "$BENCH_SSH" v<x.y.z>
# and its output passes through.
#
# Exit status: the ssh call's own, so upgrade.sh's (0 upgraded or already there, 1 not upgraded
# or rolled back to a healthy previous build, 3 the rollback failed and the host needs a person),
# or 255 when ssh could not connect; 1 when the targets file is missing or not as above; 2 usage.
# A closed stdout (a dropped CI channel) does not stop it: broken pipes are ignored.
#
# SB_ROOT (default /) is the root the targets file is read under. It exists for the tests, which
# point it at a temporary directory; ssh is taken from PATH.
set -uo pipefail
trap '' PIPE

say() { printf 'release: %s\n' "$*" 2>/dev/null || true; }
refuse() { printf 'release: %s\n' "$*" >&2 2>/dev/null || true; exit 1; }

if [ $# -ne 1 ] || ! [[ "$1" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  printf 'usage: release.sh v<x.y.z>\n' >&2 2>/dev/null || true
  exit 2
fi
tag=$1

root=${SB_ROOT:-/}
targets="${root%/}/etc/superbench-deploy/targets.env"
[ -f "$targets" ] || refuse "no targets file $targets: this host is not set up to deploy SuperBench"

BENCH_SSH=
BENCH_KEY=
n=0
while IFS= read -r line || [ -n "$line" ]; do
  n=$((n + 1))
  case "$line" in '' | '#'*) continue ;; esac
  [[ "$line" =~ ^([A-Z_][A-Z0-9_]*)=(.*)$ ]] || refuse "$targets:$n is not KEY=VALUE"
  case "${BASH_REMATCH[1]}" in
    BENCH_SSH) BENCH_SSH=${BASH_REMATCH[2]} ;;
    BENCH_KEY) BENCH_KEY=${BASH_REMATCH[2]} ;;
  esac
done < "$targets"

# One word each, and never one ssh would read as an option.
[[ "$BENCH_SSH" =~ ^[A-Za-z0-9_][A-Za-z0-9._@-]*$ ]] || refuse "$targets: BENCH_SSH is missing or not an ssh destination"
[[ "$BENCH_KEY" =~ ^/[A-Za-z0-9._/-]+$ ]] || refuse "$targets: BENCH_KEY is missing or not an absolute path"
[ -r "$BENCH_KEY" ] || refuse "the bench host's upgrade key $BENCH_KEY is not readable"

say "upgrading the bench host to $tag"
ssh -i "$BENCH_KEY" -o BatchMode=yes -o StrictHostKeyChecking=yes "$BENCH_SSH" "$tag"
rc=$?
say "the bench host's upgrade exited $rc"
exit "$rc"
