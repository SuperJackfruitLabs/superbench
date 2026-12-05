"""upgrade.sh against a fake root, with stub systemctl, bench, curl, sudo, sleep and python3.

The stubs log what upgrade.sh asks of the host to one file, in order. Their behaviour is
set per test through STUB_* variables in the environment upgrade.sh passes on:
  STUB_HEALTH        ok (default); fail-new: /healthz fails while the new benchd is
                     installed; fail-after-stop: /healthz fails once benchd was stopped.
  STUB_HOLDS_BEFORE  JSON list of {"key", "holder"}: the holds benchd lists while the old
  STUB_HOLDS_AFTER   build, or the new build, is installed (default: both []).
"""
import hashlib
import io
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "upgrade.sh"
BIN = ("bench", "benchd", "bench-web")
LIBEXEC = ("bench-quota", "bench-payload", "bench-sftp")
NAMES = BIN + LIBEXEC
STATE_BYTES = b"pre-upgrade state\n"
PY = sys.executable

STUBS = {
    "systemctl": f"""#!{PY}
import os, sys
with open(os.environ["STUB_LOG"], "a") as log:
    log.write(" ".join(sys.argv[1:]) + "\\n")
""",
    "sudo": """#!/bin/sh
if [ "$1" = -u ]; then shift 2; fi
exec "$@"
""",
    "sleep": "#!/bin/sh\nexit 0\n",
    "bench": f"""#!{PY}
import json, os, subprocess, sys
root = os.environ["SB_ROOT"]
args = sys.argv[1:]
if args == ["version"]:
    sys.exit(subprocess.run([root + "/usr/local/bin/bench", "version"]).returncode)
with open(os.environ["STUB_LOG"], "a") as log:
    log.write(" ".join(args) + "\\n")
new = b"0.0.2" in open(root + "/usr/local/bin/benchd", "rb").read()
if args[0] == "migrate":
    state = args[args.index("--state") + 1]
    with open(state + "/bench.db", "ab") as db:
        db.write(b"migrated\\n")
elif args[:2] == ["workspace", "status"]:
    holds = json.loads(os.environ.get("STUB_HOLDS_AFTER" if new else "STUB_HOLDS_BEFORE", "[]"))
    benches = [{{"kind": "workspace", "key": h["key"], "lease": {{"holder": h["holder"], "mode": "cooperative",
               "stop_requested": False}}}} for h in holds]
    benches.append({{"kind": "workspace", "key": "idle"}})
    print(json.dumps({{"version": "2", "operation": "status", "ok": True, "result": {{"benches": benches}}}}))
elif args[:2] == ["workspace", "host_status"]:
    print(json.dumps({{"version": "2", "operation": "host_status", "ok": True,
                      "result": {{"managed": True, "data_free_bytes": 1, "state_free_bytes": 1}}}}))
else:
    sys.exit("unexpected bench call: " + " ".join(args))
""",
    "curl": f"""#!{PY}
import os, sys
root = os.environ["SB_ROOT"]
mode = os.environ.get("STUB_HEALTH", "ok")
new = b"0.0.2" in open(root + "/usr/local/bin/benchd", "rb").read()
stopped = "stop superbench" in open(os.environ["STUB_LOG"]).read().splitlines()
sys.exit(1 if mode == "fail-new" and new or mode == "fail-after-stop" and stopped else 0)
""",
    # python3: the installer is replaced by a fake that does what install.py --upgrade does
    # to the executables; every other python3 call goes to the real interpreter.
    "python3": f"""#!{PY}
import hashlib, os, shutil, sys
args = sys.argv[1:]
if not args or not args[0].endswith("/deploy/linux/install.py"):
    os.execv({PY!r}, [{PY!r}] + args)
with open(os.environ["STUB_LOG"], "a") as log:
    log.write("install.py " + " ".join(args[1:]) + "\\n")
opt = lambda name: args[args.index(name) + 1]
assert "--upgrade" in args and "--managed" in args, args
def sums(path):
    return {{name: digest for digest, name in (line.split("  ") for line in open(path).read().splitlines())}}
root, bins, backup = opt("--root"), opt("--bin-dir"), opt("--backup")
previous, incoming = sums(opt("--previous")), sums(opt("--sums"))
def target(name):
    return os.path.join(root, "usr/local/bin" if name in {BIN!r} else "usr/local/libexec", name)
def digest(path):
    return hashlib.sha256(open(path, "rb").read()).hexdigest()
for name, want in previous.items():
    if digest(target(name)) != want:
        sys.exit("installed executable is not the previous reviewed build: " + name)
for name, want in incoming.items():
    if digest(os.path.join(bins, name)) != want:
        sys.exit("incoming executable does not match: " + name)
os.mkdir(backup, 0o700)
for name in incoming:
    if incoming[name] != previous[name]:
        shutil.copyfile(target(name), os.path.join(backup, name))
        shutil.copyfile(os.path.join(bins, name), target(name))
        os.chmod(target(name), 0o755)
""",
}


def executable(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o755)


def build(name, version):
    if name == "bench":
        return f"#!/bin/sh\necho 'bench {version}'\n"
    return f"#!/bin/sh\n# {name} {version}\n"


class Upgrade(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="sb-deploy-")
        self.addCleanup(self.tmp.cleanup)
        top = Path(self.tmp.name)
        self.root = top / "root"
        for d in ("usr/local/bin", "usr/local/libexec", "var/lib/superbench/state", "etc/superbench",
                  "var/backups", "var/tmp", "run/superbench"):
            (self.root / d).mkdir(parents=True)
        for name in NAMES:
            executable(self.path(name), build(name, "0.0.1"))
        (self.root / "var/lib/superbench/state/bench.db").write_bytes(STATE_BYTES)
        (self.root / "etc/superbench/activation.json").write_text('{"data_root": "/srv/superbench-data"}\n')
        (self.root / "etc/superbench/remote-policy.json").write_text("{}\n")
        self.previous = self.executables()
        self.stubs = top / "stubs"
        for name, text in STUBS.items():
            executable(self.stubs / name, text)
        self.log = top / "stub.log"
        self.log.write_text("")
        self.release = top / "release"

    def path(self, name):
        return self.root / ("usr/local/bin" if name in BIN else "usr/local/libexec") / name

    def executables(self):
        return {name: self.path(name).read_bytes() for name in NAMES}

    def make_release(self, version="0.0.2"):
        """The release dir: an archive of stub executables plus deploy/linux/install.py, and its sums."""
        self.release.mkdir()
        self.incoming = {name: build(name, version).encode() for name in NAMES}
        archive = self.release / "superbench_linux_amd64.tar.gz"
        with tarfile.open(archive, "w:gz") as tar:
            files = dict(self.incoming)
            files["deploy/linux/install.py"] = b"# the stub python3 stands in for the installer\n"
            for name, data in files.items():
                info = tarfile.TarInfo(name)
                info.size, info.mode = len(data), 0o755
                tar.addfile(info, io.BytesIO(data))
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        (self.release / "SHA256SUMS").write_text(digest + "  superbench_linux_amd64.tar.gz\n")
        return archive

    def run_upgrade(self, **stub):
        env = dict(os.environ, SB_ROOT=str(self.root), STUB_LOG=str(self.log),
                   PATH=str(self.stubs) + os.pathsep + os.environ["PATH"], **stub)
        result = subprocess.run(["bash", str(SCRIPT), str(self.release)], env=env,
                                capture_output=True, text=True, timeout=60)
        self.lines = result.stdout.splitlines()
        return result

    def calls(self):
        return self.log.read_text().splitlines()

    def assert_exit(self, result, code):
        self.assertEqual(result.returncode, code, "stdout:\n" + result.stdout + "\nstderr:\n" + result.stderr)
        for line in self.lines:
            self.assertTrue(line.startswith("upgrade: "), line)

    def assert_previous_state(self):
        self.assertEqual(self.executables(), self.previous)
        self.assertEqual((self.root / "var/lib/superbench/state/bench.db").read_bytes(), STATE_BYTES)

    def test_upgrade_ok(self):
        self.make_release()
        result = self.run_upgrade(STUB_HOLDS_BEFORE='[{"key":"a","holder":"h1"}]',
                                  STUB_HOLDS_AFTER='[{"key":"a","holder":"h1"},{"key":"b","holder":"h2"}]')
        self.assert_exit(result, 0)
        self.assertEqual(self.executables(), self.incoming)
        steps = [c for c in self.calls() if c in ("stop superbench", "start superbench")
                 or c.startswith(("migrate ", "workspace host_status"))]
        self.assertEqual([s.split(" --")[0] for s in steps],
                         ["stop superbench", "migrate", "start superbench", "workspace host_status"])
        self.assertIn("migrate --state %s/var/lib/superbench/state --data %s/srv/superbench-data"
                      % (self.root, self.root), self.calls())
        self.assertEqual(self.lines[-1], "upgrade: done 0.0.1 -> 0.0.2")
        backups = sorted(p.name for p in (self.root / "var/backups").iterdir())
        self.assertEqual(len(backups), 1)
        self.assertEqual((self.root / "var/backups" / backups[0] / "bench.db").read_bytes(), STATE_BYTES)
        ts = backups[0][len("superbench-deploy-"):]
        self.assertEqual((self.root / f"etc/superbench/activation.json.pre-deploy-{ts}").read_text(),
                         '{"data_root": "/srv/superbench-data"}\n')
        self.assertEqual((self.root / f"var/lib/superbench-upgrade/deploy-{ts}/benchd").read_bytes(),
                         self.previous["benchd"])

    def test_sums_listing_other_archives_pass(self):
        """The release's SHA256SUMS also lists the arm64 archive, which is not in <dir>."""
        self.make_release()
        sums = self.release / "SHA256SUMS"
        sums.write_text("1" * 64 + "  superbench_linux_arm64.tar.gz\n" + sums.read_text())
        result = self.run_upgrade()
        self.assert_exit(result, 0)
        self.assertEqual(self.executables(), self.incoming)
        self.assertEqual(self.lines[-1], "upgrade: done 0.0.1 -> 0.0.2")

    def test_bad_checksum_refuses_before_stop(self):
        archive = self.make_release()
        good = archive.read_bytes()
        sums = self.release / "SHA256SUMS"
        for case, tarball, listed in (
                ("tampered archive", good + b"tampered", sums.read_text()),
                ("other sums", good, "0" * 64 + "  superbench_linux_amd64.tar.gz\n"),
                ("sums without the amd64 line", good, "0" * 64 + "  superbench_linux_arm64.tar.gz\n")):
            with self.subTest(case):
                archive.write_bytes(tarball)
                sums.write_text(listed)
                result = self.run_upgrade()
                self.assert_exit(result, 1)
                self.assertIn("upgrade: verify: FAILED superbench_linux_amd64.tar.gz does not match %s/SHA256SUMS"
                              % self.release, self.lines)
                self.assertNotIn("stop superbench", self.calls())
                self.assert_previous_state()
                self.assertEqual(self.lines[-1], "upgrade: rolled back to 0.0.1")

    def test_same_version_is_noop(self):
        self.make_release(version="0.0.1")
        result = self.run_upgrade()
        self.assert_exit(result, 0)
        self.assertNotIn("stop superbench", self.calls())
        self.assertEqual(list((self.root / "var/backups").iterdir()), [])
        self.assertFalse((self.root / "var/lib/superbench-upgrade").exists())
        self.assertEqual(self.lines[-1], "upgrade: done 0.0.1 -> 0.0.1")

    def test_health_fails_after_migrate_rolls_back(self):
        self.make_release()
        result = self.run_upgrade(STUB_HEALTH="fail-new")
        self.assert_exit(result, 1)
        self.assertTrue(any(c.startswith("migrate ") for c in self.calls()))
        self.assert_previous_state()
        self.assertEqual(self.calls()[-1], "start superbench")
        self.assertEqual(self.lines[-1], "upgrade: rolled back to 0.0.1")
        # The migrated state is kept aside for inspection, not deleted.
        aside = list((self.root / "var/lib/superbench").glob("state.failed-deploy-*"))
        self.assertEqual(len(aside), 1)
        self.assertEqual((aside[0] / "bench.db").read_bytes(), STATE_BYTES + b"migrated\n")

    def test_holds_lost_rolls_back(self):
        self.make_release()
        result = self.run_upgrade(STUB_HOLDS_BEFORE='[{"key":"a","holder":"h1"}]', STUB_HOLDS_AFTER="[]")
        self.assert_exit(result, 1)
        self.assert_previous_state()
        self.assertEqual(self.calls()[-1], "start superbench")
        self.assertIn("upgrade: holds: FAILED lost: a=h1", self.lines)
        self.assertEqual(self.lines[-1], "upgrade: rolled back to 0.0.1")

    def test_holds_with_another_holder_rolls_back(self):
        self.make_release()
        result = self.run_upgrade(STUB_HOLDS_BEFORE='[{"key":"a","holder":"h1"}]',
                                  STUB_HOLDS_AFTER='[{"key":"a","holder":"h2"}]')
        self.assert_exit(result, 1)
        self.assert_previous_state()

    @unittest.skipIf(os.geteuid() == 0, "root reads a mode-000 file")
    def test_backup_fails_stops_early(self):
        self.make_release()
        db = self.root / "var/lib/superbench/state/bench.db"
        db.chmod(0)
        self.addCleanup(db.chmod, 0o600)
        result = self.run_upgrade()
        db.chmod(0o600)
        self.assert_exit(result, 1)
        self.assert_previous_state()
        self.assertFalse(any(c.startswith(("install.py", "migrate")) for c in self.calls()))
        self.assertEqual(self.calls()[-1], "start superbench")
        self.assertEqual(list((self.root / "var/backups").iterdir()), [], "the partial backup is removed")
        self.assertEqual(self.lines[-1], "upgrade: rolled back to 0.0.1")

    def test_rollback_fails_exit_3(self):
        self.make_release()
        result = self.run_upgrade(STUB_HEALTH="fail-after-stop")
        self.assert_exit(result, 3)
        self.assertEqual(self.lines[-1], "upgrade: ROLLBACK FAILED")

    def test_keeps_five_backup_sets_and_deletes_nothing_else(self):
        self.make_release()
        backups, upgrades = self.root / "var/backups", self.root / "var/lib/superbench-upgrade"
        upgrades.mkdir(mode=0o700)
        old = ["20260101T00000%dZ" % i for i in range(6)]
        for ts in old:
            (backups / f"superbench-deploy-{ts}").mkdir()
            (upgrades / f"deploy-{ts}").mkdir()
            (self.root / f"etc/superbench/activation.json.pre-deploy-{ts}").write_text("{}")
        for keep in ("superbench-deploy-notes", "other-backup", "superbench-deploy-20260101T000000Z.tar"):
            (backups / keep).mkdir()
        result = self.run_upgrade()
        self.assert_exit(result, 0)
        left = sorted(p.name for p in backups.iterdir())
        sets = [n for n in left if n.startswith("superbench-deploy-2") and not n.endswith(".tar")]
        self.assertEqual(len(sets), 5)
        self.assertNotIn(f"superbench-deploy-{old[0]}", left)
        self.assertNotIn(f"superbench-deploy-{old[1]}", left)
        self.assertIn(f"superbench-deploy-{old[2]}", left)
        for keep in ("superbench-deploy-notes", "other-backup", "superbench-deploy-20260101T000000Z.tar"):
            self.assertIn(keep, left)
        self.assertFalse((upgrades / f"deploy-{old[0]}").exists())
        self.assertTrue((upgrades / f"deploy-{old[2]}").exists())
        self.assertFalse((self.root / f"etc/superbench/activation.json.pre-deploy-{old[1]}").exists())
        self.assertTrue((self.root / f"etc/superbench/activation.json.pre-deploy-{old[2]}").exists())


if __name__ == "__main__":
    unittest.main()
