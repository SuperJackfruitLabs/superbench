#!/usr/bin/env python3
"""Install a reviewed Linux payload without starting the service or replacing config.

Use --root /absolute/staging to inspect a package image first. For a fresh host,
--root / --prepare creates its accounts/directories and reloads systemd. On the
live root, --identity then writes the payload policy and service identity derived
from those accounts, --activation writes the all-false activation file, and
--storage writes the indexed storage policy and initializes its empty ledger once.
Starting or enabling the service is a separate operator action after configuration.

A managed install also places the superbench-cache account, which owns the shared
package store for Fresh workspaces and never runs repository code; --prepare and,
on the live root, --upgrade create it. The store itself is optional host policy
(PayloadStoreBytes and PayloadStoreInodes in the storage budgets); see
docs/caches.md.

A managed install also places bench-web, its superbench-web account and its unit;
the unit is never enabled or started. On the live root, --prepare and --upgrade
create that account and record its uid as BENCHD_WEB_RELAY_UID in benchd.env.
They, and --web-capability alone, also write the unit's drop-in granting only
CAP_NET_BIND_SERVICE when the activation file sets web_acme or a web_address port
below 1024, and remove it otherwise.

An installed file that differs is refused, except in --upgrade mode: then only the
six executables (bench, benchd, bench-quota, bench-payload, bench-sftp, bench-web) may
differ, only from the previous revision's reviewed SHA256SUMS, and only to the bytes the new build's --sums lists. Each is backed up first and replaced atomically while the unit is
stopped. Every other installed file must still be identical, except the
operator's /etc/superbench/benchd.env: it is created once from the package and
afterwards only validated, never compared or replaced, in every mode.
"""
import argparse
import grp
import hashlib
import json
import os
from pathlib import Path
import platform
import pwd
import re
import stat
import struct
import subprocess
import sys
import tempfile


def checked_path(root, relative):
    path = root / relative
    for current in [path, *path.parents]:
        if current.is_symlink():
            raise ValueError("refusing symlink in installation path: " + str(current))
        if not current.exists():
            continue
        st = current.stat()
        if current != path and not stat.S_ISDIR(st.st_mode):
            raise ValueError("non-directory installation parent: " + str(current))
        if current != path:
            # A sticky root-owned /tmp is safe for a private staging root. Other
            # writable ancestors would permit swapping a checked destination.
            if st.st_mode & 0o022 and not (st.st_uid == 0 and st.st_mode & stat.S_ISVTX):
                raise ValueError("writable installation parent: " + str(current))
            if st.st_uid not in (0, os.geteuid()):
                raise ValueError("untrusted installation parent owner: " + str(current))
    return path


def static_helper(data, name="bench-payload"):
    """Reject a loader or shared-library dependency in a managed payload executable."""
    if len(data) < 64:
        raise ValueError(name + " requires a complete static ELF64 header")
    offset = struct.unpack_from("<Q", data, 32)[0]
    size, count = struct.unpack_from("<HH", data, 54)
    if size != 56 or count == 0 or offset < 64 or offset + size * count > len(data):
        raise ValueError(name + " has invalid ELF program headers")
    for index in range(count):
        kind, _, start, _, _, length, _, _ = struct.unpack_from("<IIQQQQQQ", data, offset + index * size)
        if start + length > len(data):
            raise ValueError(name + " has an invalid ELF segment")
        if kind == 3:
            raise ValueError(name + " must not use a dynamic interpreter")
        if kind == 2:
            if length % 16:
                raise ValueError(name + " has an invalid dynamic section")
            for position in range(start, start + length, 16):
                tag, _ = struct.unpack_from("<qQ", data, position)
                if tag == 1:
                    raise ValueError(name + " must not depend on shared libraries")
                if tag == 0:
                    break


DAEMON_ACCOUNT = "superbench"
PAYLOAD_ACCOUNT = "superbench-payload"
# bench-web's account: a member of the daemon's group (socket access), and
# benchd's web relay uid. It holds no grants of its own.
WEB_ACCOUNT = "superbench-web"
WEB_SYSUSERS = "/usr/lib/sysusers.d/superbench-web.conf"
# The shared package store's account (internal/payloadstore.Account): no login, no
# home, no sudo, its own group; the payload helper drops to it to fill the store.
CACHE_ACCOUNT = "superbench-cache"
CACHE_SYSUSERS = "/usr/lib/sysusers.d/superbench-cache.conf"
DATA_ROOT = "/srv/superbench-data"
STATE_ROOT = "/var/lib/superbench/state"
# superbench-start passes the unit's delegated cgroup; this is its standard path.
CGROUP_ROOT = "/sys/fs/cgroup/system.slice/superbench.service"
NOLOGIN = ("/usr/sbin/nologin", "/sbin/nologin", "/bin/false", "/usr/bin/false")
POLICY_FILE = "etc/superbench/payload-policy.json"
REGISTRY_FILE = "etc/superbench/service-identity.json"
ACTIVATION_FILE = "etc/superbench/activation.json"
ACTIVATION_SWITCHES = ("fresh_payload", "finite_io", "receipt_lookup", "cancellation",
                       "registration_observation")
STORAGE_FILE = "etc/superbench/storage.json"
UNIT_FILE = "etc/systemd/system/superbench.service"
WEB_UNIT_FILE = "etc/systemd/system/superbench-web.service"
QUOTA_HELPER = "/usr/local/libexec/bench-quota"
# The indexed journal needs a private root-owned ledger parent; tmpfiles creates
# /var/lib/superbench-quota 0700 root, and initialize-indexed creates the ledger.
QUOTA_PARENT = "/var/lib/superbench-quota"
LEDGER = QUOTA_PARENT + "/ledger"
BYTE_BUDGETS = ("BenchBytes", "StoreBytes", "MirrorBytes", "ReserveBytes")
INODE_BUDGETS = ("BenchInodes", "StoreInodes", "MirrorInodes", "ReserveInodes")
# The payload store's caps are optional: both, or neither (no store).
STORE_BUDGETS = ("PayloadStoreBytes", "PayloadStoreInodes")
LEGACY_STORAGE = ("in-place conversion of a legacy storage policy or ledger to the indexed "
                  "operation journal is not supported; see docs/pilot-installation.md")
# Conservative path syntax: Go and Python encode these bytes identically in JSON.
POLICY_PATH = re.compile(r"/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*")


def canonical(value):
    return json.dumps(value, separators=(",", ":"), ensure_ascii=False).encode()


def identity_documents(daemon, payload_ids, cgroup_root=CGROUP_ROOT):
    """Return the private payload policy and public service identity entries.

    The bytes are the canonical forms internal/payloadpolicy and
    internal/serviceidentity accept: payloadpolicy.Policy fields in declaration
    order, and a registry whose PolicySHA256 hashes those exact policy bytes.
    """
    ids = [*daemon, *payload_ids]
    if len(ids) != 4 or any(type(value) is not int or not 0 < value < 2**32 - 1 for value in ids):
        raise ValueError("payload policy needs four nonzero numeric account IDs")
    if daemon[0] == payload_ids[0] or daemon[1] == payload_ids[1]:
        raise ValueError("the payload account must not share the daemon's user or group")
    for path in (DATA_ROOT, STATE_ROOT, cgroup_root):
        if (not isinstance(path, str) or len(path) > 4096 or not POLICY_PATH.fullmatch(path)
                or os.path.normpath(path) != path):
            raise ValueError("payload policy roots must be normalized absolute paths: " + repr(path))
    policy = {"DaemonUID": daemon[0], "DaemonGID": daemon[1], "PayloadUID": payload_ids[0],
              "PayloadGID": payload_ids[1], "DataRoot": DATA_ROOT, "StateRoot": STATE_ROOT,
              "CgroupRoot": cgroup_root}
    private = canonical(policy)
    registry = {"Version": "superbench.service-identity.v1",
                "LayoutVersion": "superbench.payload-layout.v1", "Policy": policy,
                "PolicySHA256": hashlib.sha256(private).hexdigest()}
    return {POLICY_FILE: (private, 0o600), REGISTRY_FILE: (canonical(registry), 0o644)}


def activation_document():
    """The default-off activation file benchd reads (internal/activation)."""
    lines = ['  "version": "superbench.activation.v1"']
    lines += ['  "%s": false' % name for name in ACTIVATION_SWITCHES]
    return {ACTIVATION_FILE: (("{\n" + ",\n".join(lines) + "\n}\n").encode(), 0o644)}


def read_budgets(path):
    """The operator's reviewed byte and inode budgets, checked as hoststorage.Policy.Validate does."""
    raw = Path(path).read_bytes()
    if len(raw) > 64 << 10:
        raise ValueError("storage budgets exceed 64 KiB")
    document = json.loads(raw, object_pairs_hook=lambda pairs: ("object", pairs))
    if not isinstance(document, tuple) or len(dict(document[1])) != len(document[1]):
        raise ValueError("storage budgets must be one JSON object without duplicate keys")
    budgets = dict(document[1])
    store = set(budgets) & set(STORE_BUDGETS)
    if sorted(set(budgets) - store) != sorted(BYTE_BUDGETS + INODE_BUDGETS) or store and len(store) != 2:
        raise ValueError("storage budgets need exactly: " + ", ".join(BYTE_BUDGETS + INODE_BUDGETS)
                         + " (and optionally both " + " and ".join(STORE_BUDGETS) + ")")
    for name, value in budgets.items():
        if type(value) is not int:
            raise ValueError("storage budget must be an integer: " + name)
        if name in BYTE_BUDGETS + STORE_BUDGETS[:1] and not (1024 <= value <= 1 << 50 and value % 1024 == 0):
            raise ValueError("byte budgets must be positive whole KiB, at most 1 PiB: " + name)
        if name in INODE_BUDGETS + STORE_BUDGETS[1:] and not 0 < value <= 1 << 40:
            raise ValueError("inode budgets must be explicit positive counts, at most 2^40: " + name)
    return budgets


def storage_document(daemon, budgets):
    """The root-owned /etc/superbench/storage.json selecting the indexed journal.

    Field names are hoststorage.Policy's; its strict decoder refuses any other.
    """
    policy = {"OperationJournal": "indexed-v2", "Root": DATA_ROOT, "Ledger": LEDGER,
              "OwnerUID": daemon[0], "OwnerGID": daemon[1]}
    policy.update((name, budgets[name]) for name in BYTE_BUDGETS + INODE_BUDGETS + STORE_BUDGETS if name in budgets)
    return {STORAGE_FILE: ((json.dumps(policy, indent=2) + "\n").encode(), 0o644)}


def storage_state(root):
    """Return "fresh" when the indexed ledger still has to be initialized, or
    "initialized" when an earlier run finished it. A legacy policy or ledger, or
    a partial initialization, refuses: the code cannot convert or adopt either.
    """
    policy = checked_path(root, STORAGE_FILE)
    parent = checked_path(root, QUOTA_PARENT[1:])
    names = set(os.listdir(parent)) if parent.is_dir() else set()
    if os.path.lexists(policy):
        try:
            indexed = json.loads(policy.read_bytes()).get("OperationJournal") == "indexed-v2"
        except (ValueError, AttributeError):
            indexed = False
        if not indexed:
            raise ValueError("existing " + str(policy) + " does not select the indexed journal; " + LEGACY_STORAGE)
    if names - {"ledger", "ledger.format-v2"}:
        raise ValueError("existing quota ledger in " + str(parent) + "; " + LEGACY_STORAGE)
    present = names & {"ledger", "ledger.format-v2"}
    if not present:
        return "fresh"
    if len(present) == 2 and os.path.lexists(policy):
        ready = format_ready(parent / "ledger.format-v2")
        if ready == FORMAT_READY:
            return "initialized"
        if ready == DEVICE_FORMAT_READY:
            raise ValueError(DEVICE_STORAGE % parent)
    raise ValueError(PARTIAL_STORAGE % parent)


PARTIAL_STORAGE = ("partial indexed ledger initialization retained in %s: initialize-indexed did not "
                   "write its ready record. It is never adopted or retried; the service stays masked. "
                   "See \"Recover a partial initialization\" in docs/pilot-installation.md")
FORMAT_INTENT = {"version", "ledger", "nonce"}
DEVICE_STORAGE = ("indexed ledger in %s was initialized by an earlier SuperBench revision that pinned the "
                  "state filesystem's device number, which can change at boot; the helper refuses it. "
                  "See \"Reinitialize the indexed ledger\" in docs/pilot-installation.md")
FORMAT_READY = {"inode", "lock_inode", "database_inode", "authority"}
DEVICE_FORMAT_READY = {"device", "inode", "lock_device", "lock_inode", "database_device", "database_inode",
                       "authority"}


def format_ready(path):
    """The ready line's keys when initialize-indexed finished: its format file holds
    the intent line and then the ready line it appends last
    (internal/quotaoperationjournal). None otherwise."""
    try:
        raw = path.read_bytes()
        lines = raw.split(b"\n")
        if len(raw) > 2048 or len(lines) != 3 or lines[2]:
            return None
        intent, ready = json.loads(lines[0]), json.loads(lines[1])
    except (OSError, ValueError):
        return None
    if isinstance(intent, dict) and set(intent) == FORMAT_INTENT and intent["ledger"] == LEDGER and isinstance(ready, dict):
        return set(ready)
    return None


def masked_unit(root):
    """The unit path, and whether it is the /dev/null mask initialization uses."""
    path = checked_path(root, os.path.dirname(UNIT_FILE)) / os.path.basename(UNIT_FILE)
    return path, path.is_symlink() and os.readlink(path) == "/dev/null"


def check_data_mount(path=DATA_ROOT, mountinfo="/proc/self/mountinfo", stat=os.stat):
    """Refuse unless path is the root of a mounted XFS filesystem enforcing project quotas.

    Without the mount, state and the ledger would describe the root filesystem's
    directory, and the volume mounted over it later would not match them.
    """
    hint = "; mount the data volume (persistently, see docs/pilot-installation.md) first"
    try:
        separate = stat(path).st_dev != stat(os.path.dirname(path)).st_dev
    except FileNotFoundError:
        separate = False
    if not separate:
        raise ValueError(path + " is not a mounted filesystem" + hint)
    found = None
    for line in Path(mountinfo).read_text().splitlines():
        mount, _, source = line.partition(" - ")
        fields, tail = mount.split(), source.split()
        if len(fields) >= 5 and fields[4] == path and len(tail) >= 3:
            found = fields[3], tail[0], tail[2].split(",")  # the last mount is the visible one
    if found is None or found[0] != "/" or found[1] != "xfs":
        raise ValueError(path + " must be the root of a mounted XFS filesystem" + hint)
    if not {"prjquota", "pquota"} & set(found[2]) or "pqnoenforce" in found[2]:
        raise ValueError(path + " must be mounted with enforced project quotas (prjquota)" + hint)
    if "nouuid" in found[2]:
        raise ValueError(path + " must not be mounted with nouuid: the ledger identifies the volume by its UUID" + hint)


UNIT_INSTALLED = ("the service unit is already installed; the indexed ledger can only be "
                  "initialized during a first install. See docs/pilot-installation.md")


def initialize_storage(root, run):
    """Run the direct-root, first-install-only bench-quota initialize-indexed.

    Its installation gate requires the service to be masked and stopped, so the
    unit file is installed only after this returns. On failure the service stays
    masked, without its unit file, and nothing is retried or removed.
    """
    mask, masked = masked_unit(root)
    if not masked:
        if os.path.lexists(mask):
            raise ValueError(UNIT_INSTALLED)
        make_parents(mask.parent)
        os.symlink("/dev/null", mask)
    run(["systemctl", "daemon-reload"], check=True)
    try:
        run([QUOTA_HELPER, "initialize-indexed"], check=True)
    except subprocess.CalledProcessError:
        raise ValueError("bench-quota initialize-indexed refused or failed; the service stays masked "
                         "without its unit file. See docs/pilot-installation.md") from None


def verify_storage(run):
    """The helper's read-only operation-info opens the indexed journal, which
    needs its ready record: the real check that initialization finished."""
    try:
        run([QUOTA_HELPER, "operation-info"], check=True, stdout=subprocess.DEVNULL)
    except subprocess.CalledProcessError:
        raise ValueError("bench-quota operation-info cannot open the indexed journal; the service is not "
                         "unmasked. See docs/pilot-installation.md") from None


class MissingAccount(ValueError):
    """The account or its group does not exist yet; --prepare creates it."""


def account_ids(name, getpwnam=pwd.getpwnam, getgrnam=grp.getgrnam, getpwall=pwd.getpwall):
    """Numeric IDs of a product system account that sysusers created."""
    try:
        user, group = getpwnam(name), getgrnam(name)
    except KeyError:
        raise MissingAccount("account or group is missing: " + name) from None
    if user.pw_gid != group.gr_gid or user.pw_uid == 0 or user.pw_shell not in NOLOGIN:
        raise ValueError("refusing a foreign account (expected a nologin system account "
                         "with its own group): " + name)
    # Socket clients join the daemon's group; nobody may share the payload's or
    # the store account's, as a supplementary member or another's primary group.
    if name in (PAYLOAD_ACCOUNT, CACHE_ACCOUNT):
        if group.gr_mem:
            raise ValueError("the " + name + " group must have no members")
        others = sorted(u.pw_name for u in getpwall() if u.pw_gid == group.gr_gid and u.pw_name != name)
        if others:
            raise ValueError("the " + name + " group must be no other account's primary group: " + ", ".join(others))
    return user.pw_uid, user.pw_gid


def installed_identity(cgroup_root, lookup=account_ids):
    return identity_documents(lookup(DAEMON_ACCOUNT), lookup(PAYLOAD_ACCOUNT), cgroup_root)


def preflight_identity(root, prepare, lookup=account_ids):
    """Return True when the identity must wait for --prepare to create accounts.

    A foreign existing account refuses here, before any effect, even with
    --prepare: sysusers would keep it. Identity documents without both accounts
    belong to someone else; refuse them rather than overwrite or adopt them.
    """
    missing = []
    for name in (DAEMON_ACCOUNT, PAYLOAD_ACCOUNT):
        try:
            lookup(name)
        except MissingAccount as error:
            missing.append(error)
    if not missing:
        return False
    if not prepare:
        raise missing[0]
    for relative in (POLICY_FILE, REGISTRY_FILE):
        if os.path.lexists(checked_path(root, relative)):
            raise ValueError("identity document exists without its accounts: " + relative)
    return True


def payload(bin_dir, managed):
    result = {}
    architecture = None
    executables = [
        ("bench", "usr/local/bin/bench"),
        ("benchd", "usr/local/bin/benchd"),
        ("bench-quota", "usr/local/libexec/bench-quota"),
    ]
    if managed:
        executables.append(("bench-payload", "usr/local/libexec/bench-payload"))
        # bench-payload execs the SFTP server after the drop to the payload account.
        executables.append(("bench-sftp", "usr/local/libexec/bench-sftp"))
        # Web needs remote access, which needs the managed (Fresh) layout.
        executables.append(("bench-web", "usr/local/bin/bench-web"))
    for name, target in executables:
        source = bin_dir / name
        data = source.read_bytes()
        if data[:4] != b"\x7fELF" or len(data) < 20 or data[4:6] != b"\x02\x01":
            raise ValueError("expected Linux 64-bit little-endian ELF: " + name)
        machine = int.from_bytes(data[18:20], "little")
        if machine not in (62, 183) or (architecture is not None and machine != architecture):
            raise ValueError("payload must use one supported architecture (amd64 or arm64)")
        architecture = machine
        if name in ("bench-payload", "bench-sftp"):
            static_helper(data, name)
        result[target] = (data, 0o755)
    result.update(packaged(managed))
    return result


def packaged(managed):
    """Every file the installer places other than the executables: {target: (bytes, mode)}.

    deploy/release/upgrade.sh compares these with the installed ones before an upgrade,
    through upgrade_check.py, so the two lists cannot drift.
    """
    here = Path(__file__).resolve().parent
    result = {}
    for source, target, mode in [
        ("superbench.service", "etc/systemd/system/superbench.service", 0o644),
        ("superbench-start", "usr/local/libexec/superbench-start", 0o755),
        ("benchd.env", "etc/superbench/benchd.env", 0o644),
        ("superbench.sysusers", "usr/lib/sysusers.d/superbench.conf", 0o644),
        ("superbench.tmpfiles", "usr/lib/tmpfiles.d/superbench.conf", 0o644),
    ]:
        result[target] = ((here / source).read_bytes(), mode)
    if managed:
        text = result["usr/lib/tmpfiles.d/superbench.conf"][0].replace(
            b"/srv/superbench-data 0700 superbench superbench",
            b"/srv/superbench-data 0755 root root",
        )
        result["usr/lib/tmpfiles.d/superbench.conf"] = (text, 0o644)
        result["etc/sudoers.d/superbench"] = ((here / "superbench.sudoers").read_bytes(), 0o440)
        result["usr/lib/sysusers.d/superbench-payload.conf"] = (
            (here / "superbench-payload.sysusers").read_bytes(), 0o644)
        result[WEB_UNIT_FILE] = ((here / "superbench-web.service").read_bytes(), 0o644)
        result[WEB_SYSUSERS[1:]] = ((here / "superbench-web.sysusers").read_bytes(), 0o644)
        result[CACHE_SYSUSERS[1:]] = ((here / "superbench-cache.sysusers").read_bytes(), 0o644)
    return result


def make_parents(directory):
    """Create missing directories 0755 whatever the caller's umask.

    benchd runs as its own account: it must search /etc/superbench and refuses a
    group- or world-writable one that holds the activation file.
    """
    missing = []
    while not os.path.lexists(directory):
        missing.append(directory)
        directory = directory.parent
    for path in reversed(missing):
        try:
            os.mkdir(path, 0o755)
        except FileExistsError:
            continue
        os.chmod(path, 0o755)


EXECUTABLES = ("usr/local/bin/bench", "usr/local/bin/benchd", "usr/local/libexec/bench-quota",
               "usr/local/libexec/bench-payload", "usr/local/libexec/bench-sftp", "usr/local/bin/bench-web")
SUMS_LINE = re.compile(r"([0-9a-f]{64})  ([a-z-]+)")


def read_previous(path):
    """Return {executable name: SHA-256} from the previous revision's SHA256SUMS."""
    sums = {}
    for line in Path(path).read_text().splitlines():
        match = SUMS_LINE.fullmatch(line)
        if not match or match.group(2) in sums:
            raise ValueError("previous SHA256SUMS must be sha256sum lines, each name once: " + str(path))
        sums[match.group(2)] = match.group(1)
    if not set(sums) & {Path(target).name for target in EXECUTABLES}:
        raise ValueError("previous SHA256SUMS lists no SuperBench executable: " + str(path))
    return sums


def verify_incoming(entries, sums):
    """Refuse an incoming executable whose bytes are not the reviewed new build."""
    for relative in EXECUTABLES:
        if relative not in entries:
            continue
        name = Path(relative).name
        if sums.get(name) != hashlib.sha256(entries[relative][0]).hexdigest():
            raise ValueError("incoming executable does not match the new build's SHA256SUMS: " + name)


class Upgrade:
    """Replace only the reviewed previous executables, backing each one up first."""

    def __init__(self, previous, backup):
        backup = Path(backup)
        if not backup.is_absolute() or str(backup) != os.path.normpath(str(backup)):
            raise ValueError("upgrade backup must be an absolute normalized path")
        self.previous, self.backup, self.replaced = dict(previous), backup, []

    def accept(self, relative, path, st, mode):
        """Refuse anything but the exact previous build, as a plain root-owned file."""
        name = Path(relative).name
        if relative not in EXECUTABLES:
            return False
        if name not in self.previous:
            raise ValueError("installed executable is not in the previous SHA256SUMS: " + str(path))
        old = path.read_bytes()
        if (stat.S_IMODE(st.st_mode) != mode or st.st_nlink != 1 or os.geteuid() == 0 and st.st_uid != 0
                or hashlib.sha256(old).hexdigest() != self.previous[name]):
            raise ValueError("installed executable is not the previous reviewed build; refusing "
                             "replacement: " + str(path))
        self.replaced.append((relative, path, old))
        return True

    def save(self, root):
        """Write every replaced executable into a new private backup directory."""
        if not self.replaced:
            return
        checked_path(Path("/"), str(self.backup)[1:])
        if not self.backup.parent.is_dir() or os.path.lexists(self.backup):
            raise ValueError("upgrade backup must be a new directory in an existing parent: " + str(self.backup))
        os.mkdir(self.backup, 0o700)
        os.chmod(self.backup, 0o700)
        sums = []
        for relative, _, old in self.replaced:
            name = Path(relative).name
            publish(self.backup / name, old, 0o600, replace=False)
            sums.append(hashlib.sha256(old).hexdigest() + "  " + name + "\n")
        publish(self.backup / "SHA256SUMS", "".join(sums).encode(), 0o600, replace=False)


def publish(path, data, mode, replace):
    """Publish complete bytes atomically: link a new name, or rename over an old one."""
    fd, stage = tempfile.mkstemp(prefix=".superbench-install-", dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(data)
            stream.flush()
            os.fchmod(stream.fileno(), mode)
            os.fsync(stream.fileno())
        if replace:
            os.replace(stage, path)
        else:
            os.link(stage, path)
        directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        if os.path.lexists(stage):
            os.unlink(stage)


def install(root, entries, upgrade=None):
    # Preflight every destination before writing any: conflicting config must
    # not leave a half-upgraded binary set. Only --upgrade replaces executables.
    for relative, (data, mode) in entries.items():
        path = checked_path(root, relative)
        if path.exists():
            st = path.stat()
            if relative == ENV_FILE:
                # Operator configuration: validated, kept, never compared or replaced.
                check_env(path, st)
                continue
            if (stat.S_ISREG(st.st_mode) and path.read_bytes() != data and upgrade is not None
                    and upgrade.accept(relative, path, st, mode)):
                continue
            if not stat.S_ISREG(st.st_mode) or path.read_bytes() != data:
                raise ValueError("existing file differs; refusing replacement: " + str(path))
            if stat.S_IMODE(st.st_mode) != mode:
                raise ValueError("existing file has unexpected permissions: " + str(path))
            if os.geteuid() == 0 and st.st_uid != 0:
                raise ValueError("existing file is not root owned: " + str(path))
    replaced = {relative for relative, _, _ in upgrade.replaced} if upgrade is not None else set()
    if upgrade is not None:
        upgrade.save(root)
    for relative, (data, mode) in entries.items():
        path = checked_path(root, relative)
        if relative in replaced:
            publish(path, data, mode, replace=True)
            continue
        if path.exists():
            continue
        make_parents(path.parent)
        # Publish complete files without replacing anything created concurrently.
        publish(path, data, mode, replace=False)


ENV_FILE = "etc/superbench/benchd.env"
UID_LIST = re.compile(r"([0-9]{1,10}(,[0-9]{1,10})*)?")
DURATION = re.compile(r"(0|([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))+)?")
# The settings superbench-start passes to benchd, each with the syntax benchd's
# flag parser accepts. An unset or empty one takes superbench-start's default.
ENV_SETTINGS = {
    "BENCHD_OPERATOR_UIDS": UID_LIST,
    "BENCHD_READER_UIDS": UID_LIST,
    "BENCHD_MAX_ACTIVE": re.compile(r"([1-9][0-9]{0,8})?"),
    "BENCHD_RETENTION_INTERVAL": DURATION,
    "BENCHD_MIRROR_TIMEOUT": DURATION,
    # Written by the installer from the superbench-web account (see web_account).
    "BENCHD_WEB_RELAY_UID": re.compile(r"([0-9]{1,10})?"),
}


def check_env(path, st):
    """Validate the operator's benchd.env without comparing it to the package.

    The file is operator configuration (operator reclaim needs the node's uid in
    BENCHD_OPERATOR_UIDS), so the installer creates it once and never replaces
    it. It must still be a plain root-owned file nobody else can write, holding
    only known settings, each once, with values benchd accepts: a misspelt name
    would otherwise be ignored silently and leave the default in force.
    """
    if not stat.S_ISREG(st.st_mode) or st.st_nlink != 1:
        raise ValueError("operator configuration must be a plain file with one link: " + str(path))
    if stat.S_IMODE(st.st_mode) & ~0o644:
        raise ValueError("operator configuration must be mode 0644 or stricter: " + str(path))
    if os.geteuid() == 0 and st.st_uid != 0:
        raise ValueError("existing file is not root owned: " + str(path))
    raw = path.read_bytes()
    if len(raw) > 64 << 10:
        raise ValueError("operator configuration exceeds 64 KiB: " + str(path))
    try:
        text = raw.decode("ascii")
    except UnicodeDecodeError:
        raise ValueError("operator configuration must be ASCII: " + str(path)) from None
    seen = set()
    for number, line in enumerate(text.splitlines(), 1):
        if not line.strip() or line.lstrip().startswith(("#", ";")):
            continue
        name, equals, value = line.partition("=")
        where = "%s line %d" % (path, number)
        if not equals or name not in ENV_SETTINGS:
            raise ValueError("operator configuration has an unknown setting (expected NAME=value with one of "
                             + ", ".join(ENV_SETTINGS) + "): " + where)
        if name in seen:
            raise ValueError("operator configuration sets " + name + " twice: " + where)
        seen.add(name)
        if not ENV_SETTINGS[name].fullmatch(value) or name.endswith(("_UIDS", "_UID")) and value and any(
                int(uid) >= 2**32 for uid in value.split(",")):
            raise ValueError("operator configuration has an invalid " + name + " value: " + where)


RELAY = "BENCHD_WEB_RELAY_UID"
NO_RELAY = ("warning: the %s account could not be created (%s); BENCHD_WEB_RELAY_UID was not written, "
            "so web cannot be turned on: benchd refuses web without it. Fix the account and rerun.")


def env_relay(root):
    """The env file's BENCHD_WEB_RELAY_UID value: "" when unset, None without the file."""
    path = checked_path(root, ENV_FILE)
    if not os.path.lexists(path):
        return None
    check_env(path, path.stat())
    value = ""
    for line in path.read_text().splitlines():
        if line.startswith(RELAY + "="):
            value = line.partition("=")[2]
    return value


def relay_uid(lookup):
    """superbench-web's uid, never root's or benchd's (benchd refuses either as the relay)."""
    uid = lookup(WEB_ACCOUNT)[0]
    try:
        daemon = lookup(DAEMON_ACCOUNT)[0]
    except MissingAccount:
        daemon = None
    if uid == daemon:
        raise ValueError("the superbench-web uid must differ from the superbench account's: " + str(uid))
    return uid


def check_relay(root, uid):
    """Refuse a benchd.env that names a relay other than the web account."""
    value = env_relay(root)
    if value and (uid is None or value != str(uid)):
        raise ValueError("benchd.env sets %s=%s, which is not the superbench-web account's uid (%s); "
                         "correct or clear it and rerun" % (RELAY, value, "none" if uid is None else uid))


def preflight_web(root, lookup):
    """Before any effect: a foreign superbench-web refuses (sysusers would keep it and add it to
    the daemon's group), and so does a benchd.env naming another relay."""
    try:
        uid = relay_uid(lookup)
    except MissingAccount:
        uid = None
    check_relay(root, uid)


def web_account(root, run, lookup):
    """Create superbench-web and record its uid as benchd's relay in the operator's benchd.env.

    Only the account's own uid is ever written, and only once the account exists. Without it
    the setting stays empty and a warning says so: web stays off (benchd refuses web without
    a relay uid) while everything else is installed.
    """
    try:
        run(["systemd-sysusers", WEB_SYSUSERS], check=True)
        uid = relay_uid(lookup)
    except (subprocess.CalledProcessError, MissingAccount) as error:
        print(NO_RELAY % (WEB_ACCOUNT, error), file=sys.stderr)
        return
    check_relay(root, uid)
    if env_relay(root) == str(uid):
        return
    path = checked_path(root, ENV_FILE)
    st = path.stat()
    lines = path.read_text().splitlines(True)
    setting = "%s=%d\n" % (RELAY, uid)
    found = [i for i, line in enumerate(lines) if line.startswith(RELAY + "=")]
    if found:
        lines[found[0]] = setting
    else:
        if lines and not lines[-1].endswith("\n"):
            lines[-1] += "\n"
        lines.append(setting)
    publish(path, "".join(lines).encode("ascii"), stat.S_IMODE(st.st_mode), replace=True)


NO_CACHE = ("warning: the %s account could not be created or is not ours (%s); Fresh workspaces keep their "
            "own per-bench caches until it exists. Fix the account and rerun.")


def cache_uid(lookup):
    """superbench-cache's uid: its own no-login account, never the daemon's, payload's or web's."""
    uid = lookup(CACHE_ACCOUNT)[0]
    for other in (DAEMON_ACCOUNT, PAYLOAD_ACCOUNT, WEB_ACCOUNT):
        try:
            if lookup(other)[0] == uid:
                raise ValueError("the %s uid must differ from the %s account's: %d" % (CACHE_ACCOUNT, other, uid))
        except MissingAccount:
            continue
    return uid


def preflight_cache(lookup):
    """Before any effect: a foreign superbench-cache refuses; sysusers would keep it."""
    try:
        cache_uid(lookup)
    except MissingAccount:
        pass


def cache_account(run, lookup):
    """Create superbench-cache. Without it the payload helper refuses every store fetch and
    Fresh workspaces keep their own caches; everything else is installed, with a warning."""
    try:
        run(["systemd-sysusers", CACHE_SYSUSERS], check=True)
        cache_uid(lookup)
    except (subprocess.CalledProcessError, ValueError) as error:
        print(NO_CACHE % (CACHE_ACCOUNT, error), file=sys.stderr)


# The only capability bench-web is ever given, and only for a port below 1024.
WEB_DROPIN = "etc/systemd/system/superbench-web.service.d/bind-port.conf"
WEB_DROPIN_BODY = (b"# Written by the SuperBench installer: web_acme is on or web_address's port is below 1024.\n"
                   b"[Service]\nCapabilityBoundingSet=CAP_NET_BIND_SERVICE\nAmbientCapabilities=CAP_NET_BIND_SERVICE\n")
PORT = re.compile(r"[0-9]{1,5}")


def web_low_port(root):
    """Whether the activation file has bench-web bind a port below 1024: web_acme (port 443) or
    web_address's port. No file, or web settings absent, is no."""
    path = checked_path(root, ACTIVATION_FILE)
    if not os.path.lexists(path):
        return False
    try:
        document = json.loads(path.read_bytes())
    except (ValueError, UnicodeDecodeError):
        document = None
    if not isinstance(document, dict):
        raise ValueError("the activation file is not a JSON object; cannot decide bench-web's port capability: "
                         + str(path))
    if document.get("web_acme") is True:
        return True
    address = document.get("web_address")
    port = address.rpartition(":")[2] if isinstance(address, str) else ""
    return bool(PORT.fullmatch(port)) and 0 < int(port) < 1024


def web_capability(root, low):
    """Write the drop-in granting CAP_NET_BIND_SERVICE alone when low; remove it otherwise."""
    path = checked_path(root, WEB_DROPIN)
    if not low:
        if os.path.lexists(path):
            os.unlink(path)
        return
    if path.is_file() and not path.is_symlink() and path.read_bytes() == WEB_DROPIN_BODY:
        return
    make_parents(path.parent)
    publish(path, WEB_DROPIN_BODY, 0o644, replace=True)


def unit_stopped(run=subprocess.run):
    """True only when systemd reports the unit inactive or failed with no main process."""
    shown = run(["systemctl", "show", "--property=ActiveState", "--property=MainPID", "superbench.service"],
                check=True, capture_output=True, text=True).stdout
    values = dict(line.split("=", 1) for line in shown.splitlines() if "=" in line)
    return values.get("ActiveState") in ("inactive", "failed") and values.get("MainPID") == "0"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin-dir", type=Path)
    parser.add_argument("--root", type=Path, required=True)
    parser.add_argument("--managed", action="store_true", help="keep data root owned; install fixed helper sudo rule")
    parser.add_argument("--prepare", action="store_true", help="live root only: prepare accounts/directories; never start service")
    parser.add_argument("--identity", action="store_true",
                        help="live managed root only: write payload-policy.json and service-identity.json from the accounts")
    parser.add_argument("--cgroup-root", default=CGROUP_ROOT,
                        help="the unit's delegated cgroup, as superbench-start passes it to benchd")
    parser.add_argument("--activation", action="store_true",
                        help="write /etc/superbench/activation.json with every switch false")
    parser.add_argument("--storage", type=Path, metavar="BUDGETS_JSON",
                        help="live managed root with --identity only: write the indexed storage.json from "
                             "these reviewed budgets and initialize its empty ledger once")
    parser.add_argument("--upgrade", action="store_true",
                        help="replace only the five executables (bench-sftp is installed new if absent), "
                             "from the previous reviewed build, "
                             "atomically and with a backup; the unit must be stopped")
    parser.add_argument("--previous", type=Path, metavar="SHA256SUMS",
                        help="with --upgrade: the previous revision's reviewed executable digests")
    parser.add_argument("--backup", type=Path, metavar="DIR",
                        help="with --upgrade: a new directory that receives the replaced executables")
    parser.add_argument("--sums", type=Path, metavar="SHA256SUMS",
                        help="with --upgrade: the new build's reviewed digests, checked against --bin-dir")
    parser.add_argument("--web-capability", action="store_true",
                        help="live managed root only, on its own: write or remove superbench-web's "
                             "CAP_NET_BIND_SERVICE drop-in from the activation file, then reload systemd")
    args = parser.parse_args(argv)
    if args.web_capability:
        actions = ("bin_dir", "prepare", "identity", "activation", "storage", "upgrade", "previous", "backup", "sums")
        others = [flag for flag in actions if getattr(args, flag) not in (None, False)]
        if others or args.root != Path("/") or not args.managed:
            parser.error("--web-capability applies only with --root / --managed and no other action")
        if platform.system() != "Linux" or os.geteuid() != 0:
            parser.error("live installation requires Linux root")
        low = web_low_port(args.root)
        web_capability(args.root, low)
        subprocess.run(["systemctl", "daemon-reload"], check=True)
        print("superbench-web.service %s CAP_NET_BIND_SERVICE; restart it to apply."
              % ("now has" if low else "has no"))
        return
    if args.bin_dir is None:
        parser.error("--bin-dir is required")
    if any(args.upgrade != (value is not None) for value in (args.previous, args.backup, args.sums)):
        parser.error("--upgrade needs --previous, --backup and --sums, and they need --upgrade")
    if not args.root.is_absolute() or str(args.root) != os.path.normpath(str(args.root)) or args.root != args.root.resolve():
        parser.error("installation root must be absolute, normalized and use physical paths")
    if args.prepare and args.root != Path("/"):
        parser.error("--prepare applies only to a live / root")
    if args.identity and (args.root != Path("/") or not args.managed):
        # The documents carry numeric IDs from this host's account database.
        parser.error("--identity applies only to a live / root with --managed")
    if args.storage is not None and not args.identity:
        parser.error("--storage applies only with --identity on a live / root with --managed")
    if args.storage is not None and "SUDO_UID" in os.environ:
        # bench-quota initialize-indexed refuses sudo callers; never launder that.
        parser.error("--storage needs a direct root login, not sudo: bench-quota initialize-indexed "
                     "refuses a caller with SUDO_UID set")
    if args.root == Path("/"):
        if platform.system() != "Linux" or os.geteuid() != 0:
            parser.error("live installation requires Linux root")
        active = subprocess.run(["systemctl", "is-active", "--quiet", "superbench.service"])
        if active.returncode == 0:
            parser.error("stop the existing service before changing installed files")
        if active.returncode not in (3, 4):
            parser.error("cannot establish the existing systemd service state")
        if args.upgrade and not unit_stopped():
            parser.error("--upgrade needs superbench.service inactive or failed, with no main process")
    apply(args)
    print("Installed payload; service has not been started or enabled.")
    if args.managed:
        print("superbench-web.service is installed but not enabled; see docs/pilot-installation.md to turn web on.")


def apply(args, run=subprocess.run, lookup=account_ids, mounted=check_data_mount, live=None):
    """Install what the checked arguments ask for, preparing the host if asked.

    live (default: the root is /) lets --upgrade create the web account, which
    needs the host's account database.
    """
    if live is None:
        live = args.root == Path("/")
    upgrade = None
    if getattr(args, "upgrade", False):
        upgrade = Upgrade(read_previous(args.previous), args.backup)
    entries = payload(args.bin_dir, args.managed)
    if upgrade is not None:
        verify_incoming(entries, read_previous(args.sums))
    if args.activation:
        entries.update(activation_document())
    storage = getattr(args, "storage", None)
    unit = None
    if storage is not None:
        budgets = read_budgets(storage)
        state = storage_state(args.root)
        data = checked_path(args.root, DATA_ROOT[1:])
        mounted(str(data))
        if state == "fresh" and data.is_dir() and os.listdir(data):
            raise ValueError(str(data) + " must be empty for a first install of the indexed ledger")
        mask, masked = masked_unit(args.root)
        if state == "fresh" and os.path.lexists(mask) and not masked:
            raise ValueError(UNIT_INSTALLED)
        # A masked unit is an earlier initialization this run must finish.
        if state == "fresh" or masked:
            unit = entries.pop(UNIT_FILE)
    deferred = False
    if args.identity:
        identity_documents((1, 2), (3, 4), args.cgroup_root)  # refuse a bad cgroup root first
        deferred = preflight_identity(args.root, args.prepare, lookup)
        if not deferred:
            entries.update(installed_identity(args.cgroup_root, lookup))
    if storage is not None:
        # Refuse a different existing storage policy before any effect.
        policy = checked_path(args.root, STORAGE_FILE)
        if os.path.lexists(policy):
            if deferred:
                raise ValueError("storage policy exists without its accounts: " + str(policy))
            expected = storage_document(lookup(DAEMON_ACCOUNT), budgets)[STORAGE_FILE][0]
            if policy.is_symlink() or not policy.is_file() or policy.read_bytes() != expected:
                raise ValueError("existing file differs; refusing replacement: " + str(policy))
    web = args.managed and (args.prepare or upgrade is not None and live)
    if web:
        preflight_web(args.root, lookup)
        preflight_cache(lookup)
        low = web_low_port(args.root)
    # Validate the exact sudo policy before installing any live/staged files.
    if args.managed and platform.system() == "Linux":
        source = Path(__file__).resolve().parent / "superbench.sudoers"
        run(["visudo", "-cf", str(source)], check=True)
    install(args.root, entries, upgrade)
    if args.prepare:
        sysusers = ["/usr/lib/sysusers.d/superbench.conf"]
        if args.managed:
            sysusers.append("/usr/lib/sysusers.d/superbench-payload.conf")
        run(["systemd-sysusers", *sysusers], check=True)
    if web:
        cache_account(run, lookup)
        # After the daemon's account: superbench-web joins its group.
        web_account(args.root, run, lookup)
        web_capability(args.root, low)
    if args.prepare:
        run(["systemd-tmpfiles", "--create", "/usr/lib/tmpfiles.d/superbench.conf"], check=True)
    if args.prepare or web:
        run(["systemctl", "daemon-reload"], check=True)
    if deferred:
        install(args.root, installed_identity(args.cgroup_root, lookup))
    if storage is not None:
        install(args.root, storage_document(lookup(DAEMON_ACCOUNT), budgets))
        if state == "fresh":
            initialize_storage(args.root, run)
        verify_storage(run)
        if unit is not None:
            mask, masked = masked_unit(args.root)
            if masked:
                os.unlink(mask)
            install(args.root, {UNIT_FILE: unit})
        run(["systemctl", "daemon-reload"], check=True)


if __name__ == "__main__":
    main()
