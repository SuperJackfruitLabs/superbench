#!/usr/bin/env python3
"""Privileged drill: the operator key list and the SSH door's credential user.

Run as direct root inside a disposable systemd container (or VM) where this
revision was installed with deploy/linux/install.py --root / --managed
--prepare --identity --activation --storage, `bench configure-host` ran as the
service account and `bench-quota scan-projects` as root, and superbench.service
has never been started. The drill owns that machine's activation file and
remote-policy.json and restarts its superbench.service, so it refuses to run
without --disposable, outside a container or VM, on a machine that already has
workspaces, where benchd already created its remote key directory, or where
superbench.service is already active. Never run it on a host whose benches or
benchd someone else uses. A rerun needs a fresh container: the drill removes its
own paths on exit, but its workspaces, key-list entry, activation and policy go
with the disposable machine.

It drives a stock OpenSSH client against the installed benchd: the door's
`credential` user answers through the real door code and the real key-writer
admission, and the sessions it certifies go through the installed sudo rule,
fixed payload policy, bench-payload and watch scopes. Everything it makes is
named with --name-prefix (default sbkeys-): its workspaces, the key-list entry,
its origin repositories beside the state directory, and its client keys under
/var/tmp/<prefix>keys. On exit it stops the unit and removes exactly those
paths. Every lease token stays in this process and the last check searches all
captured output and the unit's journal for them.

The output is written with placeholders, never the real values: <bench-id>,
<address>, <fingerprint>, <grant-id>, <uid>, <data>, <state> and <scope>.

docs/remote-keys-output.txt was recorded in a disposable systemd container
(Ubuntu 26.04, --privileged with its own cgroup namespace and no network but
loopback) on a staging host whose own benchd was never touched: the container
has its own accounts, /etc, fixed payload policy, sudo rule, unit, socket and
fleet port. /srv/superbench-data was a fresh XFS image on a loop device mounted
with prjquota; /var/lib/superbench and /var/lib/superbench-quota were bind
mounts of ext4 directories.
"""
import argparse
from datetime import datetime
import http.client
import json
import os
from pathlib import Path
import pwd
import re
import shutil
import socket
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
PRINCIPAL = "drill-key"   # a valid lease holder name, so the key may hold write grants
OPERATOR_HOLDER = "drill"
OTHER_HOLDER = "someone-else"
FRESH = {"fresh_payload": True, "finite_io": True, "receipt_lookup": True,
         "cancellation": True, "registration_observation": True,
         "fresh_reclaim_idle_hours": 0}
CUT = 2.0  # seconds: every cut must land within this bound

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

    def run_bench(self, *words, env=None):
        r = subprocess.run([self.bench, "workspace", *words], capture_output=True, text=True,
                           env=env or {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "HOME": "/root"})
        keep(r.stdout), keep(r.stderr)
        return r

    def cli(self, *words, env=None, expect_ok=True):
        r = self.run_bench(*words, env=env)
        if expect_ok:
            assert r.returncode == 0, (words[0], r.stderr)
            return json.loads(r.stdout)
        assert r.returncode != 0, (words[0], "unexpectedly succeeded")
        return r.stderr

    def policy(self, verb, expect_ok=True):
        return self.cli("remote-policy", "--socket", str(SOCKET), verb, expect_ok=expect_ok)

    # --- service ----------------------------------------------------------
    def activate(self, **switches):
        document = {"version": "superbench.activation.v1", **switches}
        temporary = ACTIVATION.with_name(".activation.json.drill")
        temporary.write_text(json.dumps(document, indent=2) + "\n")
        os.chmod(temporary, 0o644)
        os.replace(temporary, ACTIVATION)

    def write_policy(self, keys, mode=0o644):
        document = {"version": "superbench.remote-policy.v1", "coordinators": [], "keys": keys}
        temporary = POLICY.with_name(".remote-policy.json.drill")
        temporary.write_text(json.dumps(document, indent=2) + "\n")
        os.chmod(temporary, mode)
        os.replace(temporary, POLICY)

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

    # --- workspaces -------------------------------------------------------
    def create(self, key, repositories):
        _, body = self.op("create", key=key, request_id="create-" + key, initialize=True,
                          checkpoint_repository=repositories[0]["name"], repositories=repositories)
        bench_id = body["result"]["workspace"]["bench_id"]
        hide(bench_id, "<bench-id>")
        return bench_id

    def lease(self, key, holder):
        self.leases += 1
        _, body = self.op("lease", grant=True, key=key, holder=holder, request_id=f"lease-{key}-{self.leases}")
        token = body["result"]["grant"]["lease_token"]
        SECRETS.append(token)
        return token

    def release(self, key, token):
        return self.op("release", key=key, lease_token=token)

    # --- client keys and certificates -------------------------------------
    def client_key(self):
        self.keys += 1
        path = self.keys_dir / f"client-{self.keys}"
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", str(path)],
                       check=True, capture_output=True)
        return path

    def pin_host_key(self):
        """ssh-keyscan's ed25519 host key, accepted only if its fingerprint is the one status names."""
        want = self.remote_status()["host_key_fingerprint"]
        scan = subprocess.run(["ssh-keyscan", "-T", "10", "-t", "ed25519", "-p", str(self.port), self.host],
                              capture_output=True, text=True, timeout=30)
        lines = [l for l in scan.stdout.splitlines() if l and not l.startswith("#")]
        assert len(lines) == 1, scan.stdout + scan.stderr
        self.known_hosts.write_text(lines[0] + "\n")
        got = subprocess.run(["ssh-keygen", "-l", "-f", str(self.known_hosts)], capture_output=True, text=True,
                             check=True).stdout.split()[1]
        assert got == want, (got, want)
        return want

    def options(self, identity, cert=None):
        found = ["-F", "/dev/null", "-i", str(identity), "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
                 "-o", "UserKnownHostsFile=" + str(self.known_hosts), "-o", "StrictHostKeyChecking=yes",
                 "-o", "ConnectTimeout=10"]
        if cert:
            found += ["-o", "CertificateFile=" + str(cert)]
        return found

    def door(self, identity, *words, flags=(), timeout=60):
        """One plain-key connection to the credential user."""
        r = subprocess.run(["ssh", *self.options(identity), *flags, "-p", str(self.port), "credential@" + self.host,
                            *words], capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
        keep(r.stdout), keep(r.stderr)
        return r

    def door_reply(self, identity, mode, key):
        r = self.door(identity, mode, key)
        reply = json.loads(r.stdout) if r.stdout.strip() else None
        return r, reply

    def session(self, reply, client):
        """A door reply's certificate, written beside a copy of the client key's path."""
        cert = Path(str(client) + "-" + reply["result"]["mode"] + "-cert.pub")
        cert.write_text(reply["result"]["certificate"] + "\n")
        return {"client": client, "cert": cert, **reply["result"]}

    def ssh_command(self, c, user=None, extra=()):
        return ["ssh", *self.options(c["client"], c["cert"]), *extra, "-p", str(self.port), "-T",
                (user or c["user"]) + "@" + self.host]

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

    def background(self, argv):
        log = tempfile.TemporaryFile(dir=self.keys_dir)
        proc = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
        proc.log = log
        return proc

    def output(self, proc):
        proc.log.seek(0)
        return keep(proc.log.read())

    def sessions(self, key, access):
        return [s for s in self.remote_status(key)["sessions"] if s["access"] == access and not s["end_reason"]]

    def live(self, c, key, access, seconds=60, ready="READY"):
        """A live `sleep` session for c, audited open, and its audit row's id."""
        before = {s["id"] for s in self.sessions(key, access)}
        proc = self.background(self.ssh_command(c) + [f"cat /proc/self/cgroup; echo {ready}; exec sleep {seconds}"])
        text = wait_for(lambda: ready in self.output(proc) and self.output(proc), access + " session ready")
        opened = wait_for(lambda: [s["id"] for s in self.sessions(key, access) if s["id"] not in before],
                          access + " session audited open")
        proc.session = opened[0]
        return proc, text

    def end_reason(self, key, proc):
        return [s for s in self.remote_status(key)["sessions"] if s["id"] == proc.session][0]["end_reason"]

    def watcher(self, c, key):
        """A live watcher `sleep 60` and its watch scope's cgroup directory."""
        proc, text = self.live(c, key, "read")
        line = [l for l in text.splitlines() if l.startswith("0::")][0]
        scope = Path("/sys/fs/cgroup" + line[3:])
        hide(scope.name, "<scope>")
        assert scope.is_dir(), scope
        return proc, scope

    def idle(self, c):
        """An `ssh -N` connection with c, waiting until it has authenticated."""
        marker = "AUTHENTICATED"
        proc = self.background(self.ssh_command(c, extra=("-N", "-o", "PermitLocalCommand=yes",
                                                          "-o", "LocalCommand=echo " + marker)))
        wait_for(lambda: marker in self.output(proc), "ssh -N authenticated")
        return proc

    def timed(self, action, procs):
        """Run action beside the clock; the seconds until each proc ended, and its exit code."""
        outcome = {}
        worker = threading.Thread(target=lambda: outcome.setdefault("value", action()))
        started = time.monotonic()
        worker.start()
        ended = {}
        while len(ended) < len(procs) and time.monotonic() - started < 15:
            for name, proc in procs.items():
                if name not in ended and proc.poll() is not None:
                    ended[name] = (time.monotonic() - started, proc.returncode)
            time.sleep(0.01)
        worker.join(timeout=120)
        assert not worker.is_alive() and "value" in outcome, "action did not finish"
        for name, proc in procs.items():
            self.output(proc)
            assert name in ended, (name, "still running 15 s after the action")
        return ended, outcome["value"]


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


def denied(r):
    return r.returncode == 255 and "Permission denied" in r.stderr and not r.stdout


def run(d, args):
    say("# Recorded in a disposable systemd container with its own install of this revision")
    say("# (own accounts, /etc, fixed payload policy, sudo rule, unit, socket and loopback fleet port);")
    say("# the staging host's own benchd was not touched. Values are placeholders.")
    say("drill: " + subprocess.run(["ssh", "-V"], capture_output=True, text=True).stderr.strip())
    version = subprocess.run([args.benchd, "version"], capture_output=True, text=True, check=True).stdout.strip()
    say(f"drill: {version}; fleet address {d.fleet}; payload uid {d.payload_uid}; daemon uid {d.daemon.pw_uid}")

    # 1. The drill's own instance: Fresh, remote access and watchers on, keys off.
    d.write_policy([])
    d.activate()
    d.restart()  # the first start, every switch off, migrates the fresh state
    watchers = dict(FRESH, remote_access=True, remote_fleet_address=d.fleet, remote_watchers=True)
    d.activate(**watchers)
    d.restart()
    names = {n: d.prefix + n for n in ("keys", "other")}
    repos = repositories(d.origins)
    ids = {n: d.create(k, repos) for n, k in names.items()}
    work, other = names["keys"], names["other"]
    say(f"drill: workspaces {', '.join(sorted(names.values()))} (Fresh, each with members api and web)")

    listed, unlisted = d.client_key(), d.client_key()
    entry = {"name": d.prefix + "dev", "principal": PRINCIPAL,
             "public_key": Path(str(listed) + ".pub").read_text().strip(),
             "grants": [{"mode": "read", "scope": "bench:" + ids["keys"]},
                        {"mode": "write", "scope": "bench:" + ids["keys"]}]}
    d.write_policy([entry])
    d.restart()  # remote_keys is off: the key list is parsed and never consulted
    host = d.remote_status()
    assert host["features"] == ["labels", "watchers"], host
    d.pin_host_key()
    off = d.door(listed, "read", work)
    assert denied(off), (off.returncode, off.stdout, off.stderr)
    passed(f"with remote_keys off (features {host['features']}) the listed key {entry['name']} is refused as "
           f"credential@{d.fleet}: ssh exit {off.returncode}, \"Permission denied\", no reply")

    d.activate(**dict(watchers, remote_keys=True))
    d.restart()
    host = d.remote_status()
    assert host["features"] == ["keys", "labels", "watchers"] and host["address"] == d.fleet, host
    shown = d.policy("show")
    assert [k["name"] for k in shown["keys"]] == [entry["name"]] and shown["keys_enabled"], shown
    for g in find(shown, "grant_id"):
        hide(g, "<grant-id>")
    r = d.door(unlisted, "read", work)
    assert denied(r), (r.returncode, r.stdout, r.stderr)
    passed(f"with remote_keys on (features {host['features']}) an unlisted key is refused as credential@{d.fleet}: "
           f"ssh exit {r.returncode}, \"Permission denied\", no reply; policy show lists {entry['name']} "
           f"({shown['keys'][0]['principal']}, <fingerprint>) with {len(shown['keys'][0]['grants'])} grants")

    # 2. A socket-issued writer on the other bench, up for the whole drill.
    other_token = d.lease(other, OPERATOR_HOLDER)
    socket_client = d.client_key()
    socket_cert = Path(str(socket_client) + "-cert.pub")
    sw = d.cli("remote-credential", "--socket", str(SOCKET), "--public-key", str(socket_client) + ".pub",
               "--certificate-out", str(socket_cert), other,
               env={"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "BENCH_LEASE_TOKEN": other_token})
    sw.update(client=socket_client, cert=socket_cert)
    steady, _ = d.live(sw, other, "write", seconds=1800)
    steady_checks = []
    def still_up(at):
        assert steady.poll() is None, (at, d.output(steady))
        assert d.sessions(other, "write"), at
        steady_checks.append(at)
    passed(f"a socket-issued writer on {other} (lease held by {OPERATOR_HOLDER!r}) has a live `sleep 1800`")

    # 3. read: a watcher certificate of at most 16 minutes; reads work, writes fail.
    r, reply = d.door_reply(listed, "read", work)
    assert r.returncode == 0 and reply["ok"] and reply["result"]["mode"] == "read", (r.returncode, r.stdout, r.stderr)
    w = d.session(reply, listed)
    window, inspected = certificate_window(w["cert"])
    assert window <= 16 * 60, window
    assert w["user"] == "b-" + ids["keys"] and w["principal"] == PRINCIPAL and w["grant_id"] in PLACEHOLDERS, w
    assert w["grant_expires_at"] == "" and w["user"] in inspected
    r = d.ssh(w, 'git -C api log -1 --oneline; echo "LOG_EXIT=$?"; touch x 2>&1; echo "TOUCH_EXIT=$?"')
    assert r.returncode == 0 and "LOG_EXIT=0" in r.stdout and "Read-only file system" in r.stdout \
        and "TOUCH_EXIT=0" not in r.stdout, r.stdout + r.stderr
    passed(f"`ssh credential@{d.fleet} read {work}` with the listed key: a watcher certificate for {w['user']} "
           f"with a {window / 60:.0f}-minute window, grant {w['grant_id']}, principal {w['principal']}; "
           "`git log -1` works and `touch x` fails \"Read-only file system\"")
    still_up("after the read")

    # 4. write: not_holder while another holder has the lease; then a writer certificate.
    token = d.lease(work, OTHER_HOLDER)
    refusal = d.cli("remote-credential", "--remote", d.fleet, "--identity", str(listed), "--known-hosts",
                    str(d.known_hosts), "--mode", "write", work, expect_ok=False)
    _, raw = d.door_reply(listed, "write", work)
    assert "not_holder" in refusal and raw and not raw["ok"] and raw["error"]["code"] == "not_holder", (refusal, raw)
    d.release(work, token)
    token = d.lease(work, PRINCIPAL)
    out = d.keys_dir / "writer-cert.pub"
    reply = d.cli("remote-credential", "--remote", d.fleet, "--identity", str(listed), "--known-hosts",
                  str(d.known_hosts), "--mode", "write", "--certificate-out", str(out), work)
    wr = {"client": listed, "cert": out, **reply}
    window, _ = certificate_window(out)
    assert reply["mode"] == "write" and window <= 31 * 60 and reply["user"] == "b-" + ids["keys"], (reply, window)
    note = d.prefix + "written.txt"
    r = d.ssh(wr, f"echo x > {note}")
    landed = Path(reply["working_directory"]) / note
    assert r.returncode == 0 and landed.read_text() == "x\n", (r.returncode, r.stderr)
    assert d.ssh(wr, f"rm {note}").returncode == 0  # release refuses untracked files
    passed(f"write with the lease held by {OTHER_HOLDER!r} is refused not_holder ({refusal.strip().splitlines()[-1]}); "
           f"with the lease held for {PRINCIPAL!r}, `remote-credential --remote --mode write` gives a writer "
           f"certificate with a {window / 60:.0f}-minute window, and `echo x > {note}` landed in the bench")
    still_up("after the write")

    # 5. The credential user gives nothing but the one answer.
    # The same key and connection settings answer a read, so a refusal below is the
    # door's, not a failed connection or authentication.
    r, fine = d.door_reply(listed, "read", work)
    assert r.returncode == 0 and fine and fine["ok"], (r.returncode, r.stdout, r.stderr)
    tty = d.door(listed, flags=("-tt",), timeout=60)
    sftp = d.door(listed, "sftp", flags=("-s",), timeout=60)
    def refusal_line(r, text):
        lines = [l.strip() for l in r.stderr.splitlines() if text in l]
        ok = r.returncode == 255 and lines and not r.stdout.strip() and not any(failure in r.stderr for failure in
            ("Permission denied", "Connection refused", "timed out", "Host key verification failed"))
        assert ok, (text, r.returncode, r.stdout, r.stderr)
        return lines[0]
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        local = probe.getsockname()[1]
    forward = d.background(["ssh", *d.options(listed), "-N", "-o", "ExitOnForwardFailure=yes",
                            "-L", f"127.0.0.1:{local}:127.0.0.1:{d.port}", "-p", str(d.port),
                            "credential@" + d.host])
    def forwarded():
        try:
            with socket.create_connection(("127.0.0.1", local), timeout=2) as s:
                s.settimeout(5)
                return ("connected", s.recv(64))
        except OSError as e:
            return ("refused", str(e).encode())
    tunnel = wait_for(lambda: (lambda v: v if v[0] == "connected" else None)(forwarded()), "local forward listening",
                      timeout=10)
    try:
        forward.wait(timeout=60)
    except subprocess.TimeoutExpired:
        forward.kill()
        forward.wait(timeout=10)
        raise
    forward_text = d.output(forward)
    tty_line = refusal_line(tty, "PTY allocation request failed")
    sftp_line = refusal_line(sftp, "subsystem request failed")
    assert tunnel[1] == b"" and "open failed" in forward_text, (tunnel, forward_text)
    passed(f"with a `read` answered over the same settings, `ssh -tt credential@…` (exit {tty.returncode}; ssh: "
           f"{tty_line}), `ssh -s credential@… sftp` (exit {sftp.returncode}; ssh: {sftp_line}) and `-L` (the "
           f"forwarded connection got no bytes; ssh: "
           f"{[l for l in forward_text.splitlines() if 'open failed' in l][0].strip()}) are refused with no reply")
    still_up("after the refusals")

    # 6. Releasing the lease cuts the key writer within 2 s.
    proc, _ = d.live(wr, work, "write")
    ended, _ = d.timed(lambda: d.release(work, token), {"writer": proc})
    elapsed, code = ended["writer"]
    assert elapsed < CUT and code != 0, ended
    assert d.refused(wr), "key writer certificate admitted after release"
    passed(f"release cut the key writer's live `sleep 60` in {elapsed:.2f}s (ssh exit {code}, audit end_reason "
           f"{d.end_reason(work, proc)!r}); its certificate is refused afterwards")
    still_up("after the release")

    # 7. A reload without the key cuts its watcher, its writer and its `ssh -N` within 2 s.
    token = d.lease(work, PRINCIPAL)
    out2 = d.keys_dir / "writer2-cert.pub"
    reply = d.cli("remote-credential", "--remote", d.fleet, "--identity", str(listed), "--known-hosts",
                  str(d.known_hosts), "--mode", "write", "--certificate-out", str(out2), work)
    wr = {"client": listed, "cert": out2, **reply}
    writer, _ = d.live(wr, work, "write")
    watcher, scope = d.watcher(w, work)
    idle = d.idle(w)
    d.write_policy([])
    ended, reloaded = d.timed(lambda: d.policy("reload"), {"watcher": watcher, "writer": writer, "ssh -N": idle})
    assert all(e < CUT and c != 0 for e, c in ended.values()), ended
    wait_for(lambda: not scope.exists(), "watch scope removed", timeout=5)
    wait_for(lambda: not d.sessions(work, "read") and not d.sessions(work, "write"), "sessions audited closed",
             timeout=5)
    assert reloaded["keys"] == [] and d.refused(w) and d.refused(wr), reloaded
    gone = d.door(listed, "read", work)
    assert denied(gone), (gone.returncode, gone.stdout, gone.stderr)
    passed("a reload without the key cut its " + ", ".join(
        f"{n} in {e:.2f}s (exit {c})" for n, (e, c) in sorted(ended.items())) +
        "; the watch scope <scope> is gone, both certificates are refused and the key is refused as credential")
    say(f"drill: audit end_reason of the cut sessions: watcher {d.end_reason(work, watcher)!r}; "
        f"writer {d.end_reason(work, writer)!r}")
    still_up("after the reload")
    d.release(work, token)

    # 8. A reload of a group-writable file is refused and keeps the running policy.
    before = d.policy("show")
    d.write_policy([entry], mode=0o664)
    refusal = d.policy("reload", expect_ok=False)
    after = d.policy("show")
    assert "invalid_policy" in refusal and after == before and after["keys"] == [], (refusal, after)
    still_out = d.door(listed, "read", work)
    assert denied(still_out), still_out.stderr
    os.chmod(POLICY, 0o644)
    passed(f"a reload of a group-writable policy file (mode 0664, the key added back) is refused "
           f"({refusal.strip().splitlines()[-1]}); policy show is unchanged and the key is still refused")
    still_up("after the refused reload")

    # 9. The socket writer stayed up throughout.
    r = d.ssh(sw, "echo still-here")
    assert steady.poll() is None and r.returncode == 0 and r.stdout == "still-here\n", (r.returncode, r.stderr)
    passed(f"the socket-issued writer on {other} stayed up throughout ({len(steady_checks)} checks: "
           f"{', '.join(steady_checks)}), and its certificate still admits a new session")
    steady.terminate()
    steady.wait(timeout=10)
    d.release(other, other_token)

    # 10. No lease token anywhere.
    journal = keep(subprocess.run(["journalctl", "-u", UNIT, "--no-pager", "-o", "cat"],
                                  capture_output=True, text=True, check=True).stdout)
    corpus = "\n".join(CAPTURED)
    leaked = sum(secret in corpus for secret in SECRETS)
    in_journal = sum(secret in journal for secret in SECRETS)
    assert leaked == 0 and in_journal == 0, (leaked, in_journal)
    passed(f"none of the {len(SECRETS)} lease tokens appears in {len(CAPTURED)} captured outputs or the unit's "
           f"journal ({len(journal.splitlines())} lines)")
    say("DONE: key-list drill passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--bench", required=True, help="the installed bench CLI")
    parser.add_argument("--benchd", required=True, help="the installed benchd (its version is recorded)")
    parser.add_argument("--fleet-address", default="127.0.0.1:2222",
                        help="remote_fleet_address for the drill; loopback keeps it off every network")
    parser.add_argument("--name-prefix", default="sbkeys-", help="prefix of every name the drill creates")
    parser.add_argument("--disposable", action="store_true",
                        help="confirm this machine is disposable: the drill rewrites its activation file")
    args = parser.parse_args()
    if not args.disposable:
        parser.error("--disposable is required: the drill rewrites /etc/superbench/activation.json")
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,24}-", args.name_prefix):
        parser.error("--name-prefix is lowercase letters, digits and dashes, ending in a dash, at most 26 characters")
    if os.geteuid() != 0 or os.getuid() != 0 or "SUDO_UID" in os.environ:
        raise SystemExit("requires direct root on the disposable machine")
    virt = subprocess.run(["systemd-detect-virt"], capture_output=True, text=True).stdout.strip()
    if virt in ("", "none"):
        raise SystemExit("refusing: run inside a disposable container or VM, never on a shared host")
    for tool in ("ssh", "ssh-keygen", "ssh-keyscan", "systemctl", "journalctl", "git"):
        if shutil.which(tool) is None:
            raise SystemExit("requires " + tool)
    if (STATE / "remote").exists():
        raise SystemExit("refusing: benchd already created " + str(STATE / "remote") + "; use a fresh install")
    if (DATA / "benches").exists() and any((DATA / "benches").iterdir()):
        raise SystemExit("refusing: this machine already has benches")
    if subprocess.run(["systemctl", "is-active", "--quiet", UNIT]).returncode == 0:
        raise SystemExit("refusing: " + UNIT + " is already active; use a fresh install")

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
            try:
                shutil.rmtree(path)
            except OSError as e:  # never mask the drill's own failure
                print(f"drill: could not remove {path}: {e}", file=sys.stderr)
        print(f"drill: stopped {UNIT}; removed {len(created)} paths it created", file=sys.stderr)


if __name__ == "__main__":
    main()
