import contextlib
import hashlib
import io
import os
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest

from install import (EXECUTABLES, CGROUP_ROOT, ENV_FILE, WEB_UNIT_FILE, MissingAccount, Upgrade, apply, install,
                     main, payload, read_previous, unit_stopped)
from install_test import accounts, binaries

NAMES = ("bench", "benchd", "bench-quota", "bench-payload", "bench-sftp", "bench-web")


def sums(directory, names=NAMES):
    lines = "".join(hashlib.sha256((directory / n).read_bytes()).hexdigest() + "  " + n + "\n" for n in names)
    (directory / "SHA256SUMS").write_text(lines)
    return directory / "SHA256SUMS"


def no_commands(command, check):
    """visudo and systemd are host effects; these tests stage files only."""
    assert command[0] == "visudo", command


class UpgradeMode(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="sb-upgrade-", dir="/tmp")
        self.addCleanup(self.tmp.cleanup)
        self.top = Path(self.tmp.name).resolve()
        self.root = self.top / "host"
        self.root.mkdir()
        self.old = binaries(self.top / "old")
        self.previous = sums(self.old)
        self.new = binaries(self.top / "new")
        for name in ("bench", "benchd", "bench-quota"):
            (self.new / name).write_bytes((self.new / name).read_bytes() + b"new revision")
        self.incoming = sums(self.new)
        apply(self.args(self.old, upgrade=False), run=no_commands)

    def args(self, bins, upgrade=True, backup="backup"):
        return SimpleNamespace(bin_dir=bins, root=self.root, managed=True, prepare=False, identity=False,
                               activation=False, cgroup_root=CGROUP_ROOT, upgrade=upgrade,
                               previous=self.previous if upgrade else None,
                               backup=self.top / backup if upgrade else None,
                               sums=self.incoming if upgrade else None)

    def installed(self, relative):
        return (self.root / relative).read_bytes()

    def test_plain_rerun_still_refuses_a_newer_executable(self):
        with self.assertRaisesRegex(ValueError, "existing file differs"):
            apply(self.args(self.new, upgrade=False), run=no_commands)
        self.assertEqual(self.installed("usr/local/bin/bench"), (self.old / "bench").read_bytes())

    def test_upgrade_replaces_only_changed_executables_and_keeps_a_backup(self):
        config = {relative: self.installed(relative) for relative in payload(self.old, True) if relative not in EXECUTABLES}
        inode = (self.root / "usr/local/bin/bench").stat().st_ino
        apply(self.args(self.new), run=no_commands)
        for name, relative in [("bench", "usr/local/bin/bench"), ("benchd", "usr/local/bin/benchd"),
                               ("bench-quota", "usr/local/libexec/bench-quota"),
                               ("bench-payload", "usr/local/libexec/bench-payload"),
                               ("bench-sftp", "usr/local/libexec/bench-sftp"),
                               ("bench-web", "usr/local/bin/bench-web")]:
            self.assertEqual(self.installed(relative), (self.new / name).read_bytes(), name)
            self.assertEqual((self.root / relative).stat().st_mode & 0o7777, 0o755, name)
        self.assertNotEqual((self.root / "usr/local/bin/bench").stat().st_ino, inode, "replaced in place")
        backup = self.top / "backup"
        self.assertEqual(backup.stat().st_mode & 0o777, 0o700)
        self.assertEqual(sorted(p.name for p in backup.iterdir()), ["SHA256SUMS", "bench", "bench-quota", "benchd"])
        self.assertEqual(read_previous(backup / "SHA256SUMS"), {k: v for k, v in read_previous(self.previous).items() if k not in ("bench-payload", "bench-sftp", "bench-web")})
        for name in ("bench", "benchd", "bench-quota"):
            self.assertEqual((backup / name).read_bytes(), (self.old / name).read_bytes())
            self.assertEqual((backup / name).stat().st_mode & 0o777, 0o600)
        for relative, data in config.items():
            self.assertEqual(self.installed(relative), data, relative)
        self.assertFalse([p for p in (self.root / "usr/local/bin").iterdir() if p.name.startswith(".superbench-install-")])
        apply(self.args(self.new, backup="second"), run=no_commands)  # an exact rerun replaces and backs up nothing
        self.assertFalse((self.top / "second").exists())

    def test_upgrade_refuses_a_foreign_executable_before_any_effect(self):
        (self.root / "usr/local/bin/benchd").chmod(0o755)
        (self.root / "usr/local/bin/benchd").write_bytes(b"\x7fELF\x02\x01locally patched")
        with self.assertRaisesRegex(ValueError, "not the previous reviewed build"):
            apply(self.args(self.new), run=no_commands)
        self.assertEqual(self.installed("usr/local/bin/bench"), (self.old / "bench").read_bytes())
        self.assertFalse((self.top / "backup").exists())

    def test_upgrade_refuses_unexpected_installed_files(self):
        bench = self.root / "usr/local/bin/bench"
        for name, damage, undo in [
                ("mode", lambda: bench.chmod(0o775), lambda: bench.chmod(0o755)),
                ("hard link", lambda: os.link(bench, self.top / "extra"), lambda: os.unlink(self.top / "extra"))]:
            damage()
            with self.assertRaises(ValueError, msg=name):
                apply(self.args(self.new), run=no_commands)
            undo()
            self.assertEqual(self.installed("usr/local/bin/bench"), (self.old / "bench").read_bytes(), name)
            self.assertFalse((self.top / "backup").exists(), name)
        bench.unlink()
        bench.symlink_to(self.old / "bench")
        with self.assertRaisesRegex(ValueError, "symlink"):
            apply(self.args(self.new), run=no_commands)

    def test_upgrade_keeps_the_operators_edited_environment(self):
        # A host whose AgentPod node reclaims benches lists the node's uid as an operator.
        env = self.root / "etc/superbench/benchd.env"
        edited = env.read_bytes().replace(b"BENCHD_OPERATOR_UIDS=0\n", b"BENCHD_OPERATOR_UIDS=0,993\n")
        self.assertNotEqual(edited, env.read_bytes())
        env.write_bytes(edited + b"# operator change\n")
        apply(self.args(self.new), run=no_commands)
        self.assertEqual(self.installed("usr/local/bin/benchd"), (self.new / "benchd").read_bytes())
        self.assertEqual(env.read_bytes(), edited + b"# operator change\n")
        self.assertEqual(env.stat().st_mode & 0o777, 0o644)
        self.assertTrue((self.top / "backup").is_dir())
        apply(self.args(self.new, upgrade=False), run=no_commands)  # a plain rerun keeps it too
        self.assertEqual(env.read_bytes(), edited + b"# operator change\n")

    def test_upgrade_still_refuses_every_other_changed_file(self):
        for relative in ("etc/systemd/system/superbench.service", "usr/local/libexec/superbench-start",
                         "etc/sudoers.d/superbench", "usr/lib/tmpfiles.d/superbench.conf",
                         "usr/lib/sysusers.d/superbench.conf", WEB_UNIT_FILE,
                         "usr/lib/sysusers.d/superbench-web.conf", "usr/lib/sysusers.d/superbench-cache.conf"):
            path = self.root / relative
            original, mode = path.read_bytes(), path.stat().st_mode & 0o777
            path.chmod(0o644)
            path.write_bytes(original + b"\n# local change\n")
            path.chmod(mode)
            with self.assertRaisesRegex(ValueError, "existing file differs", msg=relative):
                apply(self.args(self.new), run=no_commands)
            self.assertEqual(self.installed("usr/local/bin/bench"), (self.old / "bench").read_bytes(), relative)
            self.assertFalse((self.top / "backup").exists(), relative)
            path.chmod(0o644)
            path.write_bytes(original)
            path.chmod(mode)

    def test_upgrade_refuses_an_invalid_environment_before_any_effect(self):
        env = self.root / "etc/superbench/benchd.env"
        packaged = env.read_bytes()
        for name, text, mode in [
                ("misspelt name", packaged + b"BENCHD_OPERATOR_UID=993\n", 0o644),
                ("unknown name", packaged + b"PATH=/tmp\n", 0o644),
                ("set twice", packaged + b"BENCHD_OPERATOR_UIDS=993\n", 0o644),
                ("uid list", packaged.replace(b"UIDS=0\n", b"UIDS=0, 993\n"), 0o644),
                ("uid range", packaged.replace(b"UIDS=0\n", b"UIDS=4294967296\n"), 0o644),
                ("quoted", packaged.replace(b"UIDS=0\n", b'UIDS="0,993"\n'), 0o644),
                ("duration", packaged.replace(b"TIMEOUT=2m", b"TIMEOUT=2 minutes"), 0o644),
                ("relay list", packaged.replace(b"RELAY_UID=\n", b"RELAY_UID=974,976\n"), 0o644),
                ("group writable", packaged, 0o664)]:
            env.chmod(0o644)
            env.write_bytes(text)
            env.chmod(mode)
            with self.assertRaisesRegex(ValueError, "operator configuration", msg=name):
                apply(self.args(self.new), run=no_commands)
            self.assertEqual(self.installed("usr/local/bin/bench"), (self.old / "bench").read_bytes(), name)
            self.assertFalse((self.top / "backup").exists(), name)
        env.chmod(0o644)
        env.unlink()
        env.symlink_to(self.top / "elsewhere.env")
        (self.top / "elsewhere.env").write_bytes(packaged)
        with self.assertRaisesRegex(ValueError, "symlink"):
            apply(self.args(self.new), run=no_commands)

    def test_upgrade_refuses_an_executable_missing_from_previous_sums(self):
        self.previous = sums(self.old, names=("bench", "benchd"))
        with self.assertRaisesRegex(ValueError, "not in the previous SHA256SUMS"):
            apply(self.args(self.new), run=no_commands)
        self.assertEqual(self.installed("usr/local/bin/bench"), (self.old / "bench").read_bytes())

    def test_upgrade_needs_a_new_backup_directory(self):
        (self.top / "backup").mkdir()
        with self.assertRaisesRegex(ValueError, "new directory"):
            apply(self.args(self.new), run=no_commands)
        self.assertEqual(self.installed("usr/local/bin/bench"), (self.old / "bench").read_bytes())
        with self.assertRaisesRegex(ValueError, "absolute"):
            Upgrade({}, "relative/backup")

    def test_previous_sums_are_strict(self):
        bad = self.top / "bad"
        for text in ["", "deadbeef  bench\n", "%s  bench\n%s  bench\n" % ("a" * 64, "b" * 64), "%s  other\n" % ("a" * 64)]:
            bad.write_text(text)
            with self.assertRaises(ValueError, msg=repr(text)):
                read_previous(bad)

    def test_flags_go_together(self):
        for flags in (["--upgrade"], ["--previous", str(self.previous)], ["--sums", str(self.incoming)],
                      ["--upgrade", "--backup", str(self.top / "b"), "--previous", str(self.previous)]):
            stderr = io.StringIO()
            with contextlib.redirect_stderr(stderr), self.assertRaises(SystemExit) as stop:
                main(["--bin-dir", str(self.new), "--root", str(self.root), "--managed", *flags])
            self.assertEqual(stop.exception.code, 2)
            self.assertIn("--upgrade needs --previous, --backup and --sums", stderr.getvalue())

    def test_upgrade_refuses_incoming_executables_that_are_not_the_reviewed_build(self):
        (self.new / "benchd").write_bytes((self.new / "benchd").read_bytes() + b"tampered after review")
        with self.assertRaisesRegex(ValueError, "incoming executable does not match"):
            apply(self.args(self.new), run=no_commands)
        self.assertEqual(self.installed("usr/local/bin/benchd"), (self.old / "benchd").read_bytes())
        self.assertFalse((self.top / "backup").exists())
        self.incoming = sums(self.new, names=("bench", "benchd", "bench-quota"))
        with self.assertRaisesRegex(ValueError, "incoming executable does not match"):
            apply(self.args(self.new), run=no_commands)

    def test_upgrade_adds_the_sftp_server_to_a_host_without_one(self):
        server = self.root / "usr/local/libexec/bench-sftp"
        server.unlink()  # a host installed before the SFTP server shipped
        (self.new / "bench-sftp").write_bytes((self.new / "bench-sftp").read_bytes() + b"tampered")
        with self.assertRaisesRegex(ValueError, "incoming executable does not match the new build's SHA256SUMS: bench-sftp"):
            apply(self.args(self.new), run=no_commands)
        self.assertFalse(server.exists())
        self.incoming = sums(self.new)
        apply(self.args(self.new), run=no_commands)
        self.assertEqual(server.read_bytes(), (self.new / "bench-sftp").read_bytes())
        self.assertEqual(server.stat().st_mode & 0o7777, 0o755)

    def test_rollback_keeps_the_sftp_server_the_previous_build_lacks(self):
        """The documented rollback: backup executables plus the new build's for the rest."""
        (self.root / "usr/local/libexec/bench-sftp").unlink()  # a host from before the SFTP server
        self.previous = sums(self.old, names=("bench", "benchd", "bench-quota", "bench-payload"))
        apply(self.args(self.new), run=no_commands)
        backup = self.top / "backup"
        self.assertNotIn("bench-sftp", [p.name for p in backup.iterdir()])
        # The backup alone is not a --bin-dir: the installer needs bench-sftp.
        with self.assertRaises(FileNotFoundError):
            payload(backup, True)
        rollback = self.top / "rollback"
        rollback.mkdir()
        kept = read_previous(backup / "SHA256SUMS")
        new = read_previous(self.incoming)
        lines = []
        for name in NAMES:
            source = backup if name in kept else self.new
            (rollback / name).write_bytes((source / name).read_bytes())
            lines.append((kept if name in kept else new)[name] + "  " + name + "\n")
        (rollback / "SHA256SUMS").write_text("".join(lines))
        self.previous, self.incoming = self.incoming, rollback / "SHA256SUMS"
        apply(self.args(rollback, backup="rolled-back"), run=no_commands)
        for name, relative in [("bench", "usr/local/bin/bench"), ("benchd", "usr/local/bin/benchd"),
                               ("bench-quota", "usr/local/libexec/bench-quota")]:
            self.assertEqual(self.installed(relative), (self.old / name).read_bytes(), name)
        self.assertEqual(self.installed("usr/local/libexec/bench-sftp"), (self.new / "bench-sftp").read_bytes())

    def v009_host(self):
        """The installed host as v0.0.9 left it: no bench-web, its unit or its account file."""
        for relative in ("usr/local/bin/bench-web", WEB_UNIT_FILE, "usr/lib/sysusers.d/superbench-web.conf"):
            (self.root / relative).unlink()
        env = self.root / ENV_FILE
        env.write_bytes(b"".join(l for l in env.read_bytes().splitlines(True) if not l.startswith(b"BENCHD_WEB_RELAY_UID")))
        self.previous = sums(self.old, names=NAMES[:-1])

    def test_upgrade_adds_bench_web_when_absent(self):
        self.v009_host()
        commands, created = [], []

        def run(command, check):
            self.assertTrue(check)
            commands.append(command)
            if command[:2] == ["systemd-sysusers", "/usr/lib/sysusers.d/superbench-web.conf"]:
                self.assertTrue((self.root / "usr/lib/sysusers.d/superbench-web.conf").is_file())
                created.append(True)

        def lookup(name):
            if name == "superbench-web" and not created:
                raise MissingAccount("account or group is missing: " + name)
            return accounts()(name)

        apply(self.args(self.new), run=run, lookup=lookup, live=True)
        web = self.root / "usr/local/bin/bench-web"
        self.assertEqual(web.read_bytes(), (self.new / "bench-web").read_bytes())
        self.assertEqual(web.stat().st_mode & 0o7777, 0o755)
        self.assertEqual(self.installed(WEB_UNIT_FILE), payload(self.new, True)[WEB_UNIT_FILE][0])
        self.assertEqual(self.installed("usr/local/bin/benchd"), (self.new / "benchd").read_bytes())
        self.assertIn(b"BENCHD_WEB_RELAY_UID=974\n", self.installed(ENV_FILE))
        self.assertEqual(commands[-2:], [["systemd-sysusers", "/usr/lib/sysusers.d/superbench-web.conf"],
                                         ["systemctl", "daemon-reload"]])
        for command in commands:
            self.assertFalse({"enable", "start", "restart", "--now"} & set(command), command)
        # The other guarantees hold: a backup of what was replaced, and bench-web is not in it.
        self.assertEqual(sorted(p.name for p in (self.top / "backup").iterdir()),
                         ["SHA256SUMS", "bench", "bench-quota", "benchd"])

    def test_upgrade_adds_the_cache_account_when_absent(self):
        """A host installed before the shared package store: its file is new, not a difference."""
        cache = self.root / "usr/lib/sysusers.d/superbench-cache.conf"
        cache.unlink()
        commands, created = [], []

        def run(command, check):
            self.assertTrue(check)
            commands.append(command)
            if command[:2] == ["systemd-sysusers", "/usr/lib/sysusers.d/superbench-cache.conf"]:
                self.assertTrue(cache.is_file())
                created.append(True)

        def lookup(name):
            if name == "superbench-cache" and not created:
                raise MissingAccount("account or group is missing: " + name)
            return accounts()(name)

        apply(self.args(self.new), run=run, lookup=lookup, live=True)
        self.assertEqual(cache.read_bytes(), payload(self.new, True)["usr/lib/sysusers.d/superbench-cache.conf"][0])
        self.assertEqual(cache.stat().st_mode & 0o777, 0o644)
        self.assertIn(["systemd-sysusers", "/usr/lib/sysusers.d/superbench-cache.conf"], commands)
        self.assertEqual(self.installed("usr/local/bin/benchd"), (self.new / "benchd").read_bytes())

    def test_upgrade_off_the_live_root_creates_no_account(self):
        self.v009_host()
        apply(self.args(self.new), run=no_commands)  # staging: files only, no sysusers, no relay uid
        self.assertTrue((self.root / "usr/local/bin/bench-web").is_file())
        self.assertNotIn(b"BENCHD_WEB_RELAY_UID", self.installed(ENV_FILE))

    def test_upgrade_refuses_a_bench_web_that_is_not_the_previous_build(self):
        # Installed by hand on a host whose previous build had none: not adopted.
        self.previous = sums(self.old, names=NAMES[:-1])
        (self.new / "bench-web").write_bytes((self.new / "bench-web").read_bytes() + b"new revision")
        self.incoming = sums(self.new)
        with self.assertRaisesRegex(ValueError, "not in the previous SHA256SUMS"):
            apply(self.args(self.new), run=no_commands)
        self.assertFalse((self.top / "backup").exists())

    def test_rollback_keeps_bench_web_the_previous_build_lacks(self):
        """The documented rollback to a release without bench-web."""
        self.v009_host()
        apply(self.args(self.new), run=no_commands)
        backup = self.top / "backup"
        kept, new = read_previous(backup / "SHA256SUMS"), read_previous(self.incoming)
        self.assertNotIn("bench-web", kept)
        rollback = self.top / "rollback"
        rollback.mkdir()
        lines = []
        for name in NAMES:
            source = backup if name in kept else self.new
            (rollback / name).write_bytes((source / name).read_bytes())
            lines.append((kept if name in kept else new)[name] + "  " + name + "\n")
        (rollback / "SHA256SUMS").write_text("".join(lines))
        self.previous, self.incoming = self.incoming, rollback / "SHA256SUMS"
        apply(self.args(rollback, backup="rolled-back"), run=no_commands)
        self.assertEqual(self.installed("usr/local/bin/benchd"), (self.old / "benchd").read_bytes())
        self.assertEqual(self.installed("usr/local/bin/bench-web"), (self.new / "bench-web").read_bytes())
        self.assertNotIn("bench-web", [p.name for p in (self.top / "rolled-back").iterdir()])

    def test_unit_must_be_stopped_with_no_main_process(self):
        def shown(text):
            return lambda command, **kw: SimpleNamespace(stdout=text)
        self.assertTrue(unit_stopped(shown("ActiveState=inactive\nMainPID=0\n")))
        self.assertTrue(unit_stopped(shown("MainPID=0\nActiveState=failed\n")))
        for text in ["ActiveState=active\nMainPID=42\n", "ActiveState=activating\nMainPID=0\n",
                     "ActiveState=deactivating\nMainPID=7\n", "ActiveState=inactive\nMainPID=9\n", ""]:
            self.assertFalse(unit_stopped(shown(text)), text)


if __name__ == "__main__":
    unittest.main()
