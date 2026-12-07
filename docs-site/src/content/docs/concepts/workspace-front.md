---
title: Run a workspace front
description: One bench-web for a workspace's hosts behind one sign-in, reached through each host's SSH door with a relay key. Setting it up, adding a host, the order to roll it out in, and what a front can and cannot do.
status: wet paint
---

A **workspace front** is one `bench-web` that shows the benches of several hosts behind one public
address and one sign-in. Each host keeps deciding every access: it verifies the viewer's own ID
token, applies its own grants and writes its own audit. The front only carries requests. No bench
host faces the internet and no host gets a new listener: the front reaches each host through the
host's existing SSH door, on the fleet (tailnet) listener, with a key the host lists as a
**relay**.

A single host can still serve its own page (`web` in the activation file, see
[bench-web](/reference/bench-web/)). A host can do both at once.

```
browser ──https──► tunnel or proxy ──► bench-web (workspace mode, loopback)
                                          │ ssh, relay key, fleet listener
                        ┌─────────────────┼─────────────────┐
                        ▼                 ▼                 ▼
                   host A door       host B door       host C door
```

## What a front can and cannot do

- **It cannot act on its own.** A relay has no principal and no grant. Every read on a host runs
  under the session of a viewer who signed in, with that host's grants for that viewer, and nothing
  is ever written. A front that is compromised can act only as the viewers who sign in while it is
  compromised, only within each host's grants for them, and only for as long as their sessions last.
- **It never asserts who a viewer is.** It passes the viewer's ID token to each host, which checks
  the signature, issuer, audience, nonce and lifetime itself. Each host sees each token at most once.
- **It holds no secrets of the hosts.** Bench files the host hides (such as `.env`) are hidden from
  the front as from anyone; the front keeps no refresh tokens and no bench content.
- **It has no inbound port.** It listens on loopback only; a tunnel or a reverse proxy on the same
  machine publishes it. Its outbound traffic is the issuer's token endpoint and the hosts' doors.
- **One listed key, revocable at once.** Its relay key is generated where the front runs and never
  leaves that machine. Removing the relay entry on a host and reloading the policy closes the front's
  connections there within a second.
- **Hosts are pinned.** The front knows each host's door key in advance and refuses any other key,
  before it sends a request or a token.

- **It streams the live terminal, and nothing more.** The Terminal tab asks each host for the bench's
  [mirrored output](/concepts/live-terminal/) under the viewer's own session. The front runs one
  poller for each watched bench and fans it out to the viewers, for at most 8 live benches per host.
  It re-checks each viewer's own access every 10 s and sends nothing more to a viewer whose last good
  check is older than 12 s. The stream travels the relay unchanged. A host without the stream route
  shows "The live terminal is not available on this host yet. Saved output is under Logs."

The host-side rules (the relay entry, its limits, revocation and audit) are under
[Workspace fronts in Remote access](/concepts/remote-access/#workspace-fronts).

## Before you start

- **Every host runs a release with relays** (state schema 35). A `benchd` without them refuses a
  policy holding a relay entry, so upgrade the host first.
- **Each host has remote access, listed keys and OIDC on** (`remote_access`, `remote_watchers`,
  `remote_keys`, `remote_oidc`) with the issuer viewers will sign in with. See
  [Remote access](/concepts/remote-access/).
- **The issuer has a client for the front**: public (no secret), the authorization code flow with
  PKCE (`S256`), redirect URI `<public_url>/callback`, scope `openid`. Its ID token's `aud` must be
  that client id, and must not also hold the host's `audience`.
- **The issuer's ID tokens live no longer than each host's `max_token_seconds`** (60 to 3600,
  default 900). A host refuses a longer-lived token, and the host logs
  `web: sign-in refused: <issuer> lifetime`. Shorten the issuer's ID token lifetime, or raise
  `max_token_seconds` on the hosts, up to 3600.
- **The machine that runs the front** is on the fleet network, so it can reach each host's fleet
  listener, and can reach the issuer over https.

## Set up the front

1. **An unprivileged user of its own.** `bench-web` refuses to run as root or as the `superbench`
   user. Give the front an account of its own, in the group `superbench-web` (the group that may read
   the config), with nothing else to read. A rootless container under that account is a good fit:
   a read-only root, every capability dropped and no new privileges.
2. **The relay key**, generated as that user, unencrypted ed25519, mode 0600:

   ```sh
   ssh-keygen -t ed25519 -N '' -C 'relay:<workspace>' -f /var/lib/superbench-web/relay_key
   ```

   The public half (`relay_key.pub`) is what each host lists. The private half never leaves.
3. **The config** `/etc/superbench-web/workspace.json`, owned by `root`, group `superbench-web`,
   mode 0640. Every field is described in [Workspace mode](/reference/bench-web/#workspace-mode):

   ```json
   {
     "workspace": "acme",
     "public_url": "https://bench.example.com",
     "listen": "[::1]:8480",
     "issuer": {
       "name": "idp",
       "issuer": "https://id.example.com",
       "client_id": "bench-front-acme",
       "authorization_endpoint": "https://id.example.com/authorize",
       "token_endpoint": "https://id.example.com/token"
     },
     "relay_key": "/var/lib/superbench-web/relay_key",
     "hosts": [
       {"name": "b1", "door": "[fd7a:115c::5]:2222", "host_key": "SHA256:<43 characters>"}
     ]
   }
   ```

   `hosts` holds 1 to 64 hosts; the next section says where each value comes from.
4. **Publish it.** Point a tunnel or a reverse proxy at `listen`, on the same machine (or in the
   same network namespace): the front trusts the client address in `X-Forwarded-For` only from a
   loopback peer. Configure the proxy to append the client address.
5. **Start it** and check: it prints `bench-web: workspace <name>: <n> hosts` and
   `bench-web: serving on <listen>`, and `GET <public_url>/healthz` answers `200 ok`. Without a
   session, `<public_url>/` redirects to `/signin`.

Restarting the front signs every viewer out of it: host sessions are held in its memory only.

## Add a host

On the host (as an operator):

1. Upgrade it to a release with relays, if it is not on one.
2. Add the front's relay entry to the `keys` array of `/etc/superbench/remote-policy.json`, named
   after the workspace:

   ```json
   {"kind": "relay", "name": "acme", "public_key": "ssh-ed25519 AAAA... relay:acme"}
   ```

3. Add the front's client id to the issuer's `web_client_ids`, after the host's own page if it has
   one, with the issuer's `authorization_endpoint` and `token_endpoint`. See
   [`web_client_ids`](/concepts/remote-access/#web_client_ids).
4. Turn on `"web_relay": true` in the activation file and restart `benchd` if it was off; otherwise
   `bench workspace remote-policy --socket /run/superbench/benchd.sock reload` is enough.
5. Read the host's door address and key fingerprint for the front: `bench workspace remote-status`
   prints `address` and `host_key_fingerprint`.

On the front:

6. Add the host to `hosts`: `{"name": "b1", "door": "<fleet address>:<port>", "host_key":
   "SHA256:…"}`. If the host knows the issuer by another name, set `issuer_name`.
7. Restart the front.

Viewers see the host's benches as soon as their grants on that host cover them. A grant comes from
the host's operator (`bench workspace remote-grant`) or from the host's issuer rules; a viewer with
none sees an empty list, never an error.

## Roll out in this order

1. Upgrade every host to a release with relays.
2. Register the front's client with the issuer.
3. On each host: the relay entry, the client id in `web_client_ids`, `web_relay`.
4. Set up and start the front with those hosts.
5. Sign in, then give grants.

Adding a relay entry before the upgrade makes the older `benchd` refuse the whole policy file; it
keeps the policy it was running, but the change does not take.

## Check it

- `GET <public_url>/healthz` is `200 ok`.
- On each host, `bench workspace remote-policy --socket /run/superbench/benchd.sock show` lists the
  relay under `relays` by name and fingerprint, and `bench workspace remote-status` lists the
  front's open connection under `relay_connections` and each signed-in viewer under `web_sessions`
  with `via` `relay:<workspace>`.
- Every connection is audited in `remote_relay_connections` on the host.

## Remove a host or the front

- **Cut a front off a host:** remove its relay entry and reload the policy. Its connections close at
  once (`revoked`) and the front lists that host as unreachable; the other hosts keep working.
- **Remove a host from a front:** delete it from `hosts` and restart the front.
- **Retire a front:** remove its relay entry on every host, remove its client id from
  `web_client_ids`, and delete its client at the issuer.

## When something is wrong

| What you see | Why |
| --- | --- |
| The sign-in page says the sign-in was not accepted; the host logs `web: sign-in refused: <issuer> lifetime` | The issuer's ID tokens live longer than the host's `max_token_seconds`. |
| The host logs `web: sign-in refused: <issuer> audience` | The token's `aud` is not in `web_client_ids`, or also holds the host's `audience`. |
| A host's row says it is unreachable | The door cannot be reached from the front, its key does not match `host_key`, the relay entry is missing or `web_relay` is off. A failed host is retried after 5 s, backing off to 60 s. |
| The list is empty | The viewer has no grant on any listed host. |
| The front exits with `bench-web: workspace config: <reason>` | The config file, its owner or mode, or the relay key's mode or owner. |
