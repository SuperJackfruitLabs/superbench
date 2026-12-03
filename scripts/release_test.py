"""scripts/release.sh ships every executable the managed installer installs."""
from pathlib import Path
import runpy
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]


class ReleaseCommands(unittest.TestCase):
    def test_release_lists_six_commands(self):
        listed = subprocess.run(["bash", str(ROOT / "scripts/release.sh"), "--commands"], check=True,
                                capture_output=True, text=True).stdout.split()
        self.assertEqual(listed, ["bench", "benchd", "bench-quota", "bench-payload", "bench-sftp", "bench-web"])
        for name in listed:
            self.assertTrue((ROOT / "cmd" / name / "main.go").is_file(), name)
        installer = runpy.run_path(str(ROOT / "deploy/linux/install.py"), run_name="release_test")
        self.assertEqual(sorted(Path(p).name for p in installer["EXECUTABLES"]), sorted(listed))


if __name__ == "__main__":
    unittest.main()
