#!/usr/bin/env python3
"""Privileged drill: OIDC issuers at the SSH door's credential user.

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
own paths on exit, but its workspaces, activation and policy go with the
disposable machine.

The drill is its own token issuer: `openssl genpkey -algorithm ed25519` makes
the issuer's signing key (and a second, untrusted one), the policy file names
the issuer with an inline JWK Set holding the public half, and every token is a
compact JWS whose signature `openssl pkeyutl -sign -rawin` makes. No network is
needed. Callers use keys that are in no key list; they drive a stock OpenSSH
client (`ssh credential@HOST oidc read|write KEY < token`) and the `bench
workspace remote-credential --remote --id-token-file -` wrapper against the
installed benchd, so the door's real code, remoteapi's AnswerOIDC, the real
verifier and the installed sudo rule, fixed payload policy, bench-payload and
watch scopes are what answer.

Everything it makes is named with --name-prefix (default sboidc-): its
workspaces, the workspace label the issuer's rules grant on, its origin
repositories beside the state directory, and its keys under
/var/tmp/<prefix>keys. On exit it stops the unit and removes exactly those
paths. Tokens and lease tokens stay in this process (a token travels only on a
child's stdin); the last check searches all captured output and the unit's
journal for every token's signature segment and every lease token.

The output is written with placeholders, never the real values: <bench-id>,
<address>, <fingerprint>, <grant-id>, <uid>, <data>, <state> and <scope>. No
token, private key or timestamp is printed.

docs/remote-oidc-output.txt was recorded in a disposable systemd container
(Ubuntu 26.04, --privileged with its own cgroup namespace and no network but
loopback) on a staging host whose own benchd was never touched: the container
has its own accounts, /etc, fixed payload policy, sudo rule, unit, socket and
fleet port. /srv/superbench-data was a fresh XFS image on a loop device mounted
with prjquota; /var/lib/superbench and /var/lib/superbench-quota were bind
mounts of ext4 directories.
"""
import argparse
import base64
from datetime import datetime
import http.client
import json
import os
from pathlib import Path
import pwd
import re
import secrets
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
ISSUER_NAME = "drill"
ISSUER_URL = "https://issuer.drill.example"
AUDIENCE = "https://h-0d1e5a.hosts.example"         # this host's audience (opaque)
OTHER_AUDIENCE = "https://h-7b2c90.hosts.example"   # another host's
KID = "drill"
ALICE, BOB = "alice", "bob"
FRESH = {"fresh_payload": True, "finite_io": True, "receipt_lookup": True,
         "cancellation": True, "registration_observation": True,
         "fresh_reclaim_idle_hours": 0}
CUT = 2.0  # seconds: every cut must land within this bound

SECRETS = []     # every token and lease token the drill holds
SIGNATURES = []  # every token's signature segment, searched for in the journal
CAPTURED = []    # everything printed or captured, searched for SECRETS at the end
PLACEHOLDERS = {}  # real value -> placeholder, applied to every printed line
UIDS = []        # numeric uids, replaced as whole words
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
    for secret in SECRETS + SIGNATURES:
        if secret in line:
            raise AssertionError("refusing to print a token")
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


def b64url(data):
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


class UnixHTTP(http.client.HTTPConnection):
    def __init__(self, path, timeout=60):
        super().__init__("localhost", timeout=timeout)
        self.unix = str(path)

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.unix)


class Issuer:
    """The drill's token issuer: Ed25519 keys from openssl, tokens it signs."""

    def __init__(self, directory):
        self.directory = directory
        self.key = self.genkey("issuer")
        self.untrusted = self.genkey("untrusted")

    def genkey(self, name):
        path = self.directory / (name + ".pem")
        subprocess.run(["openssl", "genpkey", "-algorithm", "ed25519", "-out", str(path)], check=True,
                       capture_output=True)
        os.chmod(path, 0o600)
        return path

    def jwks(self):
        der = subprocess.run(["openssl", "pkey", "-in", str(self.key), "-pubout", "-outform", "DER"], check=True,
                             capture_output=True).stdout
        assert len(der) == 44, len(der)  # SubjectPublicKeyInfo: 12-byte prefix, 32-byte key
        return {"keys": [{"kty": "OKP", "crv": "Ed25519", "x": b64url(der[12:]), "kid": KID, "alg": "EdDSA",
                          "use": "sig"}]}

    def token(self, sub, aud=AUDIENCE, lifetime=300, age=0, key=None):
        """A signed token for sub; age moves iat (and exp) that many seconds into the past."""
        now = int(time.time()) - age
        header = {"alg": "EdDSA", "kid": KID, "typ": "JWT"}
        claims = {"iss": ISSUER_URL, "aud": aud, "sub": sub, "iat": now, "exp": now + lifetime,
                  "jti": secrets.token_hex(16)}
        signing_input = (b64url(json.dumps(header, separators=(",", ":")).encode()) + "." +
                         b64url(json.dumps(claims, separators=(",", ":")).encode()))
        # pkeyutl's one-shot EdDSA signing needs a sized input file, not a pipe.
        with tempfile.NamedTemporaryFile(dir=self.directory) as f:
            f.write(signing_input.encode())
            f.flush()
            signature = subprocess.run(["openssl", "pkeyutl", "-sign", "-rawin", "-inkey", str(key or self.key),
                                        "-in", f.name], check=True, capture_output=True).stdout
        assert len(signature) == 64, len(signature)
        segment = b64url(signature)
        token = signing_input + "." + segment
        SECRETS.append(token)
        SIGNATURES.append(segment)
        return token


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

    def run_bench(self, *words, stdin=None):
        r = subprocess.run([self.bench, "workspace", *words], capture_output=True, text=True, input=stdin,
                           env={"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "HOME": "/root"})
        keep(r.stdout), keep(r.stderr)
        return r

    def cli(self, *words, stdin=None, expect_ok=True):
        r = self.run_bench(*words, stdin=stdin)
        if expect_ok:
            assert r.returncode == 0, (words[0], r.stderr)
            return json.loads(r.stdout)
        assert r.returncode != 0, (words[0], "unexpectedly succeeded")
        return r.stderr

    def policy(self, verb, expect_ok=True):
        return self.cli("remote-policy", "--socket", str(SOCKET), verb, expect_ok=expect_ok)

    def wrapper(self, identity, mode, key, token, out, expect_ok=True):
        """`bench workspace remote-credential --remote … --id-token-file -` with the token on its stdin."""
        return self.cli("remote-credential", "--remote", self.fleet, "--identity", str(identity), "--known-hosts",
                        str(self.known_hosts), "--mode", mode, "--id-token-file", "-", "--certificate-out", str(out),
                        key, stdin=token + "\n", expect_ok=expect_ok)

    # --- service ----------------------------------------------------------
    def activate(self, **switches):
        document = {"version": "superbench.activation.v1", **switches}
        temporary = ACTIVATION.with_name(".activation.json.drill")
        temporary.write_text(json.dumps(document, indent=2) + "\n")
        os.chmod(temporary, 0o644)
        os.replace(temporary, ACTIVATION)

    def write_policy(self, issuers):
        document = {"version": "superbench.remote-policy.v1", "coordinators": [], "keys": [], "issuers": issuers}
        temporary = POLICY.with_name(".remote-policy.json.drill")
        temporary.write_text(json.dumps(document, indent=2) + "\n")
        os.chmod(temporary, 0o644)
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
    def create(self, key, repositories, labels=None):
        fields = {"labels": labels} if labels else {}
        _, body = self.op("create", key=key, request_id="create-" + key, initialize=True,
                          checkpoint_repository=repositories[0]["name"], repositories=repositories, **fields)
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

    def door(self, identity, mode, key, token, timeout=60):
        """`ssh credential@HOST oidc MODE KEY` with the token on stdin; the result and the parsed reply."""
        r = subprocess.run(["ssh", *self.options(identity), "-T", "-p", str(self.port), "credential@" + self.host,
                            "oidc", mode, key], capture_output=True, text=True, timeout=timeout, input=token + "\n")
        keep(r.stdout), keep(r.stderr)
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


def refused_with(r, reply, code):
    """A door refusal: exit 1, a reply with ok false and code; invalid_token always says only that."""
    ok = r.returncode == 1 and reply and not reply["ok"] and reply["error"]["code"] == code
    if code == "invalid_token":
        ok = ok and reply["error"]["message"] == "token not accepted"
    assert ok, (code, r.returncode, r.stdout, r.stderr)
    return f"{reply['error']['code']} \"{reply['error']['message']}\""


def run(d, args):
    say("# Recorded in a disposable systemd container with its own install of this revision")
    say("# (own accounts, /etc, fixed payload policy, sudo rule, unit, socket and loopback fleet port);")
    say("# the staging host's own benchd was not touched. The issuer is the drill itself, with an inline")
    say("# key set. Values are placeholders; no token or private key is printed.")
    say("drill: " + subprocess.run(["ssh", "-V"], capture_output=True, text=True).stderr.strip())
    say("drill: " + subprocess.run(["openssl", "version"], capture_output=True, text=True).stdout.strip())
    version = subprocess.run([args.benchd, "version"], capture_output=True, text=True, check=True).stdout.strip()
    say(f"drill: {version}; fleet address {d.fleet}; payload uid {d.payload_uid}; daemon uid {d.daemon.pw_uid}")

    issuer = Issuer(d.keys_dir)
    label = {"drill": d.prefix + "oidc"}
    scope = "label:drill=" + label["drill"]
    alice_rule = {"match": {"sub": ALICE}, "grants": [{"mode": "read", "scope": scope},
                                                      {"mode": "write", "scope": scope}]}
    bob_rule = {"match": {"sub": BOB}, "grants": [{"mode": "read", "scope": scope}]}
    def entry(rules):
        return {"name": ISSUER_NAME, "issuer": ISSUER_URL, "audience": AUDIENCE, "jwks": issuer.jwks(),
                "max_token_seconds": 900, "rules": rules}

    # The drill's own instance: Fresh, remote access, watchers and OIDC on; no key list.
    d.write_policy([])
    d.activate()
    d.restart()  # the first start, every switch off, migrates the fresh state
    switches = dict(FRESH, remote_access=True, remote_fleet_address=d.fleet, remote_watchers=True)
    d.write_policy([entry([alice_rule, bob_rule])])
    d.activate(**dict(switches, remote_oidc=True))
    d.restart()
    names = {n: d.prefix + n for n in ("oidc", "other")}
    repos = repositories(d.origins)
    ids = {"oidc": d.create(names["oidc"], repos, label), "other": d.create(names["other"], repos)}
    work, other = names["oidc"], names["other"]
    say(f"drill: workspaces {work} (label drill={label['drill']}) and {other} (no label), "
        "Fresh, each with members api and web")
    host = d.remote_status()
    assert "oidc" in host["features"] and "keys" not in host["features"], host
    shown = d.policy("show")
    summary = shown["issuers"]
    assert shown["oidc_enabled"] and shown["keys"] == [] and len(summary) == 1, shown
    assert summary[0]["name"] == ISSUER_NAME and summary[0]["audience"] == AUDIENCE, summary
    assert len(summary[0]["rules"]) == 2, summary
    d.pin_host_key()
    say(f"drill: features {host['features']}; policy show: issuer {summary[0]['name']} ({summary[0]['issuer']}), "
        f"audience {summary[0]['audience']}, jwks {summary[0]['jwks']!r}, "
        f"max_token_seconds {summary[0]['max_token_seconds']}, {len(summary[0]['rules'])} rules (sub {ALICE}: "
        f"read+write {scope}; sub {BOB}: read {scope}); no key list")
    alice_key, bob_key = d.client_key(), d.client_key()  # neither key is listed anywhere

    # 1. read: an unlisted key with alice's token gets a watcher certificate.
    first = issuer.token(ALICE)
    r, reply = d.door(alice_key, "read", work, first)
    assert r.returncode == 0 and reply["ok"] and reply["result"]["mode"] == "read", (r.returncode, r.stdout,
                                                                                     r.stderr)
    w = d.session(reply, alice_key)
    hide(w["grant_id"], "<grant-id>")
    window, inspected = certificate_window(w["cert"])
    assert window <= 16 * 60, window
    assert w["user"] == "b-" + ids["oidc"] and w["principal"] == ISSUER_NAME + ":" + ALICE, w
    assert w["user"] in inspected
    r = d.ssh(w, 'git -C api log -1 --oneline; echo "LOG_EXIT=$?"; touch x 2>&1; echo "TOUCH_EXIT=$?"')
    assert r.returncode == 0 and "LOG_EXIT=0" in r.stdout and "Read-only file system" in r.stdout \
        and "TOUCH_EXIT=0" not in r.stdout, r.stdout + r.stderr
    r, reply = d.door(alice_key, "read", other, issuer.token(ALICE))
    unlabelled = refused_with(r, reply, "forbidden")
    passed(f"`ssh credential@{d.fleet} oidc read {work} < token` (sub {ALICE}) with an unlisted key: a watcher "
           f"certificate for {w['user']} with a {window / 60:.0f}-minute window, principal {w['principal']}, "
           f"grant {w['grant_id']}; `git log -1` works and `touch x` fails \"Read-only file system\"; "
           f"the same for {other}, which has no label, is refused {unlabelled}")

    # 2. replay: the first token again, through the bench wrapper.
    refusal = d.wrapper(alice_key, "read", work, first, d.keys_dir / "replay-cert.pub", expect_ok=False)
    assert "invalid_token" in refusal and not (d.keys_dir / "replay-cert.pub").exists(), refusal
    passed(f"the same token again, through `remote-credential --remote --id-token-file -`, is refused "
           f"({refusal.strip().splitlines()[-1]}) and no certificate is written")

    # 3. wrong audience, expired, signed by another key.
    lines = []
    for what, token in (("another host's audience", issuer.token(ALICE, aud=OTHER_AUDIENCE)),
                        ("expired 5 minutes ago", issuer.token(ALICE, age=600)),
                        ("signed by an untrusted key under the same kid", issuer.token(ALICE, key=issuer.untrusted))):
        r, reply = d.door(alice_key, "read", work, token)
        lines.append(f"{what}: {refused_with(r, reply, 'invalid_token')}")
    passed("tokens for sub " + ALICE + " that are otherwise good are refused: " + "; ".join(lines))

    # 4. write: the lease held for drill:alice gives a writer certificate.
    principal = ISSUER_NAME + ":" + ALICE
    lease_token = d.lease(work, principal)
    out = d.keys_dir / "writer-cert.pub"
    reply = d.wrapper(alice_key, "write", work, issuer.token(ALICE), out)
    wr = {"client": alice_key, "cert": out, **reply}
    window, _ = certificate_window(out)
    assert reply["mode"] == "write" and reply["principal"] == principal and window <= 31 * 60, (reply, window)
    assert reply["user"] == "b-" + ids["oidc"], reply
    hide(reply["grant_id"], "<grant-id>")
    note = d.prefix + "written.txt"
    r = d.ssh(wr, f"echo x > {note}")
    landed = Path(reply["working_directory"]) / note
    assert r.returncode == 0 and landed.read_text() == "x\n", (r.returncode, r.stderr)
    assert d.ssh(wr, f"rm {note}").returncode == 0  # release refuses untracked files
    passed(f"with the lease held for {principal!r} over the socket, `remote-credential --remote --mode write "
           f"--id-token-file -` gives a writer certificate with a {window / 60:.0f}-minute window, grant "
           f"{reply['grant_id']}, and `echo x > {note}` landed in the bench")

    # 5. Removing alice's rule and reloading cuts her watcher, writer and `ssh -N` within 2 s.
    r, reply = d.door(bob_key, "read", work, issuer.token(BOB))
    assert r.returncode == 0 and reply["ok"], (r.returncode, r.stdout, r.stderr)
    bw = d.session(reply, bob_key)
    hide(bw["grant_id"], "<grant-id>")
    bob_watch, _ = d.watcher(bw, work)
    writer, _ = d.live(wr, work, "write")
    watcher, watch_scope = d.watcher(w, work)
    idle = d.idle(w)
    d.write_policy([entry([bob_rule])])
    ended, reloaded = d.timed(lambda: d.policy("reload"), {"watcher": watcher, "writer": writer, "ssh -N": idle})
    assert all(e < CUT and c != 0 for e, c in ended.values()), ended
    wait_for(lambda: not watch_scope.exists(), "watch scope removed", timeout=5)
    assert len(reloaded["issuers"][0]["rules"]) == 1 and d.refused(w) and d.refused(wr), reloaded
    time.sleep(CUT)  # the sweep has had its chance at bob's session too
    assert bob_watch.poll() is None, d.output(bob_watch)
    wait_for(lambda: len(d.sessions(work, "read")) == 1 and not d.sessions(work, "write"), "sessions audited closed",
             timeout=5)
    r, reply = d.door(alice_key, "read", work, issuer.token(ALICE))
    gone = refused_with(r, reply, "forbidden")
    passed("removing the rule for sub " + ALICE + " and `remote-policy reload` cut her " + ", ".join(
        f"{n} in {e:.2f}s (exit {c})" for n, (e, c) in sorted(ended.items())) +
        f"; the watch scope <scope> is gone, both certificates are refused and a fresh token is refused {gone}; "
        f"{BOB}'s watcher under the other rule is still up {CUT:.0f}s later")
    say(f"drill: audit end_reason of the cut sessions: watcher {d.end_reason(work, watcher)!r}; "
        f"writer {d.end_reason(work, writer)!r}")
    bob_watch.terminate()
    bob_watch.wait(timeout=10)
    d.release(work, lease_token)

    # 6. remote_oidc off: an unlisted key is refused at authentication.
    d.activate(**switches)
    d.restart()
    host = d.remote_status()
    assert "oidc" not in host["features"], host
    off, _ = d.door(alice_key, "read", work, issuer.token(BOB))
    assert denied(off), (off.returncode, off.stdout, off.stderr)
    passed(f"with remote_oidc off (restart; features {host['features']}) an unlisted key running `oidc read {work}` "
           f"is refused as credential@{d.fleet}: ssh exit {off.returncode}, \"Permission denied\", no reply")

    # 7. No token anywhere.
    journal = keep(subprocess.run(["journalctl", "-u", UNIT, "--no-pager", "-o", "cat"],
                                  capture_output=True, text=True, check=True).stdout)
    refusals = [l.split("remote oidc refused: ", 1)[1] for l in journal.splitlines() if "remote oidc refused: " in l]
    issued = [l for l in journal.splitlines() if "remote oidc credential: " in l]
    classes = [r.rsplit(" ", 1)[-1] for r in refusals]
    for want in ("replayed", "audience", "expired", "signature"):
        assert want in classes, (want, refusals)
    corpus = "\n".join(CAPTURED)
    in_corpus = sum(secret in corpus for secret in SECRETS + SIGNATURES)
    in_journal = sum(segment in journal for segment in SIGNATURES) + sum(secret in journal for secret in SECRETS)
    assert in_corpus == 0 and in_journal == 0, (in_corpus, in_journal)
    say(f"drill: journal lines `remote oidc credential:` {len(issued)}; `remote oidc refused:` "
        f"{', '.join(refusals)}")
    passed(f"none of the {len(SIGNATURES)} tokens' signature segments, nor any of the {len(SECRETS)} tokens and "
           f"lease tokens, appears in the unit's journal ({len(journal.splitlines())} lines) or in "
           f"{len(CAPTURED)} captured outputs")
    say("DONE: OIDC drill passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--bench", required=True, help="the installed bench CLI")
    parser.add_argument("--benchd", required=True, help="the installed benchd (its version is recorded)")
    parser.add_argument("--fleet-address", default="127.0.0.1:2222",
                        help="remote_fleet_address for the drill; loopback keeps it off every network")
    parser.add_argument("--name-prefix", default="sboidc-", help="prefix of every name the drill creates")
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
    for tool in ("ssh", "ssh-keygen", "ssh-keyscan", "systemctl", "journalctl", "git", "openssl"):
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
