---
title: bench-web
description: The web front end's server, its system user and unit, the activation keys that turn it on, how browsers reach it on a public hostname, and who may read its TLS key.
status: wet paint
---

`bench-web` serves SuperBench web: browser sign-in and the read-only bench pages. It binds
`web_address` and relays every data request to `benchd`'s `/v2/web/*` socket routes with the
viewer's web session. `benchd` decides every access; `bench-web` holds no grants, no refresh tokens
and no bench files, and never reads the state or the CA. It is off by default.

```sh
bench-web [--socket PATH]
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--socket` | `/run/superbench/benchd.sock` | `benchd`'s Unix socket: an absolute, clean path. |

It takes no other flags or arguments. Everything else comes from the activation file, as for
`benchd`, and from `benchd` itself (the issuers it trusts).

## Off by default

With `web` off in `/etc/superbench/activation.json`, `bench-web` logs `web is off` and exits 0 at
once: it binds nothing and opens no connection. It refuses to run as root or as the `superbench`
user.

## The user and the unit

The staged Linux installer (managed hosts) places:

| Path | What it is |
| --- | --- |
| `/usr/local/bin/bench-web` | The server, a static executable from the release archive. |
| `/etc/systemd/system/superbench-web.service` | Its unit. Installed, never enabled or started by the installer. |
| `/usr/lib/sysusers.d/superbench-web.conf` | The `superbench-web` system account (nologin, its own group), a member of the `superbench` group so it can reach the socket. |

The unit runs `bench-web` as `superbench-web` with the supplementary group `superbench`, after and
requiring `superbench.service`. It is hardened: `ProtectSystem=strict`, `ProtectHome=yes`,
`PrivateTmp=yes`, `NoNewPrivileges=yes`, an empty `CapabilityBoundingSet=` and
`ReadOnlyPaths=/etc/superbench`. Its one writable directory is `StateDirectory=superbench-web`
(`/var/lib/superbench-web`, mode 0700), where `web_acme` keeps its account key and certificates.

Binding port 443 (or any port below 1024) needs `CAP_NET_BIND_SERVICE`. The installer reads the
activation file and, when `web_acme` is on or `web_address`'s port is below 1024, writes the drop-in
`/etc/systemd/system/superbench-web.service.d/bind-port.conf` with
`CapabilityBoundingSet=CAP_NET_BIND_SERVICE` and `AmbientCapabilities=CAP_NET_BIND_SERVICE` and
nothing else; otherwise it removes it. Rerun it with `--web-capability` after changing those keys.

`benchd` answers `/v2/web/*` for one peer uid only, the relay: `--web-relay-uid`, or
`BENCHD_WEB_RELAY_UID` in `/etc/superbench/benchd.env`. The installer writes the
`superbench-web` account's uid there once the account exists, and never any other uid. If the
account cannot be created, the installer says so and leaves the setting empty; `benchd` then
refuses to start with `web` on (`web requires --web-relay-uid (BENCHD_WEB_RELAY_UID)`). `benchd`
also refuses a relay uid of `0`, its own uid, or one that is an operator or reader uid.

## Activation keys

| Key | Meaning |
| --- | --- |
| `web` | Turns web on. Requires `remote_access`, `remote_watchers`, and `remote_keys` or `remote_oidc`, plus `web_address`. |
| `web_relay` | Builds the web handler for workspace front relay keys only: no `web_address`, no socket relay uid and no web sign-in link. Requires `remote_access`, `remote_watchers`, `remote_keys` and `remote_oidc`. It may be on with or without `web`; with `web` off, no uid may act as the socket relay and `/v2/web/*` on the socket is refused for every peer. |
| `web_address` | The `ip:port` `bench-web` binds: a specific address, never a wildcard, different from the remote listeners' addresses. A loopback address may serve plain HTTP; any other address needs `web_public_url` and either both TLS files or `web_acme`. A public address also needs `remote_access_public`. |
| `web_tls_cert` | Absolute path to the certificate chain (PEM). Set together with `web_tls_key`. |
| `web_tls_key` | Absolute path to the private key (PEM). Set together with `web_tls_cert`. |
| `web_public_url` | The address browsers use: `https://<hostname>` or `https://<hostname>:<port>`, a lower-case DNS name (never an IP address) with no path, query or fragment. Required whenever `web_address` is off loopback. It is the origin of the sign-in return address (`<web_public_url>/callback`), the same-origin checks and the link `bench web-login` prints. |
| `web_acme` | `true` has `bench-web` obtain its own certificate for `web_public_url`'s hostname from Let's Encrypt. Needs `web_public_url`, no `web_tls_cert` or `web_tls_key`, and `web_address` off loopback on port 443. |
| `web_acme_email` | Optional contact address for the ACME account (a plain address, at most 254 bytes). Needs `web_acme`. |

Off loopback `bench-web` serves TLS 1.2 or newer only, and with no TLS files and no `web_acme` it
exits non-zero with the activation message, binding nothing. Each refusal names the key, for
example `web_public_url must be https://<hostname>`, `web_acme requires web_public_url`,
`web_acme forbids web_tls_cert and web_tls_key` or `web_acme requires web_address on port 443`.

## Health

`GET /healthz` (or `HEAD`) answers `200` with `ok` while `bench-web` serves, in either mode. It
needs no session and says nothing about `benchd`, the hosts or the issuer, so a probe in front of the
listener learns only that the process is up. Any other method is `405`.

## Reaching it

`bench-web` can be reached three ways. Each has `bench-web` send
`Strict-Transport-Security: max-age=31536000` on every response once the address browsers use is
https (no `includeSubDomains`, no `preload`).

**On a private network or tailnet.** `web_address` is the host's private or tailnet address with
your own TLS files, and `web_public_url` is a DNS name that resolves to it for your viewers.

**On a public hostname with its own certificate.** Point a DNS name at the host (an `A` or `AAAA`
record), then set `web_acme` with `web_public_url` on that name and `web_address` on port 443. A
public `web_address` also needs `remote_access_public`. `bench-web` answers the TLS-ALPN-01
challenge on that same port: it opens no port 80 and has no HTTP challenge. It asks for a
certificate for that one name only; a client asking for any other name gets none. The certificate
and the account key are kept in `/var/lib/superbench-web/acme`. Allow inbound 443 to the host.

```json
"web": true,
"web_address": "<public address>:443",
"web_public_url": "https://bench.example.org",
"web_acme": true,
"web_acme_email": "ops@example.org"
```

**Behind a reverse proxy or tunnel.** Put `web_address` on loopback (plain HTTP is allowed there)
and set `web_public_url` to the proxy's public name; the proxy or tunnel holds the certificate and
forwards to the loopback address. In this mode `bench-web` takes the viewer's address from the
right-most `X-Forwarded-For` entry, the one your proxy appends, and only when the connection comes
from loopback: it reads no other entry and no other forwarding header. A request from loopback with
no usable entry has no viewer address: key links and sign-in refuse it. Configure the proxy to
append the client address. Without `web_public_url`, a loopback `web_address` is for local use only
and no forwarded header is read. The strongest setup puts a sign-in gate at the edge (the proxy's or
tunnel's own access check) in front of `bench-web`, so nothing unauthenticated reaches it at all.

**Key links work only from private addresses.** The link `bench web-login` prints opens a session
for a listed key; it is accepted only when the viewer's address (after the proxy rule above) is
loopback, private (RFC 1918 or unique local), link-local or tailnet (`100.64/10`). From any other
address `/key-login` shows the sign-in page with the issuers alone, and that page leaves out the
key-login hint. Viewers on public addresses sign in with an issuer.

**What each setup trusts.** In proxy mode the loopback port must be reachable by the proxy alone:
any local process can connect to it and claim any `X-Forwarded-For` address (a key code is still
required to sign in with a key link). A port forward or load balancer that rewrites source
addresses makes every viewer appear to come from its own private address, so key links are
allowed for all of them and they share one sign-in cap. On a public hostname with its own certificate, tailnet
viewers arrive from public addresses, so key links refuse them unless split DNS gives them a
private route to the host. Turning `web_acme` on accepts Let's Encrypt's subscriber agreement.
The session cookie is `Secure`, so Safari keeps no session over plain `http://` on a loopback
address: for local use, use https or another browser.

## The pages' look

The pages wear the suite's frame, as every Super Jackfruit Labs web app does: a rail with the
SuperBench mark, Benches and the account menu (your name, Dark theme, Appearance… and Sign out),
a masthead and a status line with the keys. Below 900 px the rail becomes a header and a tab bar,
and the bench list becomes cards. On a workspace front with more than one host, the list has a
host filter and a host column.

Appearance (in the account menu and at the foot of the rail) picks the vibe, light or dark, time
of day and the accent. The choice is kept in this browser's local storage (`superbench.appearance`),
never in a cookie. Without one the pages start in Daylight; a choice already made, Console
included, is kept. The accent is SuperBench's cyan unless you pick another.

The sign-in, sign-out and key link pages are `bench-web`'s own and run no script but the key
link's. They draw the same frame, signed out, with the page app's stylesheet from `/assets/`.
The Content-Security-Policy is unchanged (`style-src 'self'`): the pages set their few inline
styles through the browser's style API, which the policy allows.

## The TLS files

The installer creates no certificates; bring your own. `bench-web` reads both files at start as
`superbench-web`, so:

- the key is readable by `superbench-web` and by no one else: owner `root`, group
  `superbench-web`, mode 0640. The certificate may be world-readable (0644);
- every directory above them must be searchable by `superbench-web`;
- keep them under `/etc/superbench/` (for example `/etc/superbench/web/`), which the unit mounts
  read-only, or at another path outside `/home`, `/root`, `/run/user`, `/tmp` and `/var/tmp`. The
  unit hides the first three and gives `bench-web` its own `/tmp` and `/var/tmp`, so files there
  are never found. A key in a directory only root can enter, such as a certificate tool's private store,
  is copied out with the right owner and mode, not linked.

## Workspace mode

A workspace front serves the benches of several hosts behind one sign-in. It is chosen by the
presence of `/etc/superbench-web/workspace.json`. Without that file `bench-web` runs as described
above. With it, `bench-web` does not read the activation file's `web*` keys and never dials
`benchd`'s socket; it still refuses to run as root or as the `superbench` user.

The file must be a regular file (never a symlink) owned by `root`, group `superbench-web`, mode
exactly 0640. It is strict JSON: unknown fields, keys not spelled exactly as below (they are all
lower case), duplicate keys, `null` and trailing data are refused. A config error is printed as `bench-web: workspace config: <reason>` and `bench-web`
exits 1; nothing is served.

```json
{
  "workspace": "acme",
  "public_url": "https://bench.example.com",
  "listen": "[::1]:8080",
  "issuer": {
    "name": "main",
    "issuer": "https://id.example.com",
    "client_id": "bench-web",
    "authorization_endpoint": "https://id.example.com/authorize",
    "token_endpoint": "https://id.example.com/token"
  },
  "relay_key": "/etc/superbench-web/relay_key",
  "hosts": [
    {"name": "alpha", "door": "[fd7a:115c::1]:2222", "host_key": "SHA256:<43 characters>"}
  ]
}
```

| Field | Rule |
| --- | --- |
| `workspace` | The workspace's name: 1 to 32 characters of `a-z`, `0-9` and `-`, starting with a letter. It is the name the front's relay key is known by on each host. |
| `public_url` | The address browsers use, exactly as `web_public_url`: `https://<hostname>` or `https://<hostname>:<port>`, a lower-case DNS name with no path, query or fragment. |
| `listen` | The `ip:port` the front binds: a loopback address with a nonzero port. It serves plain HTTP behind a tunnel or proxy, and proxy mode is always on. |
| `issuer` | The one OpenID provider viewers sign in with: `name` (1 to 32 characters of `a-z`, `0-9` and `-`, starting with a letter, as on the hosts), `issuer`, `authorization_endpoint` and `token_endpoint` (`https` URLs without credentials or fragment) and `client_id`. |
| `relay_key` | An absolute path to an unencrypted ed25519 private key, mode exactly 0600 and owned by the user running `bench-web`. The front's keypair for the hosts' relay doors; never logged. |
| `hosts` | 1 to 64 hosts, each with a unique `name` (1 to 40 characters of `a-z`, `0-9` and `-`), the host's relay `door` (`ip:port`), its pinned `host_key` (`SHA256:` and 43 base64 characters, as `ssh-keygen -lf` prints) and an optional `issuer_name`, the name the host knows the issuer by, with the same rule as `issuer.name` (default `issuer.name`). |

Host keys are pinned: a host presenting any other key is refused before the front sends it a
request or a token, and the key is never trusted on first use.

On start a workspace front prints `bench-web: workspace <name>: <n> hosts` and
`bench-web: serving on <listen>`. It binds `listen` only, serves plain HTTP there and always takes
the viewer's address from the proxy's `X-Forwarded-For`, as in proxy mode above.
When it stops (`SIGTERM` or `SIGINT`) it ends every viewer's sessions on the hosts, all at once and
for 3 s at most; a session a host did not end in time ends there on its own when idle.

### Pages across hosts

A viewer signs in once, with the workspace issuer; key links (`bench web-login`) stay per host, so
a front has no `/key-login` (404) and its sign-in page gives no hint of one. Each host still
verifies the viewer's ID token and applies its own grants: the front opens the viewer's session on
a host the first time a page needs that host.

| Path | What it serves |
| --- | --- |
| `/` | The bench list of every host, merged. |
| `/h/<host>/k/<key>/…` | A bench page on that host, with a standalone host's tabs (`/changes`, `/timeline`, `/files/…`, `/logs/…`, `/terminal`). |
| `/k/<key>/…` | Searches the hosts in config order and redirects (302) to the same page under `/h/<host>/` on the first host where the viewer sees that key. Otherwise it is the no-access page, the same whether no host has the key or none lets the viewer see it. |
| `/api/benches` | Every host's bench list for the viewer, read in full (at most 20 pages of 100 per host): `{"benches": [{"host": "<host>", "bench": {…}}], "unreachable": ["<host>"], "observed_at": "…"}`. Rows are in config order, then in each host's own order; `bench` is the host's inventory item as it sent it. |
| `/api/h/<host>/…` | The same reads as a standalone host's `/api/…` (`benches`, `host`, `k/<key>/…`), answered by that host. |

A host name that is not in the config gets the no-access page (or a 404 `not_found` reply under
`/api/`), and the front opens no connection for it. Host totals (`/api/h/<host>/host`) come from
each host and appear only to viewers with that host's `host` grant. A bench read without a host,
such as `/api/k/<key>/now` or `/api/host`, is `not_found`.

The list and `/k/<key>` read every host for the viewer. A viewer's concurrent lists and searches
share one such read, and the front runs at most 8 at once across all viewers; the others wait their
turn, so no viewer can fill the hosts' doors for the rest.

### The Terminal tab

`/terminal` on a bench page is the bench's [live terminal](/concepts/live-terminal/): the
writer's output in a read-only terminal (drawn with WebGL, with a DOM fallback; truecolour needs
WebGL). "Pause scrolling" holds the view. A line under it names who watches ("N watching: a, b"),
and a "Watch from your machine" card gives the [`bench attach`](/reference/bench/#bench-attach) command to
copy, `bench attach --remote HOST:PORT --known-hosts FILE --identity FILE <key>`, with the door, the
known_hosts file and the key file left for you to fill in.

The page streams through `POST /v2/web/stream` on the host ([`benchd`](/reference/benchd/#the-stream-route)),
which a front reaches over the relay unchanged. One poller serves all viewers of a bench, a front
streams at most 8 live benches per host, each viewer's own access is re-checked every 10 s (once the last good check is older than 12 s,
nothing more is sent and the stream closes with no message; the browser connects again 3 s later
and that connect is checked anew) and the page is kept alive every 20 s.
The stream ends with a message when the viewer's access ends, the bench is gone, the viewer is signed
out, the host has too many live terminals, or the host has no stream route ("The live terminal is
not available on this host yet. Saved output is under Logs."). The Now panel's last write and live
marker come from the same measurement.

### Unreachable hosts

A host whose door cannot be reached, whose key does not match its pin, or that refuses the viewer's
session or answers off the contract is listed in `unreachable`; the other hosts' benches show as
usual and nothing else about that host is shown. The list and `/k/<key>` read all hosts at once, so
however many hosts are unreachable they wait for one timeout (connect 5 s, request 10 s), besides
any wait for their turn. Sign-in is different: it tries the hosts in config order until one accepts
the viewer's token, so each unreachable host before that one costs up to one timeout. A host that
just failed is not dialled again for 5 s, doubling to 60 s while it keeps failing. A host that comes back after the viewer's
ID token was already sent to it needs a fresh token. When a quiet re-sign-in with the issuer can
start (at most one every 12 minutes), the next page load does one and the host opens again; until
then that host is listed in `unreachable`, `/k/<key>` skips it and the other hosts show as usual.
Only that host's own pages (`/h/<host>/…`) ask the viewer to sign in again, and the list does only
when no other host could be read. A token handed to a host is never lost to a reload:
the call that carries it runs to its end even when the browser leaves.
