"""upgrade.sh against a fake root, with stub systemctl, bench, curl, sudo, sleep, date and python3.

The stubs log what upgrade.sh asks of the host to one file, in order. Their behaviour is
set per test through STUB_* variables in the environment upgrade.sh passes on:
  STUB_HEALTH        ok (default); fail-new: /healthz fails while the new benchd is
                     installed; fail-after-stop: /healthz fails once benchd was stopped;
                     fail: always. /healthz also fails whenever superbench is not active.
  STUB_HOLDS_BEFORE  JSON list of {"key", "holder"}: the holds benchd lists while the old
  STUB_HOLDS_AFTER   build, or the new build, is installed (default: both []).
  STUB_INACTIVE      set: superbench starts out stopped.
  STUB_SEE_MARK      a file: the first stop writes whether the web mark exists then
  STUB_ACTIVE        fail-new: is-active reports superbench inactive while the new benchd
                     is installed, though it was started.
  STUB_STOP          fail-second: the second "systemctl stop superbench" fails.
  STUB_WEB           active: superbench-web is active (and enabled); enabled: enabled only.
  STUB_MIGRATE       sigterm: bench migrate sends upgrade.sh SIGTERM.
  STUB_INSTALL       skip-bench: the installer leaves bench alone; corrupt-backup: it saves
                     a wrong copy of benchd; sigterm: it sends upgrade.sh SIGTERM;
                     refuse: it refuses with a reason on stderr.
  STUB_DATE          the UTC timestamp date prints.
"""
import hashlib
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "upgrade.sh"
LINUX = HERE.parent / "linux"
sys.path.insert(0, str(LINUX))
import install  # noqa: E402  (the packaged file list the host and the archive share)
BIN = ("bench", "benchd", "bench-web")
LIBEXEC = ("bench-quota", "bench-payload", "bench-sftp")
NAMES = BIN + LIBEXEC
STATE_BYTES = b"pre-upgrade state\n"
ENV_BYTES = b"BENCHD_MAX_ACTIVE=4\n"
PY = sys.executable
DATE = shutil.which("date")

STUBS = {
    "systemctl": f"""#!{PY}
import os, sys
root, log_path = os.environ["SB_ROOT"], os.environ["STUB_LOG"]
args = [a for a in sys.argv[1:] if a != "--quiet"]
lines = open(log_path).read().splitlines()
with open(log_path, "a") as log:
    log.write(" ".join(sys.argv[1:]) + "\\n")
state = log_path + ".inactive"
new = b"0.0.2" in open(root + "/usr/local/bin/benchd", "rb").read()
if args == ["stop", "superbench"]:
    if os.environ.get("STUB_SEE_MARK") and not lines.count("stop superbench"):
        with open(os.environ["STUB_SEE_MARK"], "w") as seen:
            seen.write(str(os.path.exists(root + "/var/lib/superbench-upgrade/web-was-active")))
    if os.environ.get("STUB_STOP") == "fail-second" and lines.count("stop superbench") == 1:
        sys.exit(1)
    open(state, "w").close()
elif args == ["start", "superbench"]:
    if os.path.exists(state):
        os.unlink(state)
elif args == ["is-active", "superbench"]:
    sys.exit(3 if os.path.exists(state) or os.environ.get("STUB_ACTIVE") == "fail-new" and new else 0)
elif args == ["is-active", "superbench-web"]:
    sys.exit(0 if os.environ.get("STUB_WEB") == "active" else 3)
elif args == ["is-enabled", "superbench-web"]:
    sys.exit(0 if os.environ.get("STUB_WEB") in ("active", "enabled") else 1)
elif args != ["restart", "superbench-web"]:
    sys.exit("unexpected systemctl call: " + " ".join(args))
""",
    "date": f"""#!/bin/sh
if [ -n "${{STUB_DATE:-}}" ]; then echo "$STUB_DATE"; else exec {DATE} "$@"; fi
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
    if os.environ.get("STUB_MIGRATE") == "sigterm":
        import signal
        os.kill(os.getppid(), signal.SIGTERM)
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
root, log_path = os.environ["SB_ROOT"], os.environ["STUB_LOG"]
mode = os.environ.get("STUB_HEALTH", "ok")
new = b"0.0.2" in open(root + "/usr/local/bin/benchd", "rb").read()
stopped = "stop superbench" in open(log_path).read().splitlines()
down = os.path.exists(log_path + ".inactive")
sys.exit(1 if down or mode == "fail" or mode == "fail-new" and new or mode == "fail-after-stop" and stopped else 0)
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
mode = os.environ.get("STUB_INSTALL", "")
if mode == "refuse":
    sys.exit("existing file differs; refusing replacement: /etc/systemd/system/superbench.service")
os.mkdir(backup, 0o700)
for name in incoming:
    if incoming[name] != previous[name]:
        shutil.copyfile(target(name), os.path.join(backup, name))
        if mode == "corrupt-backup" and name == "benchd":
            open(os.path.join(backup, name), "ab").write(b"corrupt")
        if mode == "skip-bench" and name == "bench":
            continue
        shutil.copyfile(os.path.join(bins, name), target(name))
        os.chmod(target(name), 0o755)
# The real installer writes the web relay uid into the operator's env file.
with open(os.path.join(root, "etc/superbench/benchd.env"), "ab") as env:
    env.write(b"BENCHD_WEB_RELAY_UID=990\\n")
if mode == "sigterm":
    import signal
    os.kill(os.getppid(), signal.SIGTERM)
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
        top = Path(self.tmp.name).resolve()  # install.checked_path refuses symlinked parents
        self.root = top / "root"
        for d in ("usr/local/bin", "usr/local/libexec", "var/lib/superbench/state", "etc/superbench",
                  "var/backups", "var/tmp", "run/superbench"):
            (self.root / d).mkdir(parents=True)
        for name in NAMES:
            executable(self.path(name), build(name, "0.0.1"))
        (self.root / "var/lib/superbench/state/bench.db").write_bytes(STATE_BYTES)
        (self.root / "etc/superbench/activation.json").write_text('{"data_root": "/srv/superbench-data"}\n')
        (self.root / "etc/superbench/remote-policy.json").write_text("{}\n")
        self.env_file = self.root / install.ENV_FILE
        self.env_file.write_bytes(ENV_BYTES)
        # The packaged files this repository's installer places, as an installed host has them.
        for relative, (data, mode) in install.packaged(True).items():
            if relative != install.ENV_FILE:
                path = self.root / relative
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
                path.chmod(mode)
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
            # deploy/linux/ as release.sh ships it. The stub python3 stands in for install.py's
            # run; upgrade_check.py runs for real and imports it.
            for path in sorted(LINUX.iterdir()):
                if path.is_file() and not path.name.endswith("_test.py"):
                    files["deploy/linux/" + path.name] = path.read_bytes()
            for name, data in files.items():
                info = tarfile.TarInfo(name)
                info.size, info.mode = len(data), 0o755
                tar.addfile(info, io.BytesIO(data))
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        (self.release / "SHA256SUMS").write_text(digest + "  superbench_linux_amd64.tar.gz\n")
        return archive

    def install_release(self):
        """Put the release's executables in place, as a run that died after the install would."""
        for name, data in self.incoming.items():
            self.path(name).write_bytes(data)

    def run_upgrade(self, inactive=False, **stub):
        if inactive:
            Path(str(self.log) + ".inactive").touch()
        env = dict(os.environ, SB_ROOT=str(self.root), STUB_LOG=str(self.log),
                   PATH=str(self.stubs) + os.pathsep + os.environ["PATH"], **stub)
        result = subprocess.run(["bash", str(SCRIPT), str(self.release)], env=env,
                                capture_output=True, text=True, timeout=60)
        self.lines = result.stdout.splitlines()
        return result

    def sets(self):
        return sorted(p.name for p in (self.root / "var/backups").iterdir() if p.is_dir())

    def logs(self):
        return sorted((self.root / "var/backups").glob("superbench-deploy-*.log"))

    def calls(self):
        return self.log.read_text().splitlines()

    def assert_exit(self, result, code):
        self.assertEqual(result.returncode, code, "stdout:\n" + result.stdout + "\nstderr:\n" + result.stderr)
        for line in self.lines:
            self.assertTrue(line.startswith("upgrade: "), line)

    def assert_previous_state(self):
        self.assertEqual(self.executables(), self.previous)
        self.assertEqual((self.root / "var/lib/superbench/state/bench.db").read_bytes(), STATE_BYTES)
        self.assertEqual(self.env_file.read_bytes(), ENV_BYTES)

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
        self.assertNotIn("restart superbench-web", self.calls())
        backups = self.sets()
        self.assertEqual(len(backups), 1)
        self.assertEqual((self.root / "var/backups" / backups[0] / "bench.db").read_bytes(), STATE_BYTES)
        ts = backups[0][len("superbench-deploy-"):]
        self.assertEqual((self.root / f"etc/superbench/activation.json.pre-deploy-{ts}").read_text(),
                         '{"data_root": "/srv/superbench-data"}\n')
        self.assertEqual((self.root / f"var/lib/superbench-upgrade/deploy-{ts}/benchd").read_bytes(),
                         self.previous["benchd"])
        log = self.root / "var/backups" / (backups[0] + ".log")
        self.assertEqual(self.lines[0], "upgrade: log: %s" % log)
        self.assertEqual(log.stat().st_mode & 0o777, 0o600)
        self.assertEqual(log.read_text().splitlines()[-1], "upgrade: done 0.0.1 -> 0.0.2")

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
        self.assertNotIn("start superbench", self.calls())
        self.assertFalse(any(c.startswith("migrate") for c in self.calls()))
        self.assertIn("workspace host_status --socket %s/run/superbench/benchd.sock" % self.root, self.calls())
        self.assertEqual(self.sets(), [], "no backup consumed")
        self.assertFalse((self.root / "var/lib/superbench-upgrade").exists())
        self.assertEqual(self.lines[-1], "upgrade: done 0.0.1 -> 0.0.1")

    def test_same_build_with_benchd_stopped_is_finished(self):
        """A run that died after the install: the rerun migrates, starts and checks benchd."""
        self.make_release()
        self.install_release()
        result = self.run_upgrade(inactive=True)
        self.assert_exit(result, 0)
        self.assertNotIn("restart superbench-web", self.calls())
        steps = [c.split(" --")[0] for c in self.calls()
                 if c == "start superbench" or c.startswith(("migrate ", "workspace host_status"))]
        self.assertEqual(steps, ["migrate", "start superbench", "workspace host_status"])
        self.assertEqual(self.lines[-1], "upgrade: done 0.0.2 -> 0.0.2")

    def test_same_build_unhealthy_exit_3(self):
        self.make_release()
        self.install_release()
        for case, inactive in (("stopped", True), ("running", False)):
            with self.subTest(case):
                result = self.run_upgrade(inactive=inactive, STUB_HEALTH="fail")
                self.assert_exit(result, 3)
                self.assertEqual(self.lines[-1], "upgrade: ROLLBACK FAILED")
                self.assertNotIn("stop superbench", self.calls())

    def test_closed_stdout_still_finishes(self):
        """A dropped ssh channel closes stdout; the upgrade still completes and logs its end."""
        self.make_release()
        read, write = os.pipe()
        os.close(read)
        env = dict(os.environ, SB_ROOT=str(self.root), STUB_LOG=str(self.log),
                   PATH=str(self.stubs) + os.pathsep + os.environ["PATH"])
        try:
            code = subprocess.run(["bash", str(SCRIPT), str(self.release)], env=env, stdout=write,
                                  stderr=write, timeout=60).returncode
        finally:
            os.close(write)
        self.assertEqual(code, 0)
        self.assertEqual(self.executables(), self.incoming)
        [log] = self.logs()
        self.assertEqual(log.read_text().splitlines()[-1], "upgrade: done 0.0.1 -> 0.0.2")

    def test_timestamp_collision_refuses_before_stop(self):
        self.make_release()
        (self.root / "var/backups/superbench-deploy-20261205T000000Z").mkdir()
        result = self.run_upgrade(STUB_DATE="20261205T000000Z")
        self.assert_exit(result, 1)
        self.assertIn("upgrade: backup: FAILED a backup named 20261205T000000Z exists already", self.lines)
        self.assertNotIn("stop superbench", self.calls())
        self.assert_previous_state()

    def test_doctor_inactive_rolls_back(self):
        self.make_release()
        result = self.run_upgrade(STUB_ACTIVE="fail-new")
        self.assert_exit(result, 1)
        self.assertIn("upgrade: doctor: FAILED superbench is not active", self.lines)
        self.assert_previous_state()

    def test_doctor_wrong_version_rolls_back(self):
        self.make_release()
        result = self.run_upgrade(STUB_INSTALL="skip-bench")
        self.assert_exit(result, 1)
        self.assertIn("upgrade: doctor: FAILED bench reports '0.0.1', not 0.0.2", self.lines)
        self.assert_previous_state()

    def test_stop_fails_in_rollback_exit_3_and_leaves_files(self):
        self.make_release()
        result = self.run_upgrade(STUB_HEALTH="fail-new", STUB_STOP="fail-second")
        self.assert_exit(result, 3)
        self.assertEqual(self.lines[-1], "upgrade: ROLLBACK FAILED")
        self.assertEqual(self.executables(), self.incoming)
        self.assertEqual((self.root / "var/lib/superbench/state/bench.db").read_bytes(), STATE_BYTES + b"migrated\n")

    def test_corrupt_installer_backup_exit_3(self):
        self.make_release()
        result = self.run_upgrade(STUB_HEALTH="fail-new", STUB_INSTALL="corrupt-backup")
        self.assert_exit(result, 3)
        self.assertIn("upgrade: rollback: the installed executables are not the previous build", self.lines)
        self.assertEqual(self.lines[-1], "upgrade: ROLLBACK FAILED")
        self.assertEqual(self.calls()[-1], "stop superbench", "benchd is not started on a mixed build")

    def test_signal_after_stop_rolls_back(self):
        self.make_release()
        result = self.run_upgrade(STUB_INSTALL="sigterm")
        self.assert_exit(result, 1)
        self.assertIn("upgrade: interrupted: FAILED by a signal", self.lines)
        self.assert_previous_state()
        self.assertEqual(self.lines[-1], "upgrade: rolled back to 0.0.1")

    def test_failed_step_shows_its_output(self):
        self.make_release()
        result = self.run_upgrade(STUB_INSTALL="refuse")
        self.assert_exit(result, 1)
        reason = ("upgrade: | existing file differs; refusing replacement: "
                  "/etc/systemd/system/superbench.service")
        self.assertIn(reason, self.lines)
        self.assertLess(self.lines.index(reason), self.lines.index("upgrade: install: FAILED install.py --upgrade"))
        self.assertTrue(self.lines[0].startswith("upgrade: log: %s/var/backups/superbench-deploy-" % self.root))
        self.assert_previous_state()

    def test_log_is_a_new_private_file(self):
        """A symlink at the log's name is never followed; the log is root-only."""
        self.make_release()
        victim = self.root / "victim"
        victim.write_bytes(b"keep\n")
        planted = self.root / "var/backups/superbench-deploy-20261205T000000Z.log"
        planted.symlink_to(victim)
        result = self.run_upgrade(STUB_DATE="20261205T000000Z")
        self.assert_exit(result, 0)
        self.assertEqual(victim.read_bytes(), b"keep\n")
        [log] = [p for p in self.logs() if not p.is_symlink()]
        self.assertRegex(log.name, r"^superbench-deploy-20261205T000000Z\.[0-9]+\.log$")
        self.assertEqual(log.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.lines[0], "upgrade: log: %s" % log)

    @unittest.skipIf(os.geteuid() == 0, "root reads a mode-000 file")
    def test_backup_fails_restarts_web(self):
        self.make_release()
        db = self.root / "var/lib/superbench/state/bench.db"
        db.chmod(0)
        self.addCleanup(db.chmod, 0o600)
        result = self.run_upgrade(STUB_WEB="active")
        db.chmod(0o600)
        self.assert_exit(result, 1)
        self.assertEqual(self.calls()[-2:], ["start superbench", "restart superbench-web"])

    def test_same_build_finish_restarts_web_the_dead_run_saw_active(self):
        self.make_release()
        self.install_release()
        mark = self.root / "var/lib/superbench-upgrade/web-was-active"
        mark.parent.mkdir(parents=True)
        mark.touch()
        result = self.run_upgrade(inactive=True)
        self.assert_exit(result, 0)
        calls = self.calls()
        self.assertLess(calls.index("start superbench"), calls.index("restart superbench-web"))
        self.assertFalse(mark.exists())

    def test_same_build_finish_leaves_enabled_but_stopped_web_alone(self):
        # Enabled is not running: the dead run left no mark, so the rerun does not start it.
        self.make_release()
        self.install_release()
        result = self.run_upgrade(inactive=True, STUB_WEB="enabled")
        self.assert_exit(result, 0)
        self.assertIn("start superbench", self.calls())
        self.assertNotIn("restart superbench-web", self.calls())

    def test_web_mark_lives_from_the_stop_to_the_end(self):
        self.make_release()
        mark = self.root / "var/lib/superbench-upgrade/web-was-active"
        seen = self.root / "mark-at-stop"
        # The first stop records whether the mark exists at that moment.
        result = self.run_upgrade(STUB_WEB="active", STUB_SEE_MARK=str(seen))
        self.assert_exit(result, 0)
        self.assertEqual(seen.read_text(), "True")
        self.assertFalse(mark.exists())
        self.assertIn("restart superbench-web", self.calls())

    def test_inactive_web_leaves_no_mark_at_the_stop(self):
        self.make_release()
        seen = self.root / "mark-at-stop"
        result = self.run_upgrade(STUB_SEE_MARK=str(seen))
        self.assert_exit(result, 0)
        self.assertEqual(seen.read_text(), "False")
        self.assertNotIn("restart superbench-web", self.calls())

    def test_web_mark_removed_after_rollback(self):
        self.make_release()
        mark = self.root / "var/lib/superbench-upgrade/web-was-active"
        result = self.run_upgrade(STUB_WEB="active", STUB_HEALTH="fail-new")
        self.assert_exit(result, 1)
        self.assertFalse(mark.exists())

    def test_signal_during_same_build_finish_is_not_a_refusal(self):
        self.make_release()
        self.install_release()
        result = self.run_upgrade(inactive=True, STUB_MIGRATE="sigterm")
        self.assert_exit(result, 3)
        self.assertIn("upgrade: interrupted: FAILED by a signal", self.lines)
        self.assertNotIn("upgrade: refused: nothing changed", self.lines)
        self.assertEqual(self.lines[-1], "upgrade: ROLLBACK FAILED")

    def test_changed_packaged_file_refuses_before_stop(self):
        self.make_release()
        unit = self.root / "etc/systemd/system/superbench.service"
        unit.write_bytes(unit.read_bytes() + b"# an older unit\n")
        result = self.run_upgrade()
        self.assert_exit(result, 1)
        self.assertIn("upgrade: refused: /etc/systemd/system/superbench.service differs; upgrade by hand",
                      self.lines)
        self.assertNotIn("stop superbench", self.calls())
        self.assertEqual(self.sets(), [])
        self.assert_previous_state()
        self.assertEqual(self.lines[-1], "upgrade: rolled back to 0.0.1")

    def test_packaged_file_mode_refuses_before_stop(self):
        self.make_release()
        (self.root / "usr/local/libexec/superbench-start").chmod(0o700)
        result = self.run_upgrade()
        self.assert_exit(result, 1)
        self.assertIn("upgrade: refused: /usr/local/libexec/superbench-start has mode 700, not 755; "
                      "upgrade by hand", self.lines)
        self.assertNotIn("stop superbench", self.calls())

    def test_downgrade_refuses_before_stop(self):
        self.make_release(version="0.0.0")
        result = self.run_upgrade()
        self.assert_exit(result, 1)
        self.assertIn("upgrade: downgrade: FAILED 0.0.0 is older than the installed 0.0.1", self.lines)
        self.assertNotIn("stop superbench", self.calls())
        self.assert_previous_state()

    def test_staging_versions_are_not_ordered(self):
        """A main build is labelled <tag>-main.<sha>; it cannot be ordered, so it is never a downgrade."""
        self.make_release(version="0.0.0-main.abc1234")
        result = self.run_upgrade()
        self.assert_exit(result, 0)
        self.assertEqual(self.lines[-1], "upgrade: done 0.0.1 -> 0.0.0-main.abc1234")

    def test_web_restarted_when_it_was_active(self):
        self.make_release()
        result = self.run_upgrade(STUB_WEB="active")
        self.assert_exit(result, 0)
        self.assertEqual(self.calls()[-1], "restart superbench-web")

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

    def test_initialization_hold_that_ended_is_not_lost(self):
        """benchd's own initialization lease ends by itself; only client holds must survive."""
        self.make_release()
        result = self.run_upgrade(STUB_HOLDS_BEFORE='[{"key":"w","holder":"initialization"},{"key":"a","holder":"h1"}]',
                                  STUB_HOLDS_AFTER='[{"key":"a","holder":"h1"}]')
        self.assert_exit(result, 0)
        self.assertEqual(self.executables(), self.incoming)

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
        self.assertEqual(self.sets(), [], "the partial backup is removed")
        self.assertEqual(self.lines[-1], "upgrade: rolled back to 0.0.1")

    @unittest.skipIf(os.geteuid() == 0, "root reads a mode-000 file")
    def test_backup_fails_and_restart_unhealthy_exit_3(self):
        self.make_release()
        db = self.root / "var/lib/superbench/state/bench.db"
        db.chmod(0)
        self.addCleanup(db.chmod, 0o600)
        result = self.run_upgrade(STUB_HEALTH="fail-after-stop")
        db.chmod(0o600)
        self.assert_exit(result, 3)
        self.assertEqual(self.lines[-1], "upgrade: ROLLBACK FAILED")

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
        sets = [n for n in left if n.startswith("superbench-deploy-2") and not n.endswith((".tar", ".log"))]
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
