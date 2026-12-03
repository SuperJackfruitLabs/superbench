#!/bin/sh
# The page app: install exactly the locked tree, run its tests, rebuild it and
# fail if the committed internal/webui/dist differs from the fresh build.
set -eu
cd "$(dirname "$0")/.."
kept=$(mktemp -d)
trap 'rm -rf "$kept"' EXIT
cp -R internal/webui/dist "$kept/dist"
(cd web/app && npm ci --no-audit --no-fund && npm test && npm run build)
if ! diff -r "$kept/dist" internal/webui/dist >/dev/null; then
  echo "internal/webui/dist differs from a fresh build of web/app; run 'npm run build' in web/app and commit internal/webui/dist:" >&2
  diff -rq "$kept/dist" internal/webui/dist >&2 || true
  exit 1
fi
echo "internal/webui/dist matches a fresh build"
