#!/usr/bin/env python3
"""Would install.py --upgrade refuse a packaged file on this host? Read-only.

install.py --upgrade replaces only the six executables. Every other file it places (the
units, the start wrapper, the sudo rule, sysusers, tmpfiles) must already be exactly this
release's, or it refuses: such a release needs its own reviewed procedure. upgrade.sh runs
this check before it stops benchd, so that refusal changes nothing on the host.

It takes the file list and the checks from install.py itself (packaged, checked_path,
check_env), so the two cannot drift. A file the host does not have yet is not a
difference: the installer creates it. Prints one "<path> <reason>" line per difference
and exits 1 when there is any, 0 otherwise.
"""
import argparse
import os
from pathlib import Path
import stat
import sys

import install


def differences(root, managed=True):
    found = []
    for relative, (data, mode) in install.packaged(managed).items():
        shown = "/" + relative
        try:
            path = install.checked_path(root, relative)
            if not path.exists():
                continue
            st = path.stat()
            if relative == install.ENV_FILE:
                # Operator configuration: validated, never compared.
                install.check_env(path, st)
                continue
        except ValueError as error:
            found.append(shown + " is refused: " + str(error))
            continue
        if not stat.S_ISREG(st.st_mode) or path.read_bytes() != data:
            found.append(shown + " differs")
        elif stat.S_IMODE(st.st_mode) != mode:
            found.append("%s has mode %o, not %o" % (shown, stat.S_IMODE(st.st_mode), mode))
        elif os.geteuid() == 0 and st.st_uid != 0:
            found.append(shown + " is not root owned")
    return found


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, required=True)
    args = parser.parse_args(argv)
    found = differences(args.root)
    for line in found:
        print(line)
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main())
