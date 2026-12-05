"""release.sh with a temporary SB_ROOT for its targets file and a stub ssh on PATH.

The stub writes its argv, one argument per line, to STUB_SSH_LOG, prints a line, and exits
with STUB_SSH_EXIT (default 0).
"""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "release.sh"
TAG = "v1.2.3"
KEY_REL = "keys/upgrade"

STUB_SSH = """#!/bin/sh
: > "$STUB_SSH_LOG"
for a in "$@"; do printf '%s\\n' "$a" >> "$STUB_SSH_LOG"; done
printf 'upgrade: done stub\\n'
exit "${STUB_SSH_EXIT:-0}"
"""


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="sb-release-test-"))
        self.addCleanup(subprocess.run, ["rm", "-rf", str(self.tmp)])
        self.root = self.tmp / "root"
        self.stubs = self.tmp / "stubs"
        self.stubs.mkdir()
        ssh = self.stubs / "ssh"
        ssh.write_text(STUB_SSH)
        ssh.chmod(0o755)
        self.ssh_log = self.tmp / "ssh.log"
        self.key = self.tmp / KEY_REL
        self.key.parent.mkdir()
        self.key.write_text("not a real key\n")

    def write_targets(self, text):
        d = self.root / "etc" / "superbench-deploy"
        d.mkdir(parents=True, exist_ok=True)
        (d / "targets.env").write_text(text)

    def good_targets(self):
        self.write_targets(
            "# Written by the provisioning; edit there.\n"
            "\n"
            "BENCH_SSH=superbench-upgrade\n"
            f"BENCH_KEY={self.key}\n"
            "OTHER=ignored\n"
        )

    def run_release(self, *args, ssh_exit=0, stdout=subprocess.PIPE):
        env = dict(os.environ)
        env.update(
            PATH=f"{self.stubs}:{env['PATH']}",
            SB_ROOT=str(self.root),
            STUB_SSH_LOG=str(self.ssh_log),
            STUB_SSH_EXIT=str(ssh_exit),
        )
        return subprocess.run(
            ["bash", str(SCRIPT), *args],
            env=env,
            # keys/upgrade exists relative to here, so only the absolute-path guard refuses it.
            cwd=self.tmp,
            stdout=stdout,
            stderr=subprocess.PIPE,
            text=True,
            timeout=30,
        )

    def ssh_argv(self):
        return self.ssh_log.read_text().splitlines() if self.ssh_log.exists() else None

    def test_exact_ssh_argv(self):
        self.good_targets()
        r = self.run_release(TAG)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(
            self.ssh_argv(),
            ["-i", str(self.key), "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
             "superbench-upgrade", TAG],
        )
        self.assertIn("upgrade: done stub", r.stdout)

    def test_exit_code_passes_through(self):
        self.good_targets()
        for code in (0, 1, 3, 255):
            with self.subTest(code=code):
                r = self.run_release(TAG, ssh_exit=code)
                self.assertEqual(r.returncode, code, r.stderr)
                self.assertIsNotNone(self.ssh_argv())

    def test_bad_tag_is_usage(self):
        self.good_targets()
        for args in ((), ("1.2.3",), ("v1.2",), ("v1.2.3-rc.1",), ("v1.2.3 x",), ("-v1.2.3",),
                     (TAG, "extra"), ("v1.2.3\n",)):
            with self.subTest(args=args):
                r = self.run_release(*args)
                self.assertEqual(r.returncode, 2, r.stderr)
                self.assertIn("usage", r.stderr)
                self.assertIsNone(self.ssh_argv())

    def test_missing_targets_file(self):
        r = self.run_release(TAG)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("no targets file", r.stderr)
        self.assertIn("targets.env", r.stderr)
        self.assertIsNone(self.ssh_argv())

    def test_bad_targets_refused(self):
        cases = {
            "no key": "BENCH_SSH=superbench-upgrade\n",
            "no destination": f"BENCH_KEY={self.key}\n",
            "not key=value": f"BENCH_SSH=superbench-upgrade\nBENCH_KEY={self.key}\nexport X\n",
            "option as destination": f"BENCH_SSH=-oProxyCommand=x\nBENCH_KEY={self.key}\n",
            "two words": f"BENCH_SSH=a b\nBENCH_KEY={self.key}\n",
            "relative key": "BENCH_SSH=superbench-upgrade\nBENCH_KEY=keys/upgrade\n",
            "unreadable key": "BENCH_SSH=superbench-upgrade\nBENCH_KEY=/nonexistent/key\n",
            "shell in a value": f"BENCH_SSH=$(touch {self.tmp}/pwned)\nBENCH_KEY={self.key}\n",
        }
        for name, text in cases.items():
            with self.subTest(case=name):
                self.write_targets(text)
                r = self.run_release(TAG)
                self.assertEqual(r.returncode, 1, r.stderr)
                self.assertIn("release:", r.stderr)
                self.assertIsNone(self.ssh_argv())
        self.assertFalse((self.tmp / "pwned").exists())

    def test_last_line_without_newline(self):
        self.write_targets(f"BENCH_KEY={self.key}\nBENCH_SSH=superbench-upgrade")
        r = self.run_release(TAG)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.ssh_argv()[-2:], ["superbench-upgrade", TAG])

    def test_closed_stdout_still_passes_the_exit_code(self):
        # A dropped CI channel: every write to stdout fails. Without SIGPIPE ignored, the first
        # line would kill the script before ssh ran.
        self.good_targets()
        r_fd, w_fd = os.pipe()
        os.close(r_fd)
        try:
            r = self.run_release(TAG, ssh_exit=3, stdout=w_fd)
        finally:
            os.close(w_fd)
        self.assertEqual(r.returncode, 3, r.stderr)
        self.assertIsNotNone(self.ssh_argv())


if __name__ == "__main__":
    unittest.main()
