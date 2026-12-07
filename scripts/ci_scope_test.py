"""ci_scope: which pull requests may skip the Go suite."""
from pathlib import Path
import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_scope  # noqa: E402

SCRIPT = Path(__file__).resolve().parent / 'ci_scope.py'
WORKFLOW = Path(__file__).resolve().parent.parent / '.forgejo/workflows/ci.yml'


class NeedsGo(unittest.TestCase):
    def test_markdown_and_sites_only_skip(self):
        for paths in (['CHANGELOG.md'],
                      ['CHANGELOG.md', 'docs/pilot-installation.md', 'web/app/README.md'],
                      ['docs-site/src/content/docs/start/deploys.md', 'docs-site/package.json'],
                      ['landing/src/pages/index.astro', 'README.md']):
            with self.subTest(paths=paths):
                self.assertFalse(ci_scope.needs_go(paths))

    def test_anything_else_runs(self):
        for paths in ([], [''],
                      ['CHANGELOG.md', 'internal/webui/embed.go'],
                      ['docs/caches-output.txt'],
                      ['.forgejo/workflows/ci.yml'],
                      ['scripts/ci_scope.py'],
                      ['deploy/release/upgrade.sh'],
                      ['web/app/src/App.svelte'],
                      ['docs-site.md.go'],
                      ['landingpage/x.md.sh']):
            with self.subTest(paths=paths):
                self.assertTrue(ci_scope.needs_go(paths))


class Command(unittest.TestCase):
    def git(self, *args):
        subprocess.run(['git', *args], cwd=self.repo, check=True, capture_output=True,
                       env={**os.environ, 'GIT_AUTHOR_NAME': 't', 'GIT_AUTHOR_EMAIL': 't@x',
                            'GIT_COMMITTER_NAME': 't', 'GIT_COMMITTER_EMAIL': 't@x'})

    def run_scope(self, base):
        return subprocess.run([sys.executable, str(SCRIPT), base], cwd=self.repo,
                              capture_output=True, text=True)

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.repo = self.tmp.name
        self.git('init', '-q')
        Path(self.repo, 'a.go').write_text('package a\n')
        self.git('add', '-A')
        self.git('commit', '-qm', 'base')
        self.base = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=self.repo, check=True,
                                   capture_output=True, text=True).stdout.strip()

    def tearDown(self):
        self.tmp.cleanup()

    def test_changelog_only_pull_request_skips(self):
        Path(self.repo, 'CHANGELOG.md').write_text('# x\n')
        self.git('add', '-A')
        self.git('commit', '-qm', 'notes')
        result = self.run_scope(self.base)
        self.assertEqual((result.returncode, result.stdout), (0, 'go=false\n'))

    def test_code_change_runs(self):
        Path(self.repo, 'a.go').write_text('package a\n\nvar X = 1\n')
        self.git('commit', '-qam', 'code')
        self.assertEqual(self.run_scope(self.base).stdout, 'go=true\n')

    def test_unknown_base_runs(self):
        result = self.run_scope('0' * 40)
        self.assertEqual((result.returncode, result.stdout), (0, 'go=true\n'))


class Workflow(unittest.TestCase):
    def test_check_job_gates_only_pull_requests(self):
        text = WORKFLOW.read_text()
        check = text[text.index('  check:\n'):text.index('  privileged-identity:\n')]
        self.assertIn('python3 scripts/ci_scope.py "$BASE"', check)
        self.assertIn("github.event_name != 'pull_request' || steps.scope.outputs.go == 'true'",
                      check)
        # The suite step itself is gated, and the trusted-ref step (main pushes) is not.
        suite = check[check.index('python3 scripts/check-ci.py') - 200:]
        self.assertIn('steps.scope.outputs.go', suite)
        trusted = check[check.index('id: trusted_ref'):check.index('python3 scripts/check-trusted-ref.py')]
        self.assertNotIn('steps.scope', trusted)


if __name__ == '__main__':
    unittest.main()
