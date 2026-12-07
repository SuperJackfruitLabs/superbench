#!/usr/bin/env python3
"""Does a pull request need the Go suite? Prints `go=true` or `go=false`.

Usage: ci_scope.py <base sha>  (compares <base>...HEAD in the current checkout)

The `check` job's suite (scripts/check-ci.py) reads no Markdown, and the docs site and the
landing page have jobs of their own. A pull request whose every changed path is one of those
skips the suite; anything else, an empty or unreadable diff included, runs it. Pushes to main
and tags always run it: the release gate reads main's run, never a pull request's.
"""
import subprocess
import sys

SKIPPABLE_DIRS = ('docs-site/', 'landing/')


def needs_go(paths):
    """True unless there is at least one path and every path is Markdown or a site's own."""
    paths = [p for p in paths if p]
    if not paths:
        return True
    return not all(p.endswith('.md') or p.startswith(SKIPPABLE_DIRS) for p in paths)


def main(argv):
    if len(argv) != 2:
        print('usage: ci_scope.py <base sha>', file=sys.stderr)
        return 2
    try:
        out = subprocess.run(['git', 'diff', '--name-only', '-z', f'{argv[1]}...HEAD'],
                             check=True, capture_output=True).stdout
        paths = out.decode('utf-8', 'surrogateescape').split('\0')
    except (OSError, subprocess.CalledProcessError) as err:
        print(f'ci_scope: cannot read the diff ({err}); running the suite', file=sys.stderr)
        paths = []
    print(f"go={'true' if needs_go(paths) else 'false'}")
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
