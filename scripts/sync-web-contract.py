#!/usr/bin/env python3
"""Pin the committed web session, observation and stream contracts for internal/webproto."""
import hashlib
import json
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_REVISION = "8988d3adab612afa6f3197ee54abf796d0e4ae6a"
treaty = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else ROOT.parent / "treaty"
requested = sys.argv[2] if len(sys.argv) > 2 else DEFAULT_REVISION
revision = subprocess.check_output(
    ["git", "-C", str(treaty), "rev-parse", requested + "^{commit}"], text=True
).strip()
destination = ROOT / "internal/webproto/testdata"
destination.mkdir(parents=True, exist_ok=True)
source = {
    "repository": "https://forge.superjackfruit.com/SuperJackfruitLabs/treaty",
    "revision": revision,
    "status": "proposed web session, observation and stream contracts; no deployment implied",
    "files": {},
}
for canonical in [
    "schemas/superbench/observation-request.v1.json",
    "schemas/superbench/observation-response.v1.json",
    "schemas/superbench/web-session-request.v1.json",
    "schemas/superbench/web-session-response.v1.json",
    "schemas/superbench/web-config-response.v1.json",
    "fixtures/superbench-api/observations.json",
    "fixtures/superbench-api/web-sessions.json",
    "schemas/superbench/web-stream-request.v1.json",
    "schemas/superbench/web-stream-response.v1.json",
    "fixtures/superbench-api/web-stream.json",
]:
    local = canonical.rsplit("/", 1)[1]
    raw = subprocess.check_output(["git", "-C", str(treaty), "show", revision + ":" + canonical])
    (destination / local).write_bytes(raw)
    source["files"][canonical] = {"local": local, "sha256": hashlib.sha256(raw).hexdigest()}
(destination / "source.json").write_text(json.dumps(source, indent=2) + "\n")
