---
title: bench-web
description: The web front end's server, its system user and unit, the activation keys that turn it on, and who may read its TLS key.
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
`ReadOnlyPaths=/etc/superbench`. A `web_address` port below 1024 needs a drop-in for the unit
with `CapabilityBoundingSet=CAP_NET_BIND_SERVICE` and `AmbientCapabilities=CAP_NET_BIND_SERVICE`,
and nothing else.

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
| `web_address` | The `ip:port` `bench-web` binds: a specific address, never a wildcard, different from the remote listeners' addresses. A loopback address may serve plain HTTP; any other address needs both TLS files. A public address also needs `remote_access_public`. |
| `web_tls_cert` | Absolute path to the certificate chain (PEM). Set together with `web_tls_key`. |
| `web_tls_key` | Absolute path to the private key (PEM). Set together with `web_tls_cert`. |

Off loopback `bench-web` serves TLS 1.2 or newer only, and with no TLS files it exits non-zero
with the activation message, binding nothing.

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
