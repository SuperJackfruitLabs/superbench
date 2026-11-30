#!/usr/bin/env python3
"""Privileged drill: read-only watchers through the real installed stack.

Run as direct root inside a disposable systemd container (or VM) where this
revision was installed with deploy/linux/install.py --root / --managed
--prepare --identity --activation --storage, `bench configure-host` ran as the
service account and `bench-quota scan-projects` as root, and superbench.service
has never been started. The drill owns that machine's activation file and
remote-policy.json and restarts its superbench.service several times, so it
refuses to run without --disposable, outside a container or VM, on a machine
that already has workspaces, or where benchd already created its remote key
directory. Never run it on a host whose benches or benchd someone else uses.

It drives a stock OpenSSH client (ssh, sftp, scp, ssh-keygen) against the
installed benchd, so watcher sessions go through the real sudo rule, the fixed
payload policy, bench-payload session mode, a watch scope under the unit's
delegated cgroup and bench-sftp. Everything it makes is named with
--name-prefix (default claude-sbm3-drill-): its workspaces, its origin
repositories beside the state directory, and its client keys under
/var/tmp/<prefix>keys. On exit it stops the unit and removes exactly those
paths. Every lease token stays in this process and the last check searches all
captured output and the unit's journal for them.

The output is written with placeholders, never the real values: <bench-id>,
<address>, <fingerprint>, <grant-id>, <uid>, <data>, <state> and <scope>.

docs/remote-watch-output.txt was recorded in a disposable systemd container
(Ubuntu 26.04, --privileged with its own cgroup namespace and no network but
loopback, so systemd delegates superbench.service a real cgroup v2 subtree) on a
staging host whose own benchd was never touched: the container has its own
accounts, /etc, fixed payload policy, sudo rule, unit, socket and fleet port.
/srv/superbench-data was a fresh XFS image on a loop device mounted with
prjquota; /var/lib/superbench and /var/lib/superbench-quota were bind mounts of
ext4 directories (the ledger needs a filesystem UUID). The drill takes about 17
minutes because it waits for a watcher certificate to expire.

Notes for operators, from what this drill shows:
- archive refuses a Fresh workspace (Fresh trees have no payload-side archive
  route yet), and every watchable workspace is Fresh. The request still fences
  the workspace's watchers first, so an archive request cuts them even though
  the archive itself is refused. A refused archive leaves the grant standing,
  so a new watcher session is admitted afterwards.
- A watcher's detached leftovers die with its session: the session has its own
  PID namespace. A benchd restart ends every watcher session.
"""
import argparse
from datetime import datetime, timezone
import hashlib
import http.client
import json
import os
from pathlib import Path
import pwd
import re
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time

STATE = Path("/var/lib/superbench/state")
DATA = Path("/srv/superbench-data")
ACTIVATION = Path("/etc/superbench/activation.json")
POLICY = Path("/etc/superbench/remote-policy.json")
SOCKET = Path("/run/superbench/benchd.sock")
UNIT = "superbench.service"
PAYLOAD_ACCOUNT = "superbench-payload"
DAEMON_ACCOUNT = "superbench"
PRINCIPAL = "drill@example.invalid"
FRESH = {"fresh_payload": True, "finite_io": True, "receipt_lookup": True,
         "cancellation": True, "registration_observation": True,
         "fresh_reclaim_idle_hours": 0}

SECRETS = []   # every lease token the drill was given
CAPTURED = []  # everything printed or captured, searched for SECRETS at the end
PLACEHOLDERS = {}  # real value -> placeholder, applied to every printed line
UIDS = []      # numeric uids, replaced as whole words
FINGERPRINT = re.compile(r"SHA256:[A-Za-z0-9+/]{43}")


def hide(value, placeholder):
    if value:
        PLACEHOLDERS[str(value)] = placeholder


def scrub(line):
    for value in sorted(PLACEHOLDERS, key=len, reverse=True):
        line = line.replace(value, PLACEHOLDERS[value])
    for uid in UIDS:
        line = re.sub(r"\b%d\b" % uid, "<uid>", line)
    return FINGERPRINT.sub("<fingerprint>", line)


def say(line):
    for secret in SECRETS:
        if secret in line:
            raise AssertionError("refusing to print a lease token")
    CAPTURED.append(line)
    print(scrub(line), flush=True)


def passed(line):
    say("PASS: " + line)


def keep(text):
    if isinstance(text, bytes):
        text = text.decode("utf-8", "replace")
    CAPTURED.append(text)
    return text


def wait_for(check, description, timeout=20.0, interval=0.05):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        time.sleep(interval)
    raise AssertionError("timeout: " + description)


class UnixHTTP(http.client.HTTPConnection):
    def __init__(self, path, timeout=60):
        super().__init__("localhost", timeout=timeout)
        self.unix = str(path)

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.unix)


def find(document, name):
    """Every value of field name anywhere in document."""
    found = []
    def walk(value):
        if isinstance(value, dict):
            for k, v in value.items():
                if k == name:
                    found.append(v)
                walk(v)
        elif isinstance(value, list):
            for v in value:
                walk(v)
    walk(document)
    return found


class Drill:
    def __init__(self, args, keys, origins):
        self.bench, self.prefix, self.keys_dir, self.origins = args.bench, args.name_prefix, keys, origins
        self.host, port = args.fleet_address.rsplit(":", 1)
        self.port = int(port)
        self.fleet = args.fleet_address
        self.payload_uid = pwd.getpwnam(PAYLOAD_ACCOUNT).pw_uid
        self.daemon = pwd.getpwnam(DAEMON_ACCOUNT)
        self.known_hosts = keys / "known_hosts"
        self.keys = 0
        self.leases = 0

    # --- socket ---------------------------------------------------------
    def post(self, path, body, timeout=120, grant=False):
        """grant: the reply carries a lease token; it is not added to the corpus."""
        c = UnixHTTP(SOCKET, timeout)
        try:
            c.request("POST", path, json.dumps(body), {"Content-Type": "application/json"})
            r = c.getresponse()
            raw = r.read().decode() if grant else keep(r.read())
            return r.status, json.loads(raw) if raw else None
        finally:
            c.close()

    def op(self, operation, expected=200, grant=False, **fields):
        status, body = self.post("/v2/operations", {"version": "superbench.v2", "operation": operation, **fields},
                                 grant=grant)
        if expected is not None:
            assert status == expected, (operation, status, body and body.get("error"))
        return status, body

    def remote_status(self, key=None):
        body = {"version": "superbench.remote.v1", "operation": "remote_status"}
        if key:
            body["key"] = key
        status, reply = self.post("/v2/remote/status", body)
        assert status == 200, (status, reply)
        return reply["result"]

    def healthy(self):
        try:
            c = UnixHTTP(SOCKET, 2)
            c.request("GET", "/healthz")
            r = c.getresponse()
            r.read()
            c.close()
            return r.status == 200
        except (OSError, http.client.HTTPException):
            return False

    def cli(self, *words, env=None, expect_ok=True):
        r = subprocess.run([self.bench, "workspace", *words], capture_output=True, text=True,
                           env=env or {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin"})
        keep(r.stdout), keep(r.stderr)
        if expect_ok:
            assert r.returncode == 0, (words[0], r.stderr)
            return json.loads(r.stdout)
        assert r.returncode != 0, (words[0], "unexpectedly succeeded")
        return r.stderr

    # --- service ----------------------------------------------------------
    def activate(self, **switches):
        document = {"version": "superbench.activation.v1", **switches}
        temporary = ACTIVATION.with_name(".activation.json.drill")
        temporary.write_text(json.dumps(document, indent=2) + "\n")
        os.chmod(temporary, 0o644)
        os.replace(temporary, ACTIVATION)

    def systemctl(self, *words, check=True):
        return subprocess.run(["systemctl", *words], check=check, capture_output=True, text=True)

    def restart(self):
        self.systemctl("restart", UNIT)
        wait_for(self.healthy, "benchd socket ready", timeout=60)
        if json.loads(ACTIVATION.read_text()).get("remote_access"):
            # The socket serves before the remote listener is up: wait for it.
            wait_for(lambda: self.post("/v2/remote/status", {"version": "superbench.remote.v1",
                                                             "operation": "remote_status"})[0] == 200,
                     "remote access ready", timeout=30, interval=0.2)

    def main_pid(self):
        return int(self.systemctl("show", "-p", "MainPID", "--value", UNIT).stdout.strip())

    # --- workspaces -------------------------------------------------------
    def create(self, key, repositories):
        _, body = self.op("create", key=key, request_id="create-" + key, initialize=True,
                          checkpoint_repository=repositories[0]["name"], repositories=repositories)
        bench_id = body["result"]["workspace"]["bench_id"]
        hide(bench_id, "<bench-id>")
        return bench_id

    def lease(self, key, holder="drill"):
        self.leases += 1
        _, body = self.op("lease", grant=True, key=key, holder=holder, request_id=f"lease-{key}-{self.leases}")
        token = body["result"]["grant"]["lease_token"]
        SECRETS.append(token)
        return token

    def grant(self, key):
        reply = self.cli("remote-grant", "--socket", str(SOCKET), "add", "--principal", PRINCIPAL, key)
        ids = find(reply, "grant_id")
        assert len(ids) == 1, reply
        hide(ids[0], "<grant-id>")
        return ids[0]

    def remove_grant(self, grant_id):
        return self.cli("remote-grant", "--socket", str(SOCKET), "remove", grant_id)

    # --- client keys and certificates -------------------------------------
    def client_key(self):
        self.keys += 1
        path = self.keys_dir / f"client-{self.keys}"
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", str(path)],
                       check=True, capture_output=True)
        return path

    def watch(self, key, client=None, expect_ok=True):
        client = client or self.client_key()
        cert = Path(str(client) + "-cert.pub")
        words = ["remote-watch", "--socket", str(SOCKET), "--principal", PRINCIPAL,
                 "--public-key", str(client) + ".pub", "--certificate-out", str(cert), key]
        if not expect_ok:
            return self.cli(*words, expect_ok=False)
        c = self.cli(*words)
        c["client"], c["cert"] = client, cert
        self.known_hosts.write_text(f"[{self.host}]:{self.port} {c['host_key']}\n")
        return c

    def credential(self, key, token):
        client = self.client_key()
        cert = Path(str(client) + "-cert.pub")
        env = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "BENCH_LEASE_TOKEN": token}
        c = self.cli("remote-credential", "--socket", str(SOCKET), "--public-key", str(client) + ".pub",
                     "--certificate-out", str(cert), key, env=env)
        c["client"], c["cert"] = client, cert
        self.known_hosts.write_text(f"[{self.host}]:{self.port} {c['host_key']}\n")
        return c

    def options(self, c):
        return ["-F", "/dev/null", "-i", str(c["client"]), "-o", "CertificateFile=" + str(c["cert"]),
                "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "UserKnownHostsFile=" + str(self.known_hosts),
                "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=10"]

    def ssh_command(self, c, user=None):
        return ["ssh", *self.options(c), "-p", str(self.port), "-T", (user or c["user"]) + "@" + self.host]

    def ssh(self, c, command, user=None, timeout=60):
        r = subprocess.run(self.ssh_command(c, user) + [command], capture_output=True, text=True, timeout=timeout,
                           stdin=subprocess.DEVNULL)
        keep(r.stdout), keep(r.stderr)
        return r

    def refused(self, c, user=None):
        r = self.ssh(c, "true", user)
        return r.returncode == 255 and "Permission denied" in r.stderr

    def accepted(self, c, user=None):
        r = self.ssh(c, "echo accepted", user)
        return r.returncode == 0 and r.stdout == "accepted\n"

    def background(self, c, command):
        log = tempfile.TemporaryFile(dir=self.keys_dir)
        proc = subprocess.Popen(self.ssh_command(c) + [command], stdin=subprocess.DEVNULL,
                                stdout=log, stderr=subprocess.STDOUT)
        proc.log = log
        return proc

    def output(self, proc):
        proc.log.seek(0)
        return keep(proc.log.read())

    def open_watchers(self, key):
        return [s for s in self.remote_status(key)["sessions"] if s["access"] == "read" and not s["end_reason"]]

    def watcher_scope(self, c, key):
        """A live watcher `sleep` session and its watch scope's cgroup directory."""
        proc = self.background(c, "cat /proc/self/cgroup; echo READY; exec sleep 60")
        text = wait_for(lambda: "READY" in self.output(proc) and self.output(proc), "watcher session ready")
        line = [l for l in text.splitlines() if l.startswith("0::")][0]
        scope = Path("/sys/fs/cgroup" + line[3:])
        hide(scope.name, "<scope>")
        assert scope.is_dir(), scope
        wait_for(lambda: self.open_watchers(key), "watcher session audited open")
        return proc, scope

    def cut(self, c, key, action, description):
        """A live watcher `sleep 60` ends within 2 s of action, and its scope goes."""
        proc, scope = self.watcher_scope(c, key)
        # The action runs beside the clock: a reclaim's own work (seconds) goes
        # on after its fence has cut the watcher.
        outcome = {}
        worker = threading.Thread(target=lambda: outcome.setdefault("value", action()))
        started = time.monotonic()
        worker.start()
        code = proc.wait(timeout=10)
        elapsed = time.monotonic() - started
        worker.join(timeout=120)
        assert not worker.is_alive() and "value" in outcome, (description, "action did not finish")
        outcome = outcome["value"]
        self.output(proc)
        assert code != 0, code
        assert elapsed < 2.0, elapsed
        wait_for(lambda: not scope.exists(), "watch scope removed", timeout=5)
        wait_for(lambda: not self.open_watchers(key), "watcher session audited closed", timeout=5)
        reason = [s for s in self.remote_status(key)["sessions"] if s["access"] == "read"][0]["end_reason"]
        return elapsed, code, reason, outcome


def cmdline(pid):
    try:
        return Path(f"/proc/{pid}/cmdline").read_bytes().rstrip(b"\0").decode().split("\0")
    except (FileNotFoundError, ProcessLookupError):
        return None


def processes(argv):
    found = []
    for entry in Path("/proc").iterdir():
        if entry.name.isdigit() and cmdline(entry.name) == argv:
            found.append(int(entry.name))
    return found


def digest(root):
    """Every path under root with its type, mode, owner, size and content."""
    h = hashlib.sha256()
    count = 0
    for directory, dirs, files in os.walk(root):
        dirs.sort()
        for name in sorted(dirs + files):
            path = os.path.join(directory, name)
            st = os.lstat(path)
            h.update(f"{os.path.relpath(path, root)}\0{st.st_mode}\0{st.st_uid}\0{st.st_gid}\0{st.st_size}\0".encode())
            if stat.S_ISREG(st.st_mode):
                with open(path, "rb") as f:
                    h.update(hashlib.sha256(f.read()).digest())
            elif stat.S_ISLNK(st.st_mode):
                h.update(os.readlink(path).encode())
            count += 1
    return h.hexdigest(), count


def git(directory, *words):
    subprocess.run(["git", "-C", str(directory), "-c", "user.name=Drill", "-c", "user.email=drill@example.invalid",
                    *words], check=True, capture_output=True)


def repositories(base):
    found = []
    for name in ("api", "web"):
        repo, seed = base / (name + ".git"), base / ("seed-" + name)
        git(base, "init", "-q", "--bare", "-b", "main", str(repo))
        git(base, "init", "-q", "-b", "main", str(seed))
        (seed / "source.txt").write_text(name + " base\n")
        git(seed, "add", ".")
        git(seed, "commit", "-q", "-m", "base")
        git(seed, "push", "-q", str(repo), "main")
        shutil.rmtree(seed)
        found.append({"name": name, "repository": str(repo)})
    subprocess.run(["chown", "-R", DAEMON_ACCOUNT + ":" + DAEMON_ACCOUNT, str(base)], check=True)
    return found


def certificate_window(cert):
    text = keep(subprocess.run(["ssh-keygen", "-L", "-f", str(cert)], capture_output=True, text=True,
                               check=True).stdout)
    m = re.search(r"Valid: from (\S+) to (\S+)", text)
    start, end = (datetime.fromisoformat(v) for v in m.groups())
    return (end - start).total_seconds(), text


def stamp(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()


def run(d, args):
    say("# Recorded in a disposable systemd container with its own install of this revision")
    say("# (own accounts, /etc, fixed payload policy, sudo rule, unit, socket and loopback fleet port);")
    say("# the staging host's own benchd was not touched. Values are placeholders.")
    say("drill: " + subprocess.run(["ssh", "-V"], capture_output=True, text=True).stderr.strip())
    version = subprocess.run([args.benchd, "version"], capture_output=True, text=True, check=True).stdout.strip()
    say(f"drill: {version}; fleet address {d.fleet}; payload uid {d.payload_uid}; daemon uid {d.daemon.pw_uid}")

    # 1. The drill's own instance: Fresh, remote access and watchers on, its own ceiling file.
    POLICY.write_text(json.dumps({"version": "superbench.remote-policy.v1", "coordinators": [
        {"name": "drill-suite", "uid": 65534, "ceiling": ["board=*"], "max_grant_hours": 1}]}) + "\n")
    os.chmod(POLICY, 0o644)
    d.activate()
    d.restart()  # the first start, every switch off, migrates the fresh state
    on = dict(FRESH, remote_access=True, remote_fleet_address=d.fleet, remote_watchers=True)
    d.activate(**on)
    d.restart()
    host = d.remote_status()
    assert host["features"] == ["labels", "watchers"] and host["address"] == d.fleet, host
    passed(f"the drill's own benchd serves remote access on {d.fleet} with features {host['features']}")

    keys = {n: d.prefix + n for n in ("watch", "other", "archive", "reclaim")}
    repos = repositories(d.origins)
    ids = {n: d.create(k, repos) for n, k in keys.items()}
    watch, other = keys["watch"], keys["other"]
    say(f"drill: workspaces {', '.join(sorted(keys.values()))} (Fresh, each with members api and web)")

    # 2. A grant plus remote-watch issues a certificate whose window is at most 16 minutes.
    grant_id = d.grant(watch)
    early = d.watch(watch)  # kept unused until it expires at the end
    window, inspected = certificate_window(early["cert"])
    assert window <= 16 * 60, window
    assert early["grant_id"] == grant_id and early["user"] == "b-" + ids["watch"] and early["principal"] == PRINCIPAL
    assert "b-" + ids["watch"] in inspected
    passed(f"grant {grant_id} plus remote-watch: certificate for {early['user']} with a {window / 60:.0f}-minute "
           f"window (15 minutes plus the 1-minute backdate), valid before {early['valid_before']}, naming grant {grant_id}")
    c = d.watch(watch)

    # 3. id -u is the payload uid; the session sees only this bench.
    r = d.ssh(c, "id -u")
    assert r.returncode == 0 and r.stdout.strip() == str(d.payload_uid), (r.returncode, r.stdout, r.stderr)
    passed(f"ssh {c['user']}@{d.fleet} id -u prints the payload uid {d.payload_uid}")
    r = d.ssh(c, f"ls {DATA}/benches")
    host_benches = sorted(p.name for p in (DATA / "benches").iterdir())
    assert r.returncode == 0 and r.stdout.split() == [watch] and host_benches == sorted(keys.values()), (r.stdout, r.stderr)
    passed(f"ls {DATA}/benches in the watcher session shows only {watch}; the host has {len(host_benches)} benches")

    # 4. Reads work and leave no lock; every write fails and the tree is unchanged.
    root = DATA / "benches" / watch
    before = digest(root)
    r = d.ssh(c, 'git -C api log -1 --oneline; echo "LOG_EXIT=$?"; git -C api status --porcelain; '
                 'echo "STATUS_EXIT=$?"; echo "LOCKS=$GIT_OPTIONAL_LOCKS"')
    assert r.returncode == 0 and "LOG_EXIT=0" in r.stdout and "STATUS_EXIT=0" in r.stdout and "LOCKS=0" in r.stdout, r.stdout + r.stderr
    locks = [os.path.join(p, f) for p, _, fs in os.walk(root) for f in fs if f == "index.lock"]
    assert locks == [], locks
    passed("watcher `git log -1` and `git status` work (GIT_OPTIONAL_LOCKS=0) and leave no index.lock")
    script = "\n".join([
        'w() { "$@" </dev/null 2>&1 | sed "s/^/WRITE $1 /"; echo "WRITE_EXIT $1 ${PIPESTATUS[0]}"; }',
        "w touch x", "w rm api/source.txt", "w mv api/source.txt api/moved.txt",
        "w git -C api -c user.name=w -c user.email=w@example.invalid commit --allow-empty -q -m watcher"])
    r = d.ssh(c, script)
    for command in ("touch", "rm", "mv", "git"):
        lines = [l for l in r.stdout.splitlines() if l.startswith("WRITE " + command + " ")]
        assert any("Read-only file system" in l for l in lines) and f"WRITE_EXIT {command} 0" not in r.stdout, r.stdout
    upload = d.keys_dir / "upload.txt"
    upload.write_text("from the watcher\n")
    sftp_out = []
    for batch in (f"put {upload} uploaded.txt", "mkdir newdir", "rename api/source.txt api/renamed.txt"):
        s = subprocess.run(["sftp", "-b", "-", *d.options(c), "-P", str(d.port), c["user"] + "@" + d.host],
                           input=batch + "\n", capture_output=True, text=True, timeout=60)
        keep(s.stdout), keep(s.stderr)
        assert s.returncode != 0, (batch, s.stdout, s.stderr)
        sftp_out.append(s.returncode)
    s = subprocess.run(["scp", *d.options(c), "-P", str(d.port), str(upload), c["user"] + "@" + d.host + ":api/scp.txt"],
                       capture_output=True, text=True, timeout=60)
    keep(s.stdout), keep(s.stderr)
    assert s.returncode != 0, (s.stdout, s.stderr)
    after = digest(root)
    assert after == before, (before, after)
    passed(f"touch, rm, mv and git commit fail with \"Read-only file system\"; sftp put, mkdir and rename fail "
           f"(exits {sftp_out}); scp to the bench fails (exit {s.returncode}); the tree digest over "
           f"{before[1]} paths is unchanged")

    # 5. A writer on the same bench writes a file; the watcher's cat sees it.
    token = d.lease(watch)
    w = d.credential(watch, token)
    r = d.ssh(w, "echo written-by-the-writer > api/claude-sbm3-drill-note.txt")
    assert r.returncode == 0, r.stderr
    r = d.ssh(c, "cat api/claude-sbm3-drill-note.txt")
    assert r.returncode == 0 and r.stdout == "written-by-the-writer\n", (r.stdout, r.stderr)
    assert d.ssh(w, "rm api/claude-sbm3-drill-note.txt").returncode == 0
    passed("a writer on the same bench wrote api/claude-sbm3-drill-note.txt and the watcher's cat printed it")

    # 6. release, stop and stop_admin leave a watcher's `sleep 20` running.
    audit = []
    def survives(action, description):
        proc = d.background(c, "sleep 20; echo SLEPT")
        session = wait_for(lambda: d.open_watchers(watch), "watcher session open")[0]
        time.sleep(0.5)
        action()
        time.sleep(2)
        assert proc.poll() is None, (description, d.output(proc))
        assert proc.wait(timeout=30) == 0 and "SLEPT" in d.output(proc), description
        row = [s for s in d.remote_status(watch)["sessions"] if s["id"] == session["id"]][0]
        audit.append(f"{description}: {row['end_reason']!r}")
        return description
    # Each lease has a writer certificate, so each action fences a real remote scope.
    done = [survives(lambda: d.op("release", key=watch, lease_token=token), "release")]
    token = d.lease(watch)
    d.credential(watch, token)
    done.append(survives(lambda: d.op("stop", key=watch, lease_token=token), "stop"))
    d.op("release", key=watch, lease_token=token)
    token = d.lease(watch)
    d.credential(watch, token)
    done.append(survives(lambda: d.op("stop_admin", grant=True, key=watch), "stop_admin"))
    status, body = d.op("release", expected=None, key=watch, lease_token=token)
    if status != 200:
        raise AssertionError(("release after stop_admin", status, body and body.get("error")))
    passed(f"{', '.join(done)} each left a watcher's `sleep 20` running to its end (ssh exit 0, SLEPT printed)")
    say("drill: those watcher sessions' audit end_reason: " + "; ".join(audit))

    # 7. remote-grant remove cuts a running `sleep 60` within 2 s and removes its watch scope.
    elapsed, code, reason, _ = d.cut(c, watch, lambda: d.remove_grant(grant_id), "grant remove")
    assert d.refused(c), "certificate admitted after its grant was removed"
    refusal = d.watch(watch, expect_ok=False)
    passed(f"remote-grant remove {grant_id} cut a live watcher `sleep 60` in {elapsed:.2f}s (ssh exit {code}), "
           f"its watch scope <scope> is gone, audit end_reason {reason!r}; the certificate is refused and "
           f"remote-watch is refused: {refusal.strip().splitlines()[-1]}")
    grant_id = d.grant(watch)

    # 8. archive cuts a watcher; reclaim cuts a watcher.
    d.grant(keys["archive"])
    a = d.watch(keys["archive"])
    archived = {}
    def archive():
        archived["status"], body = d.op("archive", expected=None, key=keys["archive"])
        archived["error"] = (body or {}).get("error") or {}
    elapsed, code, reason, _ = d.cut(a, keys["archive"], archive, "archive")
    after_archive = "refused" if d.refused(a) else "admitted"
    phase = [b for b in d.op("status")[1]["result"]["benches"] if b["key"] == keys["archive"]][0]["phase"]
    # Only the fence is proven here: archive refuses every Fresh workspace (no
    # payload-side archive route yet), and only Fresh workspaces are watchable.
    assert archived["status"] != 200 or after_archive == "refused", (archived, after_archive)
    passed(f"an archive request's fence cut a live watcher `sleep 60` in {elapsed:.2f}s (ssh exit {code}) and "
           f"removed its watch scope (audit end_reason {reason!r}); the archive itself FAILED: it answered "
           f"{archived['status']} {archived['error'].get('code', '')!r} and the workspace stays {phase!r}, "
           f"because archive refuses a Fresh workspace; so only the fence is proven, not that an archived "
           f"workspace refuses watchers: a new session with the same certificate is {after_archive}")
    d.grant(keys["reclaim"])
    rc = d.watch(keys["reclaim"])
    reclaimed = {}
    def reclaim():
        reclaimed["status"], _ = d.op("reclaim", key=keys["reclaim"])
    elapsed, code, reason, _ = d.cut(rc, keys["reclaim"], reclaim, "reclaim")
    phase = [b for b in d.op("status")[1]["result"]["benches"] if b["key"] == keys["reclaim"]][0]["phase"]
    assert phase == "reclaimed" and d.refused(rc), phase
    passed(f"reclaim answered {reclaimed['status']} (phase {phase}) and cut a live watcher `sleep 60` in "
           f"{elapsed:.2f}s (ssh exit {code}), removed its watch scope, audit end_reason {reason!r}; "
           "the certificate is refused afterwards")

    # 9. A certificate for another bench is refused.
    c = d.watch(watch)
    assert d.accepted(c)
    assert d.refused(c, user="b-" + ids["other"]), "watch certificate admitted to another bench"
    passed(f"a watcher certificate for {watch} presented as b-{ids['other']} ({other}) is refused; "
           "the same certificate is accepted for its own bench")

    # 10. A watcher's `nohup sleep 600 &` is gone after the drill restarts its own unit.
    proc = d.background(c, "nohup sleep 600 >/dev/null 2>&1 & echo LEFT; exec sleep 300")
    wait_for(lambda: "LEFT" in d.output(proc), "leftover started")
    leftover = wait_for(lambda: [p for p in processes(["sleep", "600"]) if os.stat(f"/proc/{p}").st_uid == d.payload_uid],
                        "leftover visible")
    old_pid = d.main_pid()
    d.restart()
    assert d.main_pid() != old_pid
    proc.wait(timeout=10)
    wait_for(lambda: not any(os.path.exists(f"/proc/{p}") and cmdline(p) == ["sleep", "600"] for p in leftover),
             "leftover gone", timeout=10)
    # A watcher certificate names its grant, not a scope, so it is admitted again
    # after the restart while its grant stands.
    again = "admitted" if d.accepted(c) else "refused"
    passed(f"a watcher's `nohup sleep 600 &` ({len(leftover)} process) is gone after `systemctl restart {UNIT}` "
           f"of the drill's own unit, which also ended the session (ssh exit {proc.returncode}); "
           f"a new session with the same certificate is {again}")

    # 11. An expired certificate is refused.
    expiry = stamp(early["valid_before"])
    say(f"drill: waiting for the first watcher certificate to expire at {early['valid_before']} "
        f"({max(0, expiry - time.time()):.0f}s)")
    while time.time() < expiry + 2:
        time.sleep(5)
    assert d.refused(early), "expired watcher certificate admitted"
    assert d.accepted(c)
    passed("the expired watcher certificate is refused; a current one under the same grant is accepted")

    # 12. With remote_watchers off after a restart, a watcher certificate is refused.
    d.activate(**dict(FRESH, remote_access=True, remote_fleet_address=d.fleet))
    d.restart()
    host = d.remote_status()
    assert "watchers" not in host["features"], host
    assert d.refused(c), "watcher certificate admitted with remote_watchers off"
    off = d.watch(watch, expect_ok=False)
    passed(f"after a restart with remote_watchers off (features {host['features']}) a watcher certificate issued "
           f"before it is refused, and remote-watch answers: {off.strip().splitlines()[-1]}")

    # 13. No lease token anywhere.
    journal = keep(subprocess.run(["journalctl", "-u", UNIT, "--no-pager", "-o", "cat"],
                                  capture_output=True, text=True, check=True).stdout)
    corpus = "\n".join(CAPTURED)
    leaked = sum(secret in corpus for secret in SECRETS)
    in_journal = sum(secret in journal for secret in SECRETS)
    assert leaked == 0 and in_journal == 0, (leaked, in_journal)
    passed(f"none of the {len(SECRETS)} lease tokens appears in {len(CAPTURED)} captured outputs or the unit's "
           f"journal ({len(journal.splitlines())} lines)")
    say("DONE: watcher drill passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--bench", required=True, help="the installed bench CLI")
    parser.add_argument("--benchd", required=True, help="the installed benchd (its version is recorded)")
    parser.add_argument("--fleet-address", default="127.0.0.1:2222",
                        help="remote_fleet_address for the drill; loopback keeps it off every network")
    parser.add_argument("--name-prefix", default="claude-sbm3-drill-", help="prefix of every name the drill creates")
    parser.add_argument("--disposable", action="store_true",
                        help="confirm this machine is disposable: the drill rewrites its activation file")
    args = parser.parse_args()
    if not args.disposable:
        parser.error("--disposable is required: the drill rewrites /etc/superbench/activation.json")
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,30}-", args.name_prefix):
        parser.error("--name-prefix is lowercase letters, digits and dashes, ending in a dash")
    if os.geteuid() != 0 or os.getuid() != 0 or "SUDO_UID" in os.environ:
        raise SystemExit("requires direct root on the disposable machine")
    virt = subprocess.run(["systemd-detect-virt"], capture_output=True, text=True).stdout.strip()
    if virt in ("", "none"):
        raise SystemExit("refusing: run inside a disposable container or VM, never on a shared host")
    for tool in ("ssh", "sftp", "scp", "ssh-keygen", "systemctl", "journalctl", "git"):
        if shutil.which(tool) is None:
            raise SystemExit("requires " + tool)
    if (STATE / "remote").exists():
        raise SystemExit("refusing: benchd already created " + str(STATE / "remote") + "; use a fresh install")
    if (DATA / "benches").exists() and any((DATA / "benches").iterdir()):
        raise SystemExit("refusing: this machine already has benches")

    keys = Path("/var/tmp/" + args.name_prefix + "keys")
    # The unit writes only its own paths (ProtectSystem=strict) and create pushes to the
    # checkpoint repository, so the origins live beside the state directory.
    origins = STATE.parent / (args.name_prefix + "origin")
    created = []
    try:
        for path in (keys, origins):
            path.mkdir(mode=0o700)
            created.append(path)
        d = Drill(args, keys, origins)
        UIDS.extend([d.payload_uid, d.daemon.pw_uid])
        hide(args.fleet_address, "<address>")
        hide(str(DATA), "<data>")
        hide(str(STATE), "<state>")
        run(d, args)
    finally:
        subprocess.run(["systemctl", "stop", UNIT], capture_output=True)
        for path in reversed(created):
            shutil.rmtree(path)
        print(f"drill: stopped {UNIT}; removed {len(created)} paths it created", file=sys.stderr)


if __name__ == "__main__":
    main()
