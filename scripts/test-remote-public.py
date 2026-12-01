#!/usr/bin/env python3
"""Privileged drill: the public listener and its per-source block.

Run as direct root inside a disposable systemd container (or VM) where this
revision was installed with deploy/linux/install.py --root / --managed
--prepare --identity --activation --storage, `bench configure-host` ran as the
service account and `bench-quota scan-projects` as root, and superbench.service
has never been started. The drill owns that machine's activation file and
remote-policy.json and restarts its superbench.service, so it refuses to run
without --disposable, outside a container or VM, on a machine that already has
workspaces, where benchd already created its remote key directory, or where
superbench.service is already active. Never run it on a host whose benches or
benchd someone else uses. A rerun needs a fresh container.

It drives a stock OpenSSH client against the installed benchd with
remote_access_public on. The public address is a second loopback address
(default 127.0.0.2:2223), so every client, including the failing one, connects
from loopback too: the drill pins its clients' source with `ssh -b` (default
the fleet address's host), which makes the blocked source the same one its
fleet sessions use. It proves:
  1. remote_access_public on: benchd listens on the fleet and the public
     address, logs the public listener, and one writer certificate serves on
     both;
  2. ten failed authentications (a certificate from a CA the host never
     trusted) on the public address block the source: the eleventh
     connection, with a good certificate, is closed before the SSH banner
     (`ssh -v` shows no "remote software version");
  3. meanwhile a live fleet writer session keeps running and new fleet writer
     and watcher sessions from the same source work;
  4. the block still holds 30 seconds before the window ends and is lifted
     after it: the drill waits the real 10 minutes (no production knob
     shortens it);
  5. remote_access_public off: benchd listens on one port, the fleet's.

Everything it makes is named with --name-prefix (default sbpublic-): its
workspace, its origin repositories beside the state directory, and its keys
under /var/tmp/<prefix>keys. On exit it stops the unit and removes exactly
those paths. Every lease token stays in this process and the last check
searches all captured output and the unit's journal for them.

The output is written with placeholders, never the real values: <bench-id>,
<address>, <public-address>, <fingerprint>, <grant-id>, <uid>, <data> and
<state>. The drill takes about 12 minutes.
"""
import argparse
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
MAX_FAILURES = 10           # remotelimit.MaxFailures
BLOCK_FOR = 10 * 60         # remotelimit.BlockFor, seconds
BANNER = "remote software version"  # what `ssh -v` prints once it read the server's version line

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


def last_line(text):
    lines = [l for l in text.strip().splitlines() if l.strip()]
    return lines[-1].strip() if lines else ""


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


def split(address):
    host, port = address.rsplit(":", 1)
    return host.strip("[]"), int(port)


class Drill:
    def __init__(self, args, keys, origins):
        self.bench, self.prefix, self.keys_dir, self.origins = args.bench, args.name_prefix, keys, origins
        self.fleet, self.public, self.source = args.fleet_address, args.public_address, args.source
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

    def cli(self, *words, env=None):
        r = subprocess.run([self.bench, "workspace", *words], capture_output=True, text=True,
                           env=env or {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin"})
        keep(r.stdout), keep(r.stderr)
        assert r.returncode == 0, (words[0], r.stderr)
        return json.loads(r.stdout)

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

    def listening(self):
        """benchd's TCP LISTEN sockets, by `ss -Hltnp`: their local addresses, sorted."""
        out = keep(subprocess.run(["ss", "-Hltnp"], capture_output=True, text=True, check=True).stdout)
        tag = f"pid={self.main_pid()},"
        return sorted(line.split()[3] for line in out.splitlines() if tag in line)

    def logged(self, message):
        """The unit's journal lines holding message, from message on: benchd's log lines carry Go's
        date and time prefix."""
        return [l[l.index(message):] for l in self.journal().splitlines() if message in l]

    def journal(self):
        return keep(subprocess.run(["journalctl", "-u", UNIT, "--no-pager", "-o", "cat"],
                                   capture_output=True, text=True, check=True).stdout)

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

    # --- client keys and certificates -------------------------------------
    def client_key(self, name=None):
        self.keys += 1
        path = self.keys_dir / (name or f"client-{self.keys}")
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", str(path)],
                       check=True, capture_output=True)
        return path

    def pin(self, host_key):
        lines = [f"[{h}]:{p} {host_key}\n" for h, p in (split(self.fleet), split(self.public))]
        self.known_hosts.write_text("".join(lines))

    def credential(self, key, token):
        client = self.client_key()
        cert = Path(str(client) + "-cert.pub")
        env = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "BENCH_LEASE_TOKEN": token}
        c = self.cli("remote-credential", "--socket", str(SOCKET), "--public-key", str(client) + ".pub",
                     "--certificate-out", str(cert), key, env=env)
        c["client"], c["cert"] = client, cert
        self.pin(c["host_key"])
        return c

    def watch(self, key):
        client = self.client_key()
        cert = Path(str(client) + "-cert.pub")
        c = self.cli("remote-watch", "--socket", str(SOCKET), "--principal", PRINCIPAL,
                     "--public-key", str(client) + ".pub", "--certificate-out", str(cert), key)
        c["client"], c["cert"] = client, cert
        return c

    def foreign(self, user):
        """A client key with a certificate for user from a CA the host never trusted."""
        ca, client = self.client_key("foreign-ca"), self.client_key("foreign-client")
        subprocess.run(["ssh-keygen", "-q", "-s", str(ca), "-I", "drill-foreign", "-n", user, "-V", "-5m:+1h",
                        str(client) + ".pub"], check=True, capture_output=True)
        return {"client": client, "cert": Path(str(client) + "-cert.pub"), "user": user}

    def ssh_command(self, c, address, verbose=False):
        host, port = split(address)
        return ["ssh", "-F", "/dev/null", "-i", str(c["client"]), "-o", "CertificateFile=" + str(c["cert"]),
                "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "UserKnownHostsFile=" + str(self.known_hosts),
                "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=10", "-b", self.source,
                *(["-v"] if verbose else []), "-p", str(port), "-T", c["user"] + "@" + host]

    def ssh(self, c, address, command, verbose=False, timeout=60):
        r = subprocess.run(self.ssh_command(c, address, verbose) + [command], capture_output=True, text=True,
                           timeout=timeout, stdin=subprocess.DEVNULL)
        keep(r.stdout), keep(r.stderr)
        return r

    def works(self, c, address):
        r = self.ssh(c, address, "echo works", verbose=True)
        return r.returncode == 0 and r.stdout == "works\n" and BANNER in r.stderr

    def closed_before_banner(self, c, address):
        """ssh -v with c: exit 255, the connection accepted then closed or reset, and no server version
        line. Its last stderr line."""
        r = self.ssh(c, address, "echo ran", verbose=True)
        assert r.returncode == 255 and BANNER not in r.stderr and "ran" not in r.stdout \
            and "Connection refused" not in r.stderr \
            and ("Connection closed" in r.stderr or "reset" in r.stderr), (r.returncode, r.stdout, r.stderr)
        return last_line(r.stderr)

    def background(self, c, address, command):
        log = tempfile.TemporaryFile(dir=self.keys_dir)
        proc = subprocess.Popen(self.ssh_command(c, address) + [command], stdin=subprocess.DEVNULL,
                                stdout=log, stderr=subprocess.STDOUT)
        proc.log = log
        return proc

    def output(self, proc):
        proc.log.seek(0)
        return keep(proc.log.read())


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


def sleep_until(moment):
    remaining = moment - time.monotonic()
    if remaining > 0:
        time.sleep(remaining)


def run(d, args):
    say("# Recorded in a disposable systemd container with its own install of this revision")
    say("# (own accounts, /etc, fixed payload policy, sudo rule, unit, socket and loopback addresses);")
    say("# the staging host's own benchd was not touched. Values are placeholders.")
    say("drill: " + subprocess.run(["ssh", "-V"], capture_output=True, text=True).stderr.strip())
    version = subprocess.run([args.benchd, "version"], capture_output=True, text=True, check=True).stdout.strip()
    say(f"drill: {version}; fleet address {d.fleet}; public address {d.public}; client source {d.source}; "
        f"payload uid {d.payload_uid}; daemon uid {d.daemon.pw_uid}")

    POLICY.write_text(json.dumps({"version": "superbench.remote-policy.v1", "coordinators": [
        {"name": "drill-suite", "uid": 65534, "ceiling": ["board=*"], "max_grant_hours": 1}]}) + "\n")
    os.chmod(POLICY, 0o644)
    d.activate()
    d.restart()  # the first start, every switch off, migrates the fresh state
    fleet_on = dict(FRESH, remote_access=True, remote_fleet_address=d.fleet, remote_watchers=True)
    d.activate(**fleet_on, remote_access_public=True, remote_public_address=d.public)
    d.restart()

    # 1. Two listeners; one certificate serves on both.
    host = d.remote_status()
    listening = d.listening()
    assert "public" in host["features"] and host["address"] == d.fleet and host["public_address"] == d.public, host
    assert listening == sorted([d.fleet, d.public]), listening
    started = d.logged("remote access: public listener on " + d.public + ", host key ")
    assert len(started) == 1, started
    key = d.prefix + "bench"
    d.create(key, repositories(d.origins))
    token = d.lease(key)
    w = d.credential(key, token)
    assert w["address"] == d.fleet and w["public_address"] == d.public, w
    assert d.works(w, d.fleet) and d.works(w, d.public)
    say("drill: journal: " + started[0])
    passed(f"remote_access_public on (features {host['features']}): `ss -ltnp` shows benchd (pid <pid>) "
           f"listening on {', '.join(listening)}; status and the credential name address {d.fleet} and "
           f"public_address {d.public}; one writer certificate for {w['user']} runs `echo works` on both")

    # 2. Ten failures from one source block it; the eleventh is closed before the banner.
    live = d.background(w, d.fleet, "echo READY; exec sleep 1200")
    wait_for(lambda: "READY" in d.output(live), "live fleet writer session")
    bad = d.foreign(w["user"])
    blocked_line = "remote public: blocked "
    before = len(d.logged(blocked_line))
    tails = []
    for attempt in range(1, MAX_FAILURES + 1):
        r = d.ssh(bad, d.public, "echo ran", verbose=True)
        assert r.returncode == 255 and BANNER in r.stderr and "Permission denied" in r.stderr, \
            (attempt, r.returncode, r.stderr)
        tails.append(last_line(r.stderr))
        if attempt < MAX_FAILURES:
            time.sleep(0.5)  # benchd counts the failure once the client has gone
    last_failure = time.monotonic()
    lines = wait_for(lambda: d.logged(blocked_line)[before:],
                     "the block logged", timeout=10, interval=0.2)
    blocked_at = time.monotonic()
    want = f"remote public: blocked {d.source}/32 for 10m after {MAX_FAILURES} failed authentications"
    assert lines == [want], lines
    eleventh = d.closed_before_banner(w, d.public)
    say(f"drill: each failed attempt: ssh exit 255, `{tails[-1]}`")
    say("drill: journal: " + lines[0])
    passed(f"{MAX_FAILURES} connections to {d.public} from {d.source} with a certificate from a CA the host never "
           f"trusted each reached the banner and were refused; the 11th, with the good writer certificate, got "
           f"ssh exit 255 and no \"{BANNER}\" line: `{eleventh}`")

    # 3. The fleet listener serves the same source meanwhile.
    assert live.poll() is None, d.output(live)
    assert d.works(w, d.fleet)
    d.grant(key)
    watcher = d.watch(key)
    assert watcher["address"] == d.fleet, watcher
    r = d.ssh(watcher, d.fleet, "touch x 2>&1; echo watcher-ok")
    assert r.returncode == 0 and "Read-only file system" in r.stdout and "watcher-ok" in r.stdout, \
        (r.returncode, r.stdout, r.stderr)
    passed(f"while {d.source} is blocked on the public port, the live fleet writer session is still running, a new "
           f"fleet writer session runs `echo works`, and a fleet watcher session for {watcher['user']} runs "
           "(its `touch x` fails \"Read-only file system\"), all from the same source")

    # 4. The block holds to the end of its window, then lifts: the real 10 minutes.
    say(f"drill: waiting the real {BLOCK_FOR // 60}-minute block window")
    sleep_until(last_failure + BLOCK_FOR - 30)
    late = d.closed_before_banner(w, d.public)
    held = time.monotonic() - last_failure
    sleep_until(blocked_at + BLOCK_FOR + 15)
    lifted = time.monotonic() - last_failure
    assert d.works(w, d.public)
    assert live.poll() is None, d.output(live)
    passed(f"{held:.0f}s after the 10th failure the good certificate is still closed before the banner (`{late}`); "
           f"{lifted:.0f}s after it the same certificate runs `echo works` on {d.public}; the live fleet session "
           "is still running")
    live.terminate()
    live.wait(timeout=10)
    d.op("release", key=key, lease_token=token)

    # 5. Public off: one listener.
    d.activate(**fleet_on)
    d.restart()
    host = d.remote_status()
    listening = d.listening()
    assert "public" not in host["features"] and "public_address" not in host and listening == [d.fleet], \
        (host, listening)
    r = d.ssh(w, d.public, "echo ran")
    assert r.returncode == 255 and "Connection refused" in r.stderr, (r.returncode, r.stderr)
    passed(f"remote_access_public off (restart; features {host['features']}, no public_address): benchd listens on "
           f"{', '.join(listening)} only, and ssh to {d.public} gets `{last_line(r.stderr)}`")

    # 6. No lease token anywhere.
    journal = d.journal()
    corpus = "\n".join(CAPTURED)
    leaked = sum(secret in corpus for secret in SECRETS)
    in_journal = sum(secret in journal for secret in SECRETS)
    assert leaked == 0 and in_journal == 0, (leaked, in_journal)
    passed(f"none of the {len(SECRETS)} lease tokens appears in {len(CAPTURED)} captured outputs or the unit's "
           f"journal ({len(journal.splitlines())} lines)")
    say("DONE: public listener drill passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--bench", required=True, help="the installed bench CLI")
    parser.add_argument("--benchd", required=True, help="the installed benchd (its version is recorded)")
    parser.add_argument("--fleet-address", default="127.0.0.1:2222",
                        help="remote_fleet_address for the drill; loopback keeps it off every network")
    parser.add_argument("--public-address", default="127.0.0.2:2223",
                        help="remote_public_address for the drill: a second loopback address on a test host")
    parser.add_argument("--source", help="the address every ssh client binds (ssh -b); default the fleet host")
    parser.add_argument("--name-prefix", default="sbpublic-", help="prefix of every name the drill creates")
    parser.add_argument("--disposable", action="store_true",
                        help="confirm this machine is disposable: the drill rewrites its activation file")
    args = parser.parse_args()
    if not args.disposable:
        parser.error("--disposable is required: the drill rewrites /etc/superbench/activation.json")
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,24}-", args.name_prefix):
        parser.error("--name-prefix is lowercase letters, digits and dashes, ending in a dash, at most 26 characters")
    args.source = args.source or split(args.fleet_address)[0]
    if os.geteuid() != 0 or os.getuid() != 0 or "SUDO_UID" in os.environ:
        raise SystemExit("requires direct root on the disposable machine")
    virt = subprocess.run(["systemd-detect-virt"], capture_output=True, text=True).stdout.strip()
    if virt in ("", "none"):
        raise SystemExit("refusing: run inside a disposable container or VM, never on a shared host")
    for tool in ("ssh", "ssh-keygen", "ss", "systemctl", "journalctl", "git"):
        if shutil.which(tool) is None:
            raise SystemExit("requires " + tool)
    for address in (args.public_address, args.source + ":0"):
        try:
            with socket.create_server(split(address)[:1] + (0,)):
                pass
        except OSError as e:
            raise SystemExit(f"refusing: this host cannot bind {split(address)[0]}: {e}")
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
        hide(args.public_address, "<public-address>")
        host, port = split(args.public_address)
        hide(f"{host} port {port}", "<public-address>")  # ssh's "Connection closed by HOST port PORT"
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
