# Remote Bench Access, Milestone 4 Implementation Plan: the operator key list

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The operator lists a client's SSH public key in benchd's root-owned remote policy file, with a principal and what it may do. From any machine that reaches the fleet listener, with no access to benchd's socket, that key asks benchd's SSH door for a short-lived certificate for one bench: `ssh -i KEY credential@HOST read|write WORKSPACE`. It then looks (read, 15 minutes) or works (write, 30 minutes, only while the bench's lease is held for its principal) with stock OpenSSH. When the operator edits the list and reloads it, whatever the list no longer allows is cut within 2 s.

**Architecture:**
- **SuperBench (producer; the only product with code in M4).**
  - `remote-policy.json` gains an optional `keys` array. Each entry has a name, a principal, an authorized-key line and up to 32 grants (`read`/`write` on `bench:<id>` or `label:k=v`).
  - A new default-off switch, `remote_keys`, turns the key list on.
  - Key-list grants are made in memory from the file, with deterministic IDs, and put in M3's grant cache. They are never written to `remote_grants`, so M4 has **no schema change**. They go through the one grant check, `remotegrant.Grant.Covers`.
  - The SSH door accepts plain public-key authentication for exactly one user, `credential`, and only for listed keys. On such a connection, benchd answers a single `exec` request in-process and certifies the key that authenticated. It never starts a session, a helper or a shell.
  - A key-list writer certificate carries its grant ID and principal in the lease extension. On every connection, every channel and the 1-second sweep, admission re-checks that grant and that `Lease.Holder` equals the principal.
  - A new operator-only socket route, `/v2/remote/policy`, shows the policy and reloads it without a restart. A reload swaps the coordinators and the key list at once.
  - `bench workspace remote-credential --remote` wraps the stock `ssh` client.
- **treaty** pins the door command and reply, the policy route and the `keys` feature.
- **AgentPod: no change.** The suite keeps asking through the node's socket (M2, M3). The M3 node already ignores feature strings it does not know (`TestRemoteFeaturesKeepsUnknown` already lists `keys`), and it calls none of the new routes.

**Tech Stack:** SuperBench: Go 1.26.4 (stdlib, `golang.org/x/crypto/ssh` as pinned by M1, still only in `remoteca` and `remotessh`), SQLite state (`modernc.org/sqlite`), stock OpenSSH client in tests, Astro docs site. treaty: JSON Schema 2020-12, bun.

**Spec:** SuperBench `docs/superpowers/specs/2026-11-24-remote-bench-access-design.md` (origin/main). Read "Operator decisions (2026-11-24)" first (the key list, "Both feed one grant check; neither bypasses leases", and the grants paragraph). Then read §1 (the door, certificate-only), §2 (writer certificate, renewal, re-check on every connection), §4 ("remotely through a small authenticated `bench remote-credential` request"), §7, §8, and decisions 4, 5, 6 and 7. What M1–M3 built:
- the M1 plan, `docs/superpowers/plans/2026-11-24-remote-bench-access-m1.md`;
- the M2 plan, at `git show 16ae7da:docs/superpowers/plans/2026-11-25-remote-bench-access-m2.md`;
- the M3 plan, `docs/superpowers/plans/2026-11-29-remote-bench-access-m3.md`, with its Rulings 3–12 and F1–F28;
- `docs-site/src/content/docs/concepts/remote-access.md`.

**Supersession:** subject to Open question 1, the Operator decisions ("SSH public-key auth on a dedicated `credential` user") supersede §1's "Only certificate authentication … no plain public keys" for the user `credential` only. Every other user stays certificate-only, exactly as in M1.

## Operator answers (2026-11-30)

Both recommendations accepted by the operator on 2026-11-30.

1. **Plain public keys on the SSH door for the `credential` user.** The spec offers two ways for a listed key to prove itself: "SSH public-key auth on a dedicated `credential` user, or a signed request over the socket's remote counterpart". It also says in §1 that the door takes certificates only. **Recommended:** SSH public-key auth on user `credential`, on the existing fleet listener. Only listed keys are accepted. Such a connection carries one `exec` request answered inside benchd, never a session, PTY, SFTP or forward, and benchd certifies only the key that authenticated. Why: stock `ssh` is then the whole client (goal 5), no second listener or signing format is added, and proof of possession is the SSH handshake itself. Cost if wrong: Tasks 5–7 change to a signed-request route.
2. **Production posture after the check.** **Recommended:** leave `remote_keys` on on the production bench host, with one entry: the operator's laptop key, identity only (`"grants": []`). Grant access per bench with expiring socket grants (`remote-grant add … --expires 8h`). Why: nothing standing is reachable, and access stays one command away. Cost if wrong: Task 13 Step 6 turns `remote_keys` off and removes the entry instead.

## Global Constraints

**Charter and scope**
- The dependency points suite → SuperBench only. SuperBench enforces every guarantee itself: key check, grant check, lease and holder check, expiry and cuts. CI proves standalone use: no suite product is installed or contacted. With `remote_keys` off, the `credential` user is refused at authentication, the `keys` array is never read for access, and no new code path runs (spec §8).
- M4 is the key list only. OIDC (M5) and the public listener with per-source rate limits (M6) are **not** built. `issuers` stays an unknown policy key, and `remote_access_public` stays an unknown activation key; both are refused.
- Neither path bypasses leases (Operator decisions). A key-list `write` needs the bench's lease held with `Holder` equal to the key's principal. The remote caller never acquires, releases or sees a lease or its token. Lease operations stay on the socket.
- A lease token, a private key or any secret never appears in a certificate, log line, audit row, reply or the policy file. Public keys, fingerprints, principals and grant IDs are public.
- One grant check (M3 global constraint): key-list grants are `remotegrant.Grant` values matched only by `Grant.Covers`.

**SuperBench code shape**
- Package cap 4,000 lines **including tests**, file cap 1,000 (`internal/architecture/architecture_test.go`). Totals at M3 head `da22786` are below; re-measure at the start of Task 1, because M3 Tasks 11–13 may still add lines.

  | Package | Lines | M4 budget |
  | --- | --- | --- |
  | `cmd/bench` | 4000 | **net 0**: edit the usage string in place, no new line |
  | `internal/remotessh` | 3374 | ≤ 3800 |
  | `internal/remoteaccess` | 3094 | ≤ 3900 |
  | `internal/protocolv2` | 3628 | +2 |
  | `internal/remotestate` | 2353 | ≤ 3200 |
  | `internal/remoteca` | 1516 | ≤ 1800 |
  | `internal/remoteapi` | 1375 | ≤ 2100 |
  | `internal/activation` | 1193 | ≤ 1260 |
  | `internal/remoteproto` | 731 | ≤ 1150 |
  | `internal/remotegrant` | 706 | ≤ 1000 |
  | `internal/remotepolicy` | 468 | ≤ 1150 |
  | `internal/remotecli` | 459 | ≤ 850 |
  | `internal/benchlabels` | 165 | ≤ 260 |

  Run `wc -l <pkg>/*.go | tail -1` for each package a task touches, one package per command.
- No new external import. `golang.org/x/crypto/ssh` stays in `internal/remoteca` and `internal/remotessh` only.
- **One source per rule (M3 F14):**
  - principal syntax is `benchlabels.ValidPrincipal`;
  - scope syntax moves to `benchlabels.ParseScope`, which `remotegrant` aliases;
  - client-key acceptance is `remoteca.ClientKey`, used by the policy parser and by issuance;
  - the lease-holder pattern is `protocolv2.HolderPattern`, with one parity test for the copy `remotepolicy` needs;
  - grant matching is `Grant.Covers`.
- **No payload change.** M4 adds no session-frame field and no payload environment variable. If a task finds it must add one, it adds it to PID 1's `fixedTarget` allowlist (`internal/payloadexec/pidns_linux.go`) in the same commit and reports it (M3 Task 6 lesson).
- **Fences run whatever the outcome (M3 T8-2).** In `KeyWriterGrant`, once a scope is created, any later failure fences it before returning, as `Grant` already does. A reload that removes coverage relies on the 1-second sweep, which closes and `CloseWatch`es every refused connection, whichever check refused it.
- **Privileged fixtures** build bench repositories the way bootstrap does: git as root, a gitfile admin directory, then `chown` (M3 Task 6 lesson).
- **Time format (M3 F22):** every new time field is RFC 3339 UTC to whole seconds (`2026-11-30T12:00:00Z`). A key-list grant never expires, and its `grant_expires_at` is `""`.

**Process**
- Base: `feat/remote-access-m4` from `origin/main` after the M3 SuperBench PR has merged. If M3 has not merged when Task 1 starts, stack on `feat/remote-access-m3`. Before retargeting, list `main..HEAD` and confirm that only M4 commits remain.
- One PR per repo:
  - SuperBench `feat/remote-access-m4` on forge (`tea -l forge`);
  - treaty `superbench/remote-keys` on forge.
  - AgentPod: none.
- One commit per task, style `area: summary`. Check the PR is still open before every push (skill `pr-state`).
- Before every push:
  - SuperBench: `python3 scripts/check-ci.py`, plus `cd docs-site && npm ci --no-audit --no-fund && npm run build` when docs change.
  - treaty: `bun run check`.
- Merge order: SuperBench, then treaty (+ release).
- Shipped code and docs never name a local host, agent or team. The product word is "workspace". SuperBench docs pass `docs-site/scripts/honesty.mjs`. Names in test fixtures are fine.
- **Staging hygiene:**
  - Every file, directory, container, key and policy entry an agent makes on the staging host starts with `claude-sbm4-`, including the state backup (`/var/backups/claude-sbm4-backup-<timestamp>`).
  - Record each name when you make it. Remove only your own, by that exact recorded name, never by glob.
  - Never touch the shared Go cache volume's contents, and never another session's `/var/tmp` entries.
  - Check `df -h /` for ≥ 2 GiB free before the builds and runs in Tasks 6, 9 and 12.
- **Upgrades:** M4 adds no schema, so there is no `bench migrate` (state stays at 32). **Rollback hazard:** v0.0.4 refuses both the activation key `remote_keys` and the policy key `keys`, so benchd with watchers on would not start. A rollback first removes both, then installs the v0.0.4 binaries.
- **Releases:**
  - Only the operator pushes `v*` tags, and the guard asks before each.
  - A SuperBench tag only publishes binaries. The production install is the documented manual upgrade, operator-approved for this goal.
  - A treaty tag publishes npm.
  - Next versions: SuperBench `v0.0.5` and treaty `v0.0.24` (M3 ships `v0.0.4` and `v0.0.23`); AgentPod has no release. Re-read `git tag --sort=-v:refname | head -1` in each repo at release time.

## Review Focus

1. **The client has a certificate beside its key.** `id-cert.pub` from an earlier request sits beside `id`, and is possibly expired. OpenSSH offers it first when connecting as `credential`. The door refuses the certificate offer, accepts the plain key in the same connection, and renewal works. Test: Task 6 `TestCredentialRenewWithCertificateBesideKey` (stock OpenSSH).
2. **A listed key tries to get more than a credential from the `credential` user:**
   - `ssh credential@…` with no command, or `-t`;
   - `-s sftp`;
   - `-L`, `-R`, `-D` and agent forwarding;
   - `SendEnv`;
   - a second `exec`, or a second session channel;
   - a command over 512 bytes;
   - a connection held idle past 30 s.

   Each is refused or closed, the launcher is never called, and no session row is written. Tests: Task 6 `TestCredentialUserNeverLaunches`, `TestCredentialConnectionTimesOut`.
3. **The operator removes a key, rotates its public key, or drops one of its grants, then reloads**, while that key has a live watcher, a live writer and an idle `ssh -N` open. All three close within 2 s, and the same certificate is refused afterwards. Connections of unchanged keys and socket-issued writers stay up. Tests: Task 6 `TestReloadCutsRemovedKeySessions`, `TestReloadKeepsUnchangedKeys`; Task 2 `TestKeyListGrantIDChangesWithFingerprint`.
4. **The lease does not stay with the key's principal.** Write is refused `not_holder` when the lease is held by another holder, is released, or was taken after the certificate. A key-list writer certificate issued before a release, `stop` or `renew_admin` is refused afterwards. Tests: Task 3 `TestKeyWriterGrantNeedsHolder`, `TestKeyWriterClaimsRefusedAfterRelease`; Task 6 `TestKeyWriterCutOnRelease`.
5. **A reload meets a bad file.** It refuses with the parser's reason and keeps the running policy, and existing sessions are unaffected. Bad files include:
   - malformed JSON;
   - a duplicate fingerprint or name;
   - a certificate line, an `ssh-rsa` key or a small-order ed25519 key;
   - a write grant whose principal is not a valid holder;
   - `issuers`;
   - a group-writable file.

   Tests: Task 1 `TestPolicyKeyRefusals`; Task 4 `TestReloadRefusalKeepsPolicy`.

---

## Rulings

Each is the planner's call where the design leaves a choice; the operator can overturn any of them. Open questions 1 and 2 are above.

1. **Switch:** activation `remote_keys` (bool, default false) requires `remote_access`.
   - benchd reads the policy file when `remote_watchers` **or** `remote_keys` is on, and only then (this extends M3 F8).
   - Key-list `read` also needs `remote_watchers`, since read certificates exist only then. With it off, a read request answers `watchers_off`.
   - `keys` in the file with `remote_keys` off is parsed (a malformed entry still refuses start) but never consulted.
   — Why: an explicit, default-off switch, as for watchers. The operator can stage the list before turning it on. — Cost if wrong: one more switch in the pilot guide.
2. **Key list format** (`keys`, optional, 0–128 entries), one entry:

   ```json
   {"name":"alice-laptop","principal":"alice","public_key":"ssh-ed25519 AAAA… comment","grants":[{"mode":"read","scope":"label:board=brd_1"},{"mode":"write","scope":"bench:<32 hex>"}]}
   ```

   - `name` matches `^[a-z][a-z0-9-]{0,31}$` and is unique.
   - `principal` passes `benchlabels.ValidPrincipal`.
   - `public_key` must be accepted by `remoteca.ClientKey`: ed25519 or ECDSA P-256, no options, not a certificate, not small-order. It is stored without its comment, and its fingerprint is unique in the list.
   - `grants` is optional, with 0–32 entries and no duplicate (mode, scope). `mode` is `read` or `write`; `scope` passes `benchlabels.ParseScope`.
   - A key with any `write` grant needs a principal that also matches `protocolv2.HolderPattern`.
   - Exact keys only; unknown, duplicate or null keys are refused.
   - `MaxPolicy` stays 64 KiB.

   — Why: the decision says "each entry names a principal and what it may do". 128 entries fit in 64 KiB. — Cost if wrong: a larger list needs a cap change.
3. **Certify only the authenticating key.** A door request carries no public key. benchd signs the key that authenticated the connection. — Why: the SSH handshake proved possession of exactly that key, so nothing unproven is ever certified. — Cost if wrong: a client wanting a separate session key uses a second listed key.
4. **Key-list grants live in memory.**
   - `remotegrant.KeyListGrants(p, now)` makes one `Grant` per entry grant:
     - `ID` = the first 32 hex of `sha256("superbench.keylist-grant.v1" ‖ 0 ‖ name ‖ 0 ‖ fingerprint ‖ 0 ‖ principal ‖ 0 ‖ mode ‖ 0 ‖ scope)`;
     - `CreatedBy` = `keylist:<name>`;
     - no expiry.
   - They are put in the cache at start and on reload (`Cache.ReplaceKeyList`), and never written to `remote_grants`.
   - They never appear in `/v2/remote/grants` replies and cannot be removed there (`403`). `policy_show` lists them.

   — Why: the file is the source of truth, there is no migration, and M3's grant wire (mode `read`, operator or coordinator creators) stays unchanged for the AgentPod node. An unchanged entry keeps its IDs across reloads and restarts, and any change to name, key, principal, mode or scope gives new IDs, so old certificates fail. — Cost if wrong: an audit row's `grant_id` for a deleted entry resolves to nothing, but its `fingerprint` still names the key.
5. **Which grants a key may use.** A key's `Caller` is `{Key: name, Principal}`. It may use its own entry's grants and any operator socket grant for its principal (`remotegrant.ByOperator`). It may not use coordinator grants. A key never adds or removes grants. — Why: "both feed one grant check", and an operator can grant a listed person a bench live with `remote-grant add` (expiring, no reload). The hub's grants stay the hub's. — Cost if wrong: an operator who wants identity-only keys simply adds no grants.
6. **Write over the key list.**
   - Socket grants stay read-only (M3), so write comes only from the file.
   - `KeyWriterGrant` admits a write when:
     - the bench is grantable as for M1's `Grant`;
     - `Lease.Holder == principal`, compared in place of the token;
     - an owned `write` grant `Covers` the bench.

     It then records or reuses the lease's remote execution exactly as `Grant` does.
   - The certificate is 30 minutes. Its lease extension gains two trailing fields: `v1 write <lease> <generation> <execution> <grant id> <principal>`.
   - Admission of such claims also requires that grant cached and covering, and the holder still equal. Socket writer certificates (5 fields) are unchanged.
   — Why: "a write grant still needs the bench's lease to be held for that holder". A removed key must stop writing at the next sweep, not after 30 minutes. — Cost if wrong: an old v0.0.4 benchd refuses 7-field certificates (it fails closed).
7. **Reload.**
   - Operator-only `policy_reload` re-reads the whole file with `activation.ReadFixed`. On success it stores the new policy, coordinators included, in `remotepolicy.Live`, then replaces the key-list grants in the cache, under the grant write lock.
   - A failure leaves the running policy untouched.
   - Activation switches are not reloadable.
   - What the new policy no longer covers is cut by the 1-second sweep. A removed key's watcher leftovers die with its watch scope (`CloseWatch`). Its writer leftovers live in the lease's remote execution until the lease is released or stopped, as for any writer (M1).
   — Why: editing the list must not restart benchd, which would cut every writer on the host (M3 Ruling 6 cost). — Cost if wrong: none beyond the route.
8. **The `credential` connection.**
   - Limits: at most 8 at once, counted inside `MaxConnections`, and 30 s from handshake to close.
   - One `session` channel and one `exec` request; the command is at most 512 bytes.
   - Every other channel type, request and global request is refused.
   - The reply is the M1 envelope (`operation` `key_credential`) on stdout, then `exit-status` 0 on success or 1 on refusal, then close.
   - Command grammar, exactly: `read <workspace key>` or `write <workspace key>`, one ASCII space, the key matching `remoteproto`'s key pattern, nothing else.
   — Why: plain tools can drive it: `ssh … read KEY | jq -r .result.certificate > KEY-cert.pub`. — Cost if wrong: the grammar is versioned by the reply's envelope version only.
9. **Refusal codes:**
   - door: `invalid_request`, `forbidden` (no covering grant), `workspace_not_found`, `conflict` (not watchable or not grantable), `not_holder`, `watchers_off`, `unavailable`;
   - policy route: `404 policy_off` (neither switch on), `400 invalid_policy` (message `remote policy refused: <parser reason>`), `403 forbidden` (not an operator, or a coordinator uid).
   — Why: M3 F3, a switch problem never masks a missing bench. — Cost if wrong: none.
10. **CLI:** `bench workspace remote-credential --remote HOST:PORT --identity FILE --known-hosts FILE [--mode read|write] [--certificate-out FILE] KEY` runs the stock `ssh` with a fixed argv:
    ```
    ssh -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=<file> -i <identity> -p <port> -l credential <host> -- <mode> <key>
    ```
    - It parses the reply strictly and writes the certificate to `<identity>-cert.pub` (0644) unless `--certificate-out` says otherwise.
    - It prints the result JSON.
    - Without `--remote` the M1 socket path is unchanged.
    — Why: the spec names `bench remote-credential`. Shelling out keeps passphrases, ssh-agent and the operator's own ssh config, and adds no SSH client code. — Cost if wrong: the CLI needs `ssh` on PATH (documented); stock `ssh` alone works too.
11. **Status:** `features` gains `"keys"` when `remote_keys` is on (sorted: `keys`, `labels`, `watchers`). — Why: M3 F6 left room for it. — Cost if wrong: none.
12. **Audit:** a door certificate row has these fields:
    - `fingerprint`: the listed key's;
    - `principal`, `grant_id` and `mode`;
    - for write, also the lease ID, generation, execution and `holder`.

    It uses existing schema 32 columns only. benchd logs one line per door issue: mode, workspace key, principal and fingerprint; never the certificate. — Why: spec §7 "who". — Cost if wrong: none.
13. **No per-source rate limit in M4.** Failed authentications on the fleet listener stay bounded by M1's `MaxAuthTries`, `maxKeyOffers` and `MaxUnauthenticated`. — Why: rate limits belong to the public listener (M6). — Cost if wrong: the fleet listener is tailnet-only by configuration.

---

## File structure (SuperBench)

| Path | Responsibility | Edges |
| --- | --- | --- |
| `internal/benchlabels/scope.go` (new) | `Scope`, `ParseScope` (moved from `remotegrant`) | none |
| `internal/activation` | `RemoteKeys`, key `remote_keys` | unchanged |
| `internal/protocolv2/validate.go` | exports `HolderPattern` | unchanged |
| `internal/remotepolicy` | `keys` parsing, `Key`, `KeyGrant`, `ByFingerprint`, `ByKeyName`, `Live` | + `internal/remoteca` |
| `internal/remoteca` | `ClientKey`; the 7-field writer extension | unchanged |
| `internal/remotegrant` | `KeyListCreator`, `KeyListGrants`, `ByOperator`, `FromKeyList`, `Cache.ReplaceKeyList`; `Scope` aliases | unchanged |
| `internal/remotestate` | `Caller.Key/Principal`, `Lookup`, `KeyWriterGrant`, key-writer admission, `ReloadPolicy`, `Policy *remotepolicy.Live`, `Keys` | unchanged |
| `internal/remoteproto` | door command and reply, policy request and summary | unchanged |
| `internal/remoteapi` | `door.go` (`Answer`), `policy.go` (route), shared issuance helpers, `keys` feature | + `internal/remotepolicy` |
| `internal/remotessh/credential.go` (new) | the `credential` user: auth, limits, one exec | + `internal/remoteproto` |
| `internal/remoteaccess` | loads the policy for either switch, wires the door, the reload and the cache | unchanged |
| `internal/client`, `internal/remotecli` | `client.Policy`; `remote-policy`; `remote-credential --remote` | unchanged |
| `scripts/test-remote-keys.py` (new) | key-list drill against its own throwaway benchd | — |

## Which tests need what

| Lane | Runs | Tests |
| --- | --- | --- |
| Ordinary CI (`check / check`, unprivileged Linux) | every PR | Tasks 1–7, fuzz seeds, stock OpenSSH door tests (`ssh` required; missing fails when `CI=true`), off-state tests. Standalone: no suite product. |
| Privileged (`check / privileged-identity`, root on the staging host) | protected `main` pushes; by hand before merging Task 6 | Task 6 `TestInstalledKeyListSessions` (tag `serviceidentityfixture`), added to `scripts/check-identity-ci.py` `TESTS` with its markers. |
| Throwaway-instance drill (staging host) | Task 9, Task 12 | `scripts/test-remote-keys.py`: its own benchd with state, data, socket, port, unit and policy all named `claude-sbm4-drill-*`. It never restarts or reconfigures the shared staging benchd. Output, with placeholders, goes to `docs/remote-keys-output.txt`. |

---

### Task 1: The `remote_keys` switch and the key list in the policy file (SuperBench)

**Files:**
- Create: `internal/benchlabels/scope.go`, `internal/benchlabels/scope_test.go`, `internal/remotepolicy/keys.go`, `internal/remotepolicy/live.go`, `internal/remotepolicy/keys_test.go`, `internal/activation/keys_test.go`.
- Modify:
  - `internal/activation/activation.go`: `RemoteKeys`, key `remote_keys`, `Check`, `String`, `Enabled`.
  - `internal/remotegrant/grant.go`: `type Scope = benchlabels.Scope`; `ParseScope` wraps `benchlabels.ParseScope` and keeps returning `ErrGrant`.
  - `internal/protocolv2/validate.go`: `const HolderPattern = …`, with `holderPattern` built from it (+2 lines max).
  - `internal/remotepolicy/policy.go`: `keys` in `Parse`.
  - `internal/remotepolicy/fuzz_test.go`: seeds with keys.
  - `internal/remoteca/keys.go`: `ClientKey`.
  - The architecture edge `"internal/remotepolicy": {"internal/activation", "internal/benchlabels", "internal/remoteca"}`.

**Interfaces:**
- Produces:
  ```go
  // activation
  // Switches.RemoteKeys; String() appends " remote_keys=%t"; Check refuses "remote_keys requires remote_access".
  // benchlabels
  type Scope struct{ BenchID string; Label Selector } // exactly one set; Label.Value never "*"
  var ErrScope error
  func ParseScope(s string) (Scope, error) // "bench:<32 hex>" | "label:<k>=<v>"
  func (s Scope) String() string
  // protocolv2
  const HolderPattern = `^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,199}$`
  // remoteca
  func ClientKey(line string) (authorized, fingerprint string, err error) // parseClientKey; authorized = "type base64", no comment
  // remotepolicy
  const MaxKeys, MaxKeyGrants = 128, 32
  type KeyGrant struct{ Mode string; Scope benchlabels.Scope } // Mode "read" | "write"
  type Key struct{ Name, Principal, PublicKey, Fingerprint string; Grants []KeyGrant }
  // Policy gains Keys []Key
  func (p Policy) ByFingerprint(fp string) (Key, bool)
  func (p Policy) ByKeyName(name string) (Key, bool)
  type Live struct{ /* atomic.Pointer[Policy] */ }
  func NewLive(p Policy) *Live
  func (l *Live) Load() Policy // a nil *Live loads the zero Policy
  func (l *Live) Store(p Policy)
  ```
- `remotepolicy` keeps a private copy of the holder regexp (it may not import `protocolv2`), pinned by a parity test.

- [ ] **Step 1: Write the failing tests**

```go
func TestRemoteKeysParses(t *testing.T)              // remote_access + fresh_payload + address + remote_keys -> RemoteKeys; String() ends " remote_keys=true"
func TestRemoteKeysRequiresRemoteAccess(t *testing.T)
func TestDefaultsKeepKeysOff(t *testing.T)
func TestParseScopeMoved(t *testing.T)               // benchlabels: same accept/refuse table as remotegrant's TestParseScope; remotegrant.ParseScope still returns ErrGrant
func TestClientKey(t *testing.T)                     // ed25519 line with comment -> authorized without comment, fingerprint == Fingerprint(line); ssh-rsa, cert line, options -> ErrKey
func TestPolicyKeysParse(t *testing.T)               // one key with grants read label:board=b1 and write bench:<hex> -> Keys[0] fields; PublicKey has no comment; ByFingerprint and ByKeyName find it
func TestPolicyKeysOptional(t *testing.T)            // M3 file without keys -> Keys nil; "keys":[] -> empty
func TestPolicyKeyRefusals(t *testing.T)             // Review Focus 5, each its own case -> ErrPolicy:
//   duplicate name; duplicate fingerprint (same key, two comments); "Alice"; bad principal "a b";
//   ssh-rsa; certificate line; small-order ed25519 (remoteca test vector); key with options;
//   129 keys; 33 grants; duplicate (mode, scope); mode "admin"; scope "label:card=*";
//   write grant with principal "alice@example.com" (not a holder); unknown entry key; "issuers":[]
func TestHolderPatternParity(t *testing.T)           // remotepolicy's copy == protocolv2.HolderPattern (put the test on whichever side the architecture test lets import the other)
func TestLiveSwap(t *testing.T)                      // nil Live -> zero; Store then Load returns the new policy; -race with concurrent Load
func FuzzParsePolicy(f *testing.F)                   // existing target, seeded with a keys file
```

- [ ] **Step 2:** Run `go test ./internal/activation ./internal/benchlabels ./internal/remotepolicy ./internal/remoteca ./internal/remotegrant -run 'Keys|Scope|ClientKey|Holder|Live|Policy' -v`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement** the signatures above. `Parse` reads `keys` with the existing `decoder.object`/`array` helpers.
- [ ] **Step 4:** Run `go test -race ./internal/activation ./internal/benchlabels ./internal/protocolv2 ./internal/remotepolicy ./internal/remoteca ./internal/remotegrant ./internal/architecture` and `go test ./internal/remotepolicy -run '^$' -fuzz FuzzParsePolicy -fuzztime 60s` (local only). Then run `wc -l` for each touched package. Expected: PASS, no crashers; `protocolv2` ≤ 3630, every other package within its budget.
- [ ] **Step 5: Commit** `git commit -m "policy: the operator key list and the remote_keys switch"`

---

### Task 2: Key-list grants in the grant cache (SuperBench)

**Files:**
- Create: `internal/remotegrant/keylist.go`, `internal/remotegrant/keylist_test.go`, `internal/remotestate/keys.go`, `internal/remotestate/keys_test.go`.
- Modify:
  - `internal/remotegrant/grant.go`: `validCreator` accepts `keylist:<name>`.
  - `internal/remotegrant/cache.go`: `ReplaceKeyList`.
  - `internal/remotestate/grant.go`: `Manager.Policy` becomes `*remotepolicy.Live`; add `Manager.Keys bool`.
  - `internal/remotestate/grants.go`: `Caller`, `owns`, `AddGrant`, `RemoveGrant`, `ListGrants`.
  - `internal/remotestate/watch.go`: `watched` and `WatchGrant` read the policy through `m.policy()`.
  - Every test fixture that sets `Manager.Policy`.
  - `internal/remoteaccess/access.go`: `NewLive` (the minimum to compile; Task 6 wires the rest).

**Interfaces:**
- Consumes: `remotepolicy.Key`, `Live` (Task 1).
- Produces:
  ```go
  // remotegrant
  func KeyListCreator(name string) string               // "keylist:" + name
  func KeyListGrants(p remotepolicy.Policy, now time.Time) []Grant // Ruling 4 IDs; CreatedAt = now (whole second); ExpiresAt zero
  func (g Grant) FromKeyList() bool
  func ByOperator(g Grant) bool                          // CreatedBy is a canonical "operator:<uid>"
  func (c *Cache) ReplaceKeyList(gs []Grant)             // one lock: drop every FromKeyList grant, put gs
  // remotestate
  type Caller struct { UID uint32; Coordinator, Key, Principal string } // Key = key-list entry name
  func (m Manager) policy() remotepolicy.Policy           // m.Policy.Load()
  func (m Manager) Lookup(fingerprint string) (Caller, bool) // m.Keys && policy().ByFingerprint -> Caller{Key, Principal}
  ```
- Rules:
  - A key caller `owns` its own `keylist:<name>` grants and every `ByOperator` grant; never coordinator grants, never other keys' grants.
  - `AddGrant` by a key caller → `ErrForbidden`.
  - `RemoveGrant` of a cached `FromKeyList` ID → `ErrForbidden` for every caller, with no DB write.
  - `ListGrants` never returns `FromKeyList` grants (Ruling 4).
  - `Covers` treats `keylist:` like an operator creator: no ceiling.

- [ ] **Step 1: Write the failing tests**

```go
func TestKeyListGrantsDeterministic(t *testing.T)        // same policy twice -> same IDs (32 hex), CreatedBy "keylist:alice", ExpiresAt zero, Mode/Scope/Principal from the entry
func TestKeyListGrantIDChangesWithFingerprint(t *testing.T) // Review Focus 3: change public key, principal, mode or scope -> different ID; name unchanged otherwise
func TestKeyListGrantCoversWithoutCeiling(t *testing.T)  // label:board=b1 read covers a bench labelled board=b1 by any uid; write grant covers only mode "write"
func TestReplaceKeyListKeepsOtherGrants(t *testing.T)    // cache with an operator and a coordinator grant + key grants; ReplaceKeyList(new) -> others unchanged, old key grants gone
func TestKeyCallerOwns(t *testing.T)                     // own keylist grant yes; operator grant yes; coordinator grant no; other key's grant no
func TestWatchGrantForKeyCaller(t *testing.T)            // key caller with read keylist grant -> Claims{Mode:"read", GrantID: keylist ID, Principal}; with only an operator socket grant for its principal -> that grant; with only a coordinator grant -> ErrForbidden
func TestKeyCallerCannotAddOrRemove(t *testing.T)        // AddGrant -> ErrForbidden; RemoveGrant(keylist id) by operator -> ErrForbidden, DB untouched
func TestListGrantsHidesKeyList(t *testing.T)            // operator ListGrants -> only DB-backed grants
func TestLookup(t *testing.T)                            // Keys false -> false; listed fingerprint -> Caller{Key, Principal}; unknown -> false
func TestPolicyReadThroughLive(t *testing.T)             // Store a policy without the coordinator -> its grant stops covering at the next WatchGrant/Admit (no restart)
```

- [ ] **Step 2:** Run `go test ./internal/remotegrant ./internal/remotestate -run 'KeyList|KeyCaller|Lookup|ListGrantsHides|Live|ReplaceKeyList' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** The ID is `hex.EncodeToString(sum[:16])`, with fields joined by a 0 byte in Ruling 4's order.
- [ ] **Step 4:** Run `go test -race ./internal/remotegrant ./internal/remotestate ./internal/remoteapi ./internal/remoteaccess ./internal/architecture`, then `wc -l` for `internal/remotegrant` and `internal/remotestate`. Expected: PASS; within budget.
- [ ] **Step 5: Commit** `git commit -m "remote: key-list grants in the one grant check"`

---

### Task 3: Key-list writer certificates and their admission (SuperBench, security-sensitive)

**Files:**
- Modify:
  - `internal/remoteca/certificate.go`: the writer extension's optional grant fields.
  - `internal/remotestate/grant.go`: factor `Grant` over an owner predicate.
  - `internal/remotestate/admit.go`: the key-writer re-check.
  - `internal/remotestate/keys.go`: `KeyWriterGrant`.
- Test: `internal/remoteca/keywriter_test.go`, `internal/remoteca/fuzz_test.go` (seed), `internal/remotestate/keywriter_test.go`.

**Interfaces:**
- Consumes: Task 2's `Caller`, `owns`, `policy()`, cache.
- Produces:
  ```go
  // remoteca: IssueWriter accepts GrantID and Principal both empty, or GrantID hex32 and ValidPrincipal(Principal).
  // formatExtension: 5 fields as M1, or "v1 write <lease> <generation> <execution> <grant id> <principal>";
  // parseExtension accepts exactly 5 or 7 fields; KeyId stays the lease ID; validity bound unchanged (31 minutes).
  // remotestate
  var ErrNotHolder error // the lease is not held for the key's principal
  func (m Manager) KeyWriterGrant(ctx context.Context, c Caller, key string) (Grant, error)
  //   c.Key != "" && m.Keys, else ErrForbidden; unknown key -> bench.ErrNotFound; lease nil or Holder != c.Principal -> ErrNotHolder;
  //   otherwise grantable rules (ErrConflict); no owned write grant Covers(bench, c.Principal, "write") -> ErrForbidden (lowest ID wins);
  //   then M1 Grant's execution create/reuse, under the same Gate and two-transaction shape. Claims gain GrantID and Principal.
  ```
- Admission: writer claims with `GrantID != ""` are admitted only when M1's `admitted` passes **and** `m.Keys` holds, the cache holds the grant, it `Covers(bench, c.Principal, "write", now, policy)`, and `Lease.Holder == c.Principal`. Otherwise `ErrRevoked`. Writer claims without `GrantID` are unchanged.
- `Grant(ctx, key, token)` keeps its signature and behaviour. Both call one unexported `grant(ctx, key, owner func(*model.Lease) bool, extra func(*model.Bench) (remoteca.Claims, error))`, or an equivalent single shared path. No second copy of the execution logic.

- [ ] **Step 1: Write the failing tests**

```go
// remoteca
func TestIssueKeyWriterShape(t *testing.T)      // claims with GrantID+Principal -> extension 7 fields, KeyId == LeaseID, window 31 min; Verify returns the same Claims
func TestIssueWriterRefusesHalfGrant(t *testing.T) // GrantID without Principal, Principal without GrantID, bad principal -> ErrCertificate
func TestVerifyRefusesSixOrEightFields(t *testing.T) // self-signed with the test CA -> refused
func TestSocketWriterUnchanged(t *testing.T)    // M1 claims -> 5-field extension byte-identical to before (golden)
// remotestate
func TestKeyWriterGrantNeedsHolder(t *testing.T) // Review Focus 4: lease held by "bob" -> ErrNotHolder; released -> ErrNotHolder; held by "alice" with write grant -> Claims{Mode write, LeaseID, Generation, ExecutionID, GrantID, Principal "alice"}
func TestKeyWriterGrantNeedsWriteGrant(t *testing.T) // only a read grant -> ErrForbidden; another key's write grant -> ErrForbidden
func TestKeyWriterGrantSharesExecution(t *testing.T) // socket Grant then KeyWriterGrant on the same lease -> same ExecutionID; Scopes.Create once
func TestKeyWriterGrantFencesOnLateFailure(t *testing.T) // second Update fails after Create -> Fence called on the created scope, error returned
func TestKeyWriterClaimsRefusedAfterRelease(t *testing.T) // Review Focus 4: admit ok; release -> ErrRevoked; renew_admin (new generation) -> ErrRevoked; stop -> ErrRevoked
func TestKeyWriterAdmissionRechecksGrant(t *testing.T) // ReplaceKeyList(without it) -> ErrRevoked; Keys false -> ErrRevoked; lease re-acquired by same holder (new ID) -> ErrRevoked
func TestSocketWriterAdmissionIgnoresGrants(t *testing.T) // M1 claims admit with an empty cache and Keys false
```

- [ ] **Step 2:** Run `go test ./internal/remoteca ./internal/remotestate -run 'KeyWriter|HalfGrant|SixOrEight|SocketWriter' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remoteca ./internal/remotestate ./internal/remotessh ./internal/remoteapi ./internal/remoteaccess ./internal/architecture` (the M1–M3 paths must still pass), then `go test ./internal/remoteca -run '^$' -fuzz FuzzVerify -fuzztime 60s` (local only), then `wc -l` for `internal/remoteca` and `internal/remotestate`. Expected: PASS, no crashers; within budget.
- [ ] **Step 5: Commit** `git commit -m "remote: key-list writer certificates, re-checked against grant and holder"`

---

### Task 4: Policy show and reload, the `keys` feature, and `remote-policy` (SuperBench)

**Files:**
- Create: `internal/remoteapi/policy.go`, `internal/remoteapi/policy_test.go`.
- Modify:
  - `internal/remotestate/keys.go`: `ReloadPolicy`.
  - `internal/remoteproto/proto.go`: policy types.
  - `internal/remoteapi/handler.go`: the route, `Keys`, `Reload`, the feature.
  - `internal/client/remote.go`: `Policy`.
  - `internal/remotecli/cli.go`: `remote-policy`.
  - `cmd/bench/workspace.go`: the usage string gains `|remote-policy`, edited in place, **net 0**.
- Test: `internal/remoteproto/proto_test.go`, `fuzz_test.go`, `internal/remotestate/keys_test.go`, `internal/remotecli/cli_test.go`.

**Interfaces:**
- Produces:
  ```go
  // remotestate
  func (m Manager) ReloadPolicy(p remotepolicy.Policy) error // grantWrites lock; Policy.Store(p); if m.Keys: Grants.ReplaceKeyList(KeyListGrants(p, now)) else ReplaceKeyList(nil); nil Live or Grants -> ErrUnavailable
  // remoteproto
  const OperationPolicyShow, OperationPolicyReload = "policy_show", "policy_reload"
  type PolicyRequest struct{ Version, Operation string }
  func ParsePolicyRequest(raw []byte) (PolicyRequest, error) // exactly {version, operation}
  type PolicyCoordinator struct{ Name string; UID uint32; Ceiling []string; MaxGrantHours uint32 } // json name, uid, ceiling, max_grant_hours
  type PolicyKeyGrant struct{ GrantID, Mode, Scope string }                                      // json grant_id, mode, scope
  type PolicyKey struct{ Name, Principal, Fingerprint string; Grants []PolicyKeyGrant }          // json name, principal, fingerprint, grants
  type PolicySummary struct{ KeysEnabled, WatchersEnabled bool; Coordinators []PolicyCoordinator; Keys []PolicyKey } // json keys_enabled, watchers_enabled, coordinators, keys ([] never null)
  // remoteapi.Handler gains: Keys bool; Reload func() (remotepolicy.Policy, error)
  // client
  func Policy(ctx context.Context, socket string, req remoteproto.PolicyRequest) (remoteproto.PolicySummary, error)
  ```
- Route `POST /v2/remote/policy`:
  - Neither `Watchers` nor `Keys` → `404 policy_off`.
  - Not an operator, or a uid the policy lists as a coordinator (`CallerFor` gives a coordinator) → `403 forbidden`. Readers → `403`.
  - `policy_show` → the summary of `m.policy()`, with each key's grant IDs exactly as `KeyListGrants` makes them. No public-key line, only fingerprints.
  - `policy_reload` → `h.Reload()`. An error is `400 invalid_policy` with `remote policy refused: <err>`. Otherwise `ReloadPolicy`, then the new summary. One log line: `remote policy reloaded: <n> coordinators, <n> keys`.
- Status: `features` gains `"keys"` when `Keys` is on, sorted.
- CLI: `bench workspace remote-policy --socket S show|reload` prints the result JSON.

- [ ] **Step 1: Write the failing tests**

```go
func TestParsePolicyRequestStrict(t *testing.T)     // extra field, other operation, duplicate -> ErrInvalid
func FuzzParsePolicyRequest(f *testing.F)
func TestPolicyRouteOff(t *testing.T)               // Watchers false, Keys false -> 404 policy_off
func TestPolicyRouteOperatorsOnly(t *testing.T)     // reader 403; coordinator uid 403; operator 200
func TestPolicyShowListsKeysWithoutKeyLines(t *testing.T) // body has fingerprint and grant_id; no "ssh-ed25519" substring
func TestReloadAppliesNewKeys(t *testing.T)         // Reload returns a policy with key bob -> Lookup(bob fp) ok, alice gone; cache key grants replaced
func TestReloadRefusalKeepsPolicy(t *testing.T)     // Review Focus 5: Reload returns ErrPolicy -> 400 invalid_policy, message starts "remote policy refused: "; Lookup(alice) still ok; cache unchanged
func TestReloadAppliesCoordinatorCeiling(t *testing.T) // new policy narrows the ceiling -> Admit of that coordinator's watcher refused without restart
func TestStatusAdvertisesKeys(t *testing.T)         // Keys true, Watchers true -> ["keys","labels","watchers"]; Keys false -> M3 output unchanged
func TestRemotePolicyCLI(t *testing.T)              // fake socket; "show" and "reload" map to exact bodies; output is the result JSON
```

- [ ] **Step 2:** Run `go test ./internal/remoteproto ./internal/remoteapi ./internal/remotestate ./internal/remotecli ./internal/client -run 'Policy|Reload|StatusAdvertisesKeys' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remoteproto ./internal/remoteapi ./internal/remotestate ./internal/remotecli ./internal/client ./cmd/bench ./internal/architecture`, then `wc -l` for each of `cmd/bench` (expected exactly 4000), `internal/remoteapi`, `internal/remoteproto`, `internal/remotecli` and `internal/client`. Expected: PASS; within budget.
- [ ] **Step 5: Commit** `git commit -m "remote: show and reload the remote policy without a restart"`

---

### Task 5: The door's answer: one key-list credential request (SuperBench)

**Files:**
- Create: `internal/remoteapi/door.go`, `internal/remoteapi/door_test.go`.
- Modify:
  - `internal/remoteapi/watch.go` and `handler.go`: factor the watcher and writer issue-record-extend steps into `issueWatch` and `issueWriter`, which the socket routes and the door share.
  - `internal/remoteproto/proto.go`: door types.
- Test: `internal/remoteproto/proto_test.go`, `fuzz_test.go`.

**Interfaces:**
- Consumes: `Caller`, `WatchGrant` (Task 2), `KeyWriterGrant`, `ErrNotHolder` (Task 3).
- Produces:
  ```go
  // remoteproto
  const DoorUser = "credential"
  const MaxDoorCommand = 512
  const OperationKeyCredential = "key_credential"
  type DoorCommand struct{ Mode, Key string } // Mode "read" | "write"
  func ParseDoorCommand(s string) (DoorCommand, error) // Ruling 8 grammar exactly; else ErrInvalid
  type KeyCredential struct {
      Certificate, User, Address, HostKey, HostKeyFingerprint string
      Mode, Principal, GrantID, ValidBefore, WorkingDirectory, GrantExpiresAt string
  } // json snake_case; grant_expires_at "" when the grant never expires
  // remoteapi
  func (h Handler) Answer(ctx context.Context, c remotestate.Caller, publicKey, command string) (reply []byte, exit uint32)
  ```
- `Answer`:
  - `ParseDoorCommand`, then `remoteca.Fingerprint(publicKey)`, which must equal the caller's listed fingerprint, else `forbidden`.
  - **read:** `!h.Watchers` → `watchers_off`. Otherwise `WatchGrant(c, key, c.Principal)` → `issueWatch`. The certificate is 15 minutes.
  - **write:** `KeyWriterGrant(ctx, c, key)` → `issueWriter`, which records `Mode`, `LeaseID`, `Generation`, `ExecutionID`, `Holder`, `GrantID` and `Principal`. The certificate is 30 minutes.
  - Both go through `RecordCertificate`; a record failure is `unavailable` with no certificate. Then `Extend` (renewal extends live connections, decision 6), then the reply.
  - Errors: `bench.ErrNotFound` → `workspace_not_found`, `ErrForbidden` → `forbidden`, `ErrConflict` → `conflict`, `ErrNotHolder` → `not_holder`, `ErrUnavailable` → `unavailable`. The exit status is 0 only for `ok:true`.
  - One log line per issue (Ruling 12).

- [ ] **Step 1: Write the failing tests**

```go
func TestParseDoorCommand(t *testing.T)           // ok: "read cp_ab12", "write k-1"; refused: "", "read", "read  k", "read k ", "read k\n", "Read k", "delete k", "read k extra", 513 bytes, NUL, key with "/"
func FuzzParseDoorCommand(f *testing.F)           // accepted -> Mode in {read, write}, re-formats to the same string
func TestDoorReadIssuesWatcher(t *testing.T)      // keylist read grant -> exit 0; cert KeyId == grant_id, extension WatchExtensionName, user b-<id>; record Mode read, Principal, Fingerprint
func TestDoorReadWatchersOff(t *testing.T)        // -> exit 1, code watchers_off, no certificate recorded
func TestDoorWriteIssuesKeyWriter(t *testing.T)   // lease held for the principal -> cert lease extension 7 fields; record Holder == principal, GrantID set
func TestDoorWriteNotHolder(t *testing.T)         // -> code not_holder
func TestDoorUnknownWorkspace(t *testing.T)       // -> workspace_not_found, distinct from forbidden
func TestDoorFingerprintMismatch(t *testing.T)    // caller for alice, publicKey of bob -> forbidden, nothing issued
func TestDoorRecordFailureWithholds(t *testing.T) // -> unavailable, reply has no "certificate"
func TestDoorRenewalExtends(t *testing.T)         // two writes -> Extend twice, second later
func TestDoorReplyHasNoToken(t *testing.T)        // reply bytes contain neither the lease token nor "lease_token"
func TestSocketRoutesUnchangedAfterFactor(t *testing.T) // M1 credential and M3 watch replies byte-equal to their pre-factor golden bodies
```

- [ ] **Step 2:** Run `go test ./internal/remoteproto ./internal/remoteapi -run 'Door|SocketRoutesUnchanged' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remoteproto ./internal/remoteapi ./internal/remotestate ./internal/architecture`, then `go test ./internal/remoteproto -run '^$' -fuzz FuzzParseDoorCommand -fuzztime 60s` (local only), then `wc -l` for `internal/remoteapi` and `internal/remoteproto`. Expected: PASS, no crashers; within budget.
- [ ] **Step 5: Commit** `git commit -m "remote: answer a listed key's credential request"`

---

### Task 6: The `credential` user on the SSH door, wired into benchd (SuperBench, security gate)

**Files:**
- Create:
  - `internal/remotessh/credential.go`, `internal/remotessh/credential_test.go`;
  - `internal/remoteaccess/keys_e2e_linux_test.go`;
  - privileged `internal/remoteaccess/keys_privileged_linux_test.go` (`//go:build linux && serviceidentityfixture`).
- Modify:
  - `internal/remotessh/server.go`: the `PublicKeyCallback` branch for `CredentialUser`, and `HandleConn` routing.
  - `internal/remotessh/registry.go`: the credential slot count.
  - `internal/remotessh/fuzz_test.go`: a credential seed.
  - `internal/remoteaccess/access.go`.
  - `internal/remoteaccess/fixture_test.go`.
  - `scripts/check-identity-ci.py`: `TESTS` gets `TestInstalledKeyListSessions` and its markers.
  - The architecture edge `internal/remotessh` + `internal/remoteproto`.

**Interfaces:**
- Consumes: `Lookup` (Task 2), `Answer` (Task 5), `ReloadPolicy` and `Handler.Reload` (Task 4).
- Produces:
  ```go
  // remotessh
  const CredentialUser = remoteproto.DoorUser
  const MaxCredentialConns = 8
  const CredentialTimeout = 30 * time.Second
  type CredentialDoor interface {
      Lookup(fingerprint string) (remotestate.Caller, bool)
      Answer(ctx context.Context, c remotestate.Caller, publicKey, command string) ([]byte, uint32)
  }
  // Config gains Credential CredentialDoor // nil: user "credential" refused at PublicKeyCallback
  ```
- Behaviour:
  - **Authentication:**
    - For user `credential`: a certificate offer is refused and counts toward `maxKeyOffers`. A plain key is accepted only when `Lookup(FingerprintSHA256(key))` finds it. `VerifiedPublicKeyCallback` looks it up again.
    - For every other user: unchanged (certificate-only). A plain key for `b-<id>` is still refused.
  - **The connection:**
    - It takes a credential slot (at most 8, inside `MaxConnections`) and sets the connection deadline to `CredentialTimeout`.
    - It refuses every global request.
    - It accepts the first `session` channel only; other channel types and later sessions get `Prohibited`.
    - On that channel it answers `exec` once with a payload of at most 512 bytes, and replies false to `pty-req`, `shell`, `subsystem`, `env`, `x11-req`, `auth-agent-req@openssh.com` and a second `exec`.
    - Before `Answer` it calls `Lookup` again, so a reload between the handshake and the request refuses.
    - It writes the reply to stdout, sends `exit-status`, and closes the channel and the connection.
    - It never calls `Launcher`, `Admit`, `Audit.StartSession` or `Registry.add`, and the sweep never sees it.
  - **`remoteaccess`:**
    - `New` loads the policy when `RemoteWatchers || RemoteKeys` (a load error refuses) and records `keys`.
    - `Serve`:
      1. builds `Manager.Policy = remotepolicy.NewLive(policy)` and sets `Manager.Keys`;
      2. builds the grant cache when either switch is on, then calls `ReplaceKeyList(KeyListGrants(policy, now))` when keys are on;
      3. sets `Config.Credential` to an adapter (`Lookup` → `state.Lookup`; `Answer` → a `remoteapi.Handler` built as `Route` builds it) when keys are on;
      4. logs `remote access: key list on, <n> keys`.
    - `Route` sets `Handler.Keys` and `Handler.Reload = func() (remotepolicy.Policy, error) { return remotepolicy.LoadFrom(policyPath) }`.
    - `New`'s signature is unchanged.

- [ ] **Step 1: Write the failing tests**

```go
// remotessh (in-process x/crypto/ssh client, fake door, fake launcher)
func TestCredentialUserRefusedWhenOff(t *testing.T)    // Config.Credential nil -> handshake fails for a listed key
func TestCredentialUnlistedKeyRefused(t *testing.T)
func TestCredentialRefusesCertificateOffer(t *testing.T) // a valid writer cert offered as user credential -> refused; then the plain listed key -> accepted
func TestPlainKeyStillRefusedForBenchUser(t *testing.T) // listed plain key as b-<id> -> refused
func TestCredentialUserNeverLaunches(t *testing.T)     // Review Focus 2: shell, pty-req, subsystem sftp, env, x11, agent, tcpip-forward, direct-tcpip, second session, second exec, 513-byte exec -> each refused; launcher calls == 0; no session row
func TestCredentialConnectionTimesOut(t *testing.T)    // Review Focus 2: no request -> closed by CredentialTimeout (test clock / short override)
func TestCredentialSlotsBounded(t *testing.T)          // 9th concurrent credential connection -> closed; writer connections still admitted
func TestCredentialRelookupBeforeAnswer(t *testing.T)  // Lookup flips false after auth -> no Answer call, exit 1
func TestCredentialExecAnswers(t *testing.T)           // exec "read k" -> stdout == door reply bytes, exit-status == door exit
// remoteaccess, stock OpenSSH, Linux (ssh required when CI=true), remotesshtest.Local launcher
func TestKeyListReadEndToEnd(t *testing.T)             // policy with alice read label grant -> `ssh -i alice credential@… read KEY` -> cert -> `ssh -i alice b-<id>@… 'git -C <member> log -1 --format=%s; pwd'`
func TestKeyListWriteEndToEnd(t *testing.T)            // lease acquired on the socket with --holder alice -> `write KEY` -> `ssh … 'echo x > f'` -> file in bench
func TestCredentialRenewWithCertificateBesideKey(t *testing.T) // Review Focus 1: alice-cert.pub (expired, then valid) beside alice -> `read KEY` still answers; renewal keeps an open session past the first ValidBefore
func TestKeyWriterCutOnRelease(t *testing.T)           // Review Focus 4: key writer `sleep 30` -> socket release -> ssh exits within 2 s; same cert refused
func TestReloadCutsRemovedKeySessions(t *testing.T)    // Review Focus 3: alice watcher `sleep 30`, alice writer `sleep 30`, alice `ssh -N` -> rewrite policy without alice, Route policy_reload -> all three exit within 2 s; watch scope fenced; certs refused
func TestReloadKeepsUnchangedKeys(t *testing.T)        // bob unchanged and a socket-issued writer -> still connected after the reload
func TestKeysOffRefusesCredentialUser(t *testing.T)    // remote_access on, remote_keys off, keys in the file -> credential user refused; /v2/remote/status features lack "keys"
func TestOffStateOpensNoPort(t *testing.T)             // M1/M3 test extended: remote_access off -> no listener, policy never read
// privileged (serviceidentityfixture), installed helper, sudo, cgroup, stock OpenSSH; fixture repos built as bootstrap does (git as root, gitfile admin dir, chown).
// TestInstalledKeyListSessions prints, each only on success:
//   KEYS_WRITER_RUNS_AS_PAYLOAD     (key writer `id -u` == payload uid; `ls <data>/benches` shows only this key)
//   KEYS_WATCHER_WRITES_EROFS       (key watcher `touch x` -> "Read-only file system")
//   KEYS_RELOAD_FENCES_WATCHER      (key watcher `nohup sleep 600 &` -> reload without the key -> the process is gone, watch scope directory gone)
//   KEYS_CREDENTIAL_NEVER_LAUNCHES  (`ssh -t credential@…` -> refused; no session row written and no new child process of benchd during the attempt, checked with `pgrep -P <benchd pid>` before and after)
```

- [ ] **Step 2:** Run `go test ./internal/remotessh/... ./internal/remoteaccess -run 'Credential|PlainKey|KeyList|KeyWriterCut|Reload|KeysOff|OffState' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** Credential handling lives in `credential.go`. `server.go` gains only the branch and the routing.
- [ ] **Step 4:** Run `python3 scripts/check-ci.py`. Expected: PASS. Then run `go test ./internal/remotessh -run '^$' -fuzz FuzzSessionRequests -fuzztime 120s` with the credential seed (local only), and `wc -l` for `internal/remotessh` (≤ 3800) and `internal/remoteaccess` (≤ 3900). Then, on the staging host: `df -h /` (≥ 2 GiB), then `sudo python3 scripts/check-ci.py --privileged-only` in a `claude-sbm4-` worktree. Expected: every M1/M3 marker plus the four `KEYS_*` markers, and `--- PASS: TestInstalledKeyListSessions`.
- [ ] **Step 5: Commit** `git commit -m "remote: the credential user, for listed keys only"`

---

### Task 7: `bench workspace remote-credential --remote` (SuperBench)

**Files:**
- Modify: `internal/remotecli/cli.go`, and `internal/remoteproto/proto.go` (`ParseKeyCredentialReply`).
- Test: `internal/remotecli/remote_test.go`, with a fake `ssh` script in `testdata/` that records its argv and prints a canned reply.

**Interfaces:**
- Consumes: `remoteproto.KeyCredential`, `DoorUser`, `OperationKeyCredential` (Task 5).
- Produces:
  ```go
  func ParseKeyCredentialReply(raw []byte) (KeyCredential, error) // the M1 envelope, operation key_credential; ok:false -> *APIError
  // remotecli: remote-credential with --remote runs Ruling 10's exact argv via exec.CommandContext("ssh", …) (no shell, PATH lookup),
  // writes the certificate + "\n" (0644) to --certificate-out or <identity>-cert.pub, prints the result JSON. --mode defaults to read.
  ```
- Refusals before running `ssh`:
  - `--identity` names a `.pub` file, or a file whose first line does not start with `-----BEGIN`;
  - `--remote` is not `host:port`;
  - `--known-hosts` is missing.

  The private key is never read beyond its first line, never copied and never printed.

- [ ] **Step 1: Write the failing tests**

```go
func TestRemoteCredentialArgv(t *testing.T)          // fake ssh records argv == Ruling 10 exactly (read and write)
func TestRemoteCredentialWritesCertificate(t *testing.T) // default path <identity>-cert.pub, mode 0644, content == certificate + "\n"; --certificate-out honoured
func TestRemoteCredentialRefusal(t *testing.T)       // fake ssh prints ok:false not_holder, exits 1 -> CLI error names the code, no file written
func TestRemoteCredentialRefusesBadFlags(t *testing.T) // .pub identity, missing known-hosts, "host" without port -> error, fake ssh never run
func TestSocketCredentialUnchanged(t *testing.T)     // without --remote: same socket body as M1 (existing test still passes)
```

- [ ] **Step 2:** Run `go test ./internal/remotecli ./internal/remoteproto -run 'RemoteCredential|SocketCredential|KeyCredentialReply' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** Run `go test -race ./internal/remotecli ./internal/remoteproto ./cmd/bench ./internal/architecture`, then `wc -l` for `internal/remotecli` and `cmd/bench` (exactly 4000). Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "cli: remote-credential --remote asks the door with stock ssh"`

---

### Task 8: Security review, the key list and the door (gate)

**Files:** none changed. Findings go in the PR description; fixes go in follow-up commits on Tasks 1–7.

- [ ] **Step 1:** Dispatch a fresh reviewer on the most capable model with:
  - spec §1, §2, §8 and "Operator decisions";
  - this plan's Open questions and Rulings;
  - `internal/remotepolicy`, `internal/remotegrant`, `internal/remoteca/certificate.go`, `internal/remotestate`, `internal/remoteapi/{door.go,policy.go}`, `internal/remotessh/{server.go,credential.go}` and `internal/remoteaccess/access.go`.
- [ ] **Step 2:** The reviewer answers each item yes or no, with file:line:
  1. Is a plain public key accepted only for user `credential`, only while `remote_keys` is on, and only for a listed fingerprint?
  2. Can a `credential` connection reach a launcher, a PTY, SFTP, a forward, or any session row?
  3. Does the door certify only the key that authenticated?
  4. Is a key-list writer certificate admitted only while the lease is held with `Holder == principal`, and only while its write grant still covers, at auth, at channel open and by the sweep?
  5. Can a key use a coordinator's grant, another key's grant, or add or remove a grant?
  6. Does a refused reload leave the running policy untouched, and does a successful one cut uncovered connections within one sweep?
  7. Is any lease token, private key or certificate line written to a log or audit row?
  8. With `remote_keys` off, does any new path run (auth branch, cache key grants, door)?
  9. Are socket writer certificates and M3 watcher certificates byte-for-byte unchanged?
- [ ] **Step 3:** Fix any "no" and have the same reviewer re-check it before Task 9.

---

### Task 9: Privileged key-list drill on the staging host (SuperBench)

The drill runs its own throwaway benchd and never restarts or reconfigures the shared staging benchd (M3 F17).

**Files:**
- Create: `scripts/test-remote-keys.py`, in the style of `scripts/test-remote-watch.py`.
  - It takes `--bench`, `--benchd`, `--fleet-address` and `--name-prefix` (default `claude-sbm4-drill-`).
  - It starts its own transient unit `claude-sbm4-drill-benchd`, with:
    - state `/var/tmp/claude-sbm4-drill-state`;
    - data `/var/tmp/claude-sbm4-drill-data`;
    - its own socket, activation file (with `remote_watchers` and `remote_keys`), `remote-policy.json` and port.
  - It builds its workspaces as bootstrap does, and keeps key pairs under `/var/tmp/claude-sbm4-drill-keys`.
  - It records every name it creates, and on exit removes exactly those.
  - The installed helper's fixed policy must admit the drill's roots. Check that first, and if it does not, stop and report.
- Create: `docs/remote-keys-output.txt`, with placeholders only: `<bench-id>`, `<address>`, `<fingerprint>`, `<grant-id>`, `<uid>` (M3 F18).

- [ ] **Step 1:** The drill asserts each of these, printing a `PASS:` line:
  - an unlisted key, and a listed key with `remote_keys` off, are refused as `credential`;
  - a listed key's `read` gives a ≤ 16-minute certificate; `git log -1` works and `touch` fails read-only;
  - `write` with the lease held by another holder is `not_holder`; with the lease held for the principal it gives a ≤ 31-minute certificate, and `echo x > f` lands in the bench;
  - `ssh -t credential@…`, `ssh -s credential@… sftp` and `-L` are refused;
  - releasing the lease cuts the key writer within 2 s;
  - a reload without the key cuts its watcher and its `ssh -N` within 2 s, and removes its watch scope;
  - a reload with a group-writable file is refused and keeps the policy;
  - a socket-issued writer on another bench stays up throughout.
- [ ] **Step 2:** On the staging host:
  1. Run `df -h /` (≥ 2 GiB).
  2. Run the drill after Task 12 Steps 1–3 have installed this branch's build: `sudo python3 scripts/test-remote-keys.py --bench /var/tmp/claude-sbm4-build/bench --benchd /var/tmp/claude-sbm4-build/benchd --fleet-address 127.0.0.1:<free port> > docs/remote-keys-output.txt`.

  Expected: every `PASS:` line and exit 0, and the shared `superbench` unit's `ActiveEnterTimestamp` unchanged.
- [ ] **Step 3: Commit** `git commit -m "remote: key-list drill and its recorded output"`

---

### Task 10: Docs, upgrade notes and CHANGELOG (SuperBench)

**Files:**
- Modify `docs-site/src/content/docs/concepts/remote-access.md`: add a "Key list" section covering:
  - the `remote_keys` switch, and that read also needs `remote_watchers`;
  - the `keys` format;
  - that a key may use its own grants and operator socket grants for its principal, never coordinator grants;
  - that write needs the lease held with that principal as holder, and that holder names allow only `A-Za-z0-9_.:/-`;
  - the `credential` user and its grammar;
  - that only the authenticating key is certified;
  - certificate lifetimes and renewal;
  - `remote-policy reload`, and what a reload cuts (and that a removed writer's leftovers end at release or stop);
  - one plain-`ssh` example with `jq`, and one `bench workspace remote-credential --remote` example;
  - that principals are free text and the operator must not reuse a coordinator's principal for a person.

  Also update "Not built yet" (OIDC, public listener).
- Modify `docs-site/src/content/docs/reference/bench.md`: `remote-policy`, `remote-credential --remote`.
- Modify `docs/pilot-installation.md`:
  - the activation row `remote_keys` ("requires `remote_access`");
  - the `keys` format in `/etc/superbench/remote-policy.json` (root:root 0644);
  - "no schema change, no `bench migrate`";
  - **rollback to v0.0.4**: remove `keys` and `remote_keys` first, since v0.0.4 refuses both, then reinstall the binaries;
  - the M3 note that a ceiling change needs a restart, which becomes `remote-policy reload`.
- Modify `CHANGELOG.md` `## Unreleased`: the key list (off by default), the `credential` user, reload, and the rollback order.
- [ ] **Step 1:** Write the pages.
- [ ] **Step 2:** Run `cd docs-site && npm ci --no-audit --no-fund && npm run build`, then `python3 scripts/check-ci.py`. Expected: PASS (claims, honesty, copy, links).
- [ ] **Step 3: Commit** `git commit -m "docs: the operator key list, the credential user and policy reload"`

---

### Task 11: Pin the door, the policy route and the `keys` feature (treaty)

**Files:**
- Create:
  - `schemas/superbench/remote-door-command.v1.json`: a string with the Ruling 8 pattern (`^(read|write) [A-Za-z0-9][A-Za-z0-9_-]{0,79}$`).
  - `schemas/superbench/remote-door-response.v1.json`: the envelope with `operation` const `key_credential`. On `ok:true`, the result has the 11 `KeyCredential` fields, all required:
    - `user` `^b-[a-f0-9]{32}$`;
    - `mode` `read|write`;
    - `grant_id` 32 hex;
    - `valid_before` whole-second UTC;
    - `grant_expires_at` whole-second UTC or `""`.

    On `ok:false`, `error.code` is one of Ruling 9's door codes.
  - `schemas/superbench/remote-policy-request.v1.json` and `remote-policy-response.v1.json`. `keys[].fingerprint` matches `^SHA256:[A-Za-z0-9+/]{43}$`. No field carries a public-key line.
  - `fixtures/superbench-api/remote-keys.json`: valid and invalid cases for all four. Invalid cases include:
    - a command with two spaces, an unknown mode, or a trailing newline;
    - a reply with a `lease_token` field;
    - `mode: "admin"`;
    - a policy reply with a `public_key` field.
- Modify:
  - `fixtures/superbench-api/remote-watch.json`: a valid status case with `["keys","labels","watchers"]`.
  - The contracts registry entry for `superbench.local-api` (schemas, fixture `cases`, evidence `superbench:internal/remoteproto/proto.go` only).
  - `docs/2026-11-14-superbench-local-api.md`: "Key list: the credential door and policy reload".

  Paths are as in M3 Task 14; check them against `origin/main` first.
- [ ] **Step 1:** Add the fixture first, then run `bun test`. Expected: FAIL (schemas missing).
- [ ] **Step 2:** Add the schemas and registry entries.
- [ ] **Step 3:** Run `bun run check`. Expected: exit 0, and compat reports 0 breaking changes against v0.0.23.
- [ ] **Step 4: Cross-check against the producer.** In the Task 7 worktree, write a throwaway uncommitted Go test that runs every fixture case through `remoteproto.ParseDoorCommand`, `ParseKeyCredentialReply` and `ParsePolicyRequest`. Expected: valid cases pass, invalid ones fail.
- [ ] **Step 5: Commit** `git commit -m "contracts: SuperBench key-list door and policy reload (proposed)"`. The operator tags treaty `v0.0.24` after merge.

---

### Task 12: Staging deployment and test on workbench

Staging only: the staging bench host, its shared benchd (M3 state, watchers on), the staging hub and the staging node. Production is not touched.

**Files:** none committed beyond Task 9's output. Record each command and its result (fingerprints and grant IDs only) in the session ledger.

- [ ] **Step 1: Check the host.** Run:
  - `df -h /` (≥ 2 GiB free);
  - `systemctl is-active superbench`;
  - the schema check from `docs/pilot-installation.md` (expect 32);
  - `grep -E 'remote_access|fresh_payload|remote_watchers' /etc/superbench/activation.json` (all `true`);
  - `test -f /etc/superbench/remote-policy.json`.

  Also confirm on the staging board that no card is mid-way through a remote stage, since Step 3 restarts benchd. Wait if one is.
- [ ] **Step 2: Build the branch.** In a `claude-sbm4-` worktree of `origin/feat/remote-access-m4`, build the release archive as `.github/workflows/release.yml` does (read it and `.github/release/build.sh`). Copy it to `/var/tmp/claude-sbm4-build/`. Expected: five static linux/amd64 executables.
- [ ] **Step 3: Stop, back up, install, turn on.**
  1. Run `sudo systemctl stop superbench`.
  2. Run `sudo cp -a /var/lib/superbench/state /var/backups/claude-sbm4-backup-<timestamp>`, and record the exact name.
  3. Run the new revision's `sudo python3 deploy/linux/install.py --upgrade` (no `bench migrate`).
  4. Make a key with `ssh-keygen -t ed25519 -N "" -f /var/tmp/claude-sbm4-keys/op -C claude-sbm4-op`.
  5. Add `{"name":"claude-sbm4-op","principal":"claude-sbm4-op","public_key":"<op.pub>","grants":[]}` to `keys` in `/etc/superbench/remote-policy.json` (root:root 0644). Keep the `suite` coordinator.
  6. Add `"remote_keys": true` to `activation.json`, then run `sudo systemctl start superbench`.

  Expected: `remote-status` shows `features: ["keys","labels","watchers"]`, the log shows `remote_keys=true` and `key list on, 1 keys`, and the schema is still 32.
- [ ] **Step 4: SuperBench lanes.** Run `df -h /` (≥ 2 GiB), then `sudo python3 scripts/check-ci.py --privileged-only` and Task 9's drill. Expected: every marker and every `PASS:`.
- [ ] **Step 5: Key list on the shared benchd, from another tailnet machine.** Use stock OpenSSH only. Copy `op` to the second machine under a `claude-sbm4-` name, and write a known_hosts line from `remote-status`'s host key.
  1. On the host, run `bench workspace remote-grant --socket … add --principal claude-sbm4-op --expires 1h <a staging bench key>`.
  2. Remotely, run `ssh -i op -p <port> -o UserKnownHostsFile=kh credential@<fleet addr> read <key> | jq -r .result.certificate > op-cert.pub`, then `ssh -i op -p <port> -o UserKnownHostsFile=kh b-<id>@<fleet addr> 'git -C <member> log -1 --oneline; touch x'`. Expected: the log prints and `touch` fails read-only.
  3. On the host, remove the grant. Expected: an open `ssh … sleep 60` exits within 2 s.
- [ ] **Step 6: Write and reload.**
  1. On the host, create a hand-made bench `claude-sbm4-bench`, as M3 Task 18 Step 8 did, and run `bench workspace lease --holder claude-sbm4-op claude-sbm4-bench`.
  2. Add `{"mode":"write","scope":"bench:<its id>"}` to the entry, then run `bench workspace remote-policy --socket … reload`. Expected: the summary lists the grant.
  3. Remotely, `write claude-sbm4-bench` gives a certificate, and `ssh … 'echo x > f'` lands the file.
  4. Remove the grant from the file and reload. Expected: the open writer `sleep 60` exits within 2 s.
  5. Set the file to mode 0664 and reload. Expected: `invalid_policy`. Restore mode 0644.
- [ ] **Step 7: Suite unaffected.**
  - `fleet bench doctor` is clean (workbench CLI = staging).
  - A staging card runs through the remote bench stage and settles.
  - `fleet bench watch <card>` still issues a watcher certificate (the node parses status with `keys`).
- [ ] **Step 8: Clean up**, by the exact names recorded in this task (never a glob):
  - `/var/tmp/claude-sbm4-build`, `/var/tmp/claude-sbm4-keys`, the remote copy of `op`, the `claude-sbm4-` worktree;
  - `claude-sbm4-bench` (release, then reclaim);
  - the `claude-sbm4-op` entry, removed from the file and then reloaded.

  Leave `remote_keys` on for staging with an empty `keys`. Keep the backup until Task 13 has passed, then remove it by its recorded name.

**Rollback:** remove `keys` from the policy and `remote_keys` from activation, restore the v0.0.4 binaries, and restart. No state restore is needed: the schema is unchanged.

---

### Task 13: Production release and check on bench-1

Operator-approved for this goal. Every command on the production bench host runs as `ssh foundry 'ssh bench-1 "<command>"'`. Only the operator pushes `v*` tags, and the guard asks before each.

**Prerequisites:** the SuperBench PR is merged and tagged `v0.0.5` by the operator (per `release.yml` this publishes binaries only; confirm in `.github/release-config.json`). The treaty PR is merged and tagged `v0.0.24`. AgentPod is unchanged. Run the `release-prep` agent for each product before asking for its tag.

- [ ] **Step 1: Check bench-1.** Run:
  - `df -h /`;
  - `systemctl is-active superbench`;
  - the schema check (expect 32);
  - `cat /etc/superbench/activation.json` (expect `remote_access`, `fresh_payload` and `remote_watchers` true);
  - `cat /etc/superbench/remote-policy.json`.

  Diff the shipped `deploy/linux/install.py` against the installed one before running it (memory rule: diff live before deploying provision scripts). Check that no production card is mid-way through a remote stage.
- [ ] **Step 2: Upgrade.**
  1. Download the `v0.0.5` archive to `/var/tmp/sbm4-v005/` and verify its checksum.
  2. Run `sudo systemctl stop superbench`.
  3. Run `sudo cp -a /var/lib/superbench/state /var/backups/superbench-state-pre-v005-<yyyymmdd>`.
  4. Run `sudo python3 deploy/linux/install.py --upgrade`.

  Expected: each step exits 0. No migrate.
- [ ] **Step 3: Turn on (Open question 2).** Add the operator's laptop public key as `{"name":"operator-laptop","principal":"operator","public_key":"…","grants":[]}`, add `"remote_keys": true`, and start. Expected: `remote-status` lists `["keys","labels","watchers"]`, and `remote-policy show` lists one key and the `suite` coordinator.
- [ ] **Step 4: Production check from the laptop.** Reach the fleet address directly, or with `-J foundry` if the production runbook in `estate/` says it is not routable from the laptop; record which.
  1. On bench-1, run `remote-grant add --principal operator --expires 1h <live bench key>`.
  2. On the laptop, run `ssh -i <key> -p <port> credential@<addr> read <key> | jq -r .result.certificate > <key>-cert.pub`, then the read session: `git log -1` works and `touch x` fails.
  3. Remove the grant. Expected: an open `sleep 60` exits within 2 s.
  4. `remote-status <key>` shows the read certificate with principal `operator` and the laptop fingerprint, and no token.
- [ ] **Step 5: Suite unaffected.** `fleet bench doctor` (laptop CLI = production) is clean. The next remote-stage or one-shot card on that host settles. `fleet bench watch <card>` still works.
- [ ] **Step 6: Record.** Write a short evidence note in the SuperBench PR thread and the session ledger (fingerprints and grant IDs only). Remove `/var/tmp/sbm4-v005/` by name.

**Rollback:** remove `keys` and `remote_keys`, then start (key list off). For a full rollback, also reinstall the `v0.0.4` binaries. No state restore is needed.

---

## Test plan against the design

| Design item | Where it is proved |
| --- | --- |
| A listed key proves itself on a credential request | Task 6 `TestCredentialUnlistedKeyRefused`, `TestKeyListReadEndToEnd`; Task 9; Tasks 12 and 13 |
| No other plain-key path; certificate-only elsewhere | Task 6 `TestPlainKeyStillRefusedForBenchUser`, `TestCredentialUserNeverLaunches`, `KEYS_CREDENTIAL_NEVER_LAUNCHES` |
| Read and/or write, on which benches; one grant check | Task 2 `TestKeyListGrantCoversWithoutCeiling`, `TestWatchGrantForKeyCaller`; Task 3 `TestKeyWriterGrantNeedsWriteGrant` |
| Neither bypasses leases | Task 3 `TestKeyWriterGrantNeedsHolder`, `TestKeyWriterClaimsRefusedAfterRelease`; Task 6 `TestKeyWriterCutOnRelease` |
| Short-lived certificate for one bench, renewable | Task 5 `TestDoorReadIssuesWatcher`, `TestDoorRenewalExtends`; Task 6 `TestCredentialRenewWithCertificateBesideKey` |
| No private key crosses benchd; no token in replies | Rulings 3 and 12; Task 5 `TestDoorReplyHasNoToken`; Task 7 private-key handling; Task 8 items 3 and 7 |
| Audit (spec §7) | Task 5 record assertions; Task 13 Step 4 |
| Off costs nothing (§8) | Task 1 `TestDefaultsKeepKeysOff`; Task 4 `TestPolicyRouteOff`; Task 6 `TestKeysOffRefusesCredentialUser`, `TestOffStateOpensNoPort` |
| Standalone CI | Ordinary lane: Go, OpenSSH and SQLite only |
| Fuzzing | `FuzzParsePolicy` (keys seeds), `FuzzVerify` (7-field seed), `FuzzParsePolicyRequest`, `FuzzParseDoorCommand`, `FuzzSessionRequests` (credential seed) |

## Self-review notes

- **Spec coverage:**
  - Operator decisions, key list: the root-owned file → 1; principal and grants → 1, 2; the credential request → 5, 6, 7; a short-lived certificate for one bench → 5; "always available" (no other product) → the ordinary lane.
  - "Both feed one grant check" → 2.
  - "Neither bypasses leases" → 3.
  - §2: re-check on every connection → 3, 6; renewal → 5, 6.
  - §4 `bench remote-credential` → 7.
  - §7 → 5. §8 → 1, 4, 6.
  - OIDC (M5) and the public listener (M6) are not here. `Caller` and `ReloadPolicy` are their entry points, and `issuers` stays refused.
- **Types used across tasks:**
  - `remotepolicy.Key`, `KeyGrant`, `Live`;
  - `remotegrant.KeyListGrants`, `ReplaceKeyList`, `ByOperator`, `FromKeyList`;
  - `remotestate.Caller{UID, Coordinator, Key, Principal}`, `Lookup`, `KeyWriterGrant`, `ErrNotHolder`, `ReloadPolicy`;
  - `remoteca.ClientKey` and the 7-field writer extension;
  - `remoteproto.DoorUser`, `ParseDoorCommand`, `KeyCredential`, `ParseKeyCredentialReply`, `PolicySummary`;
  - `remoteapi.Handler.Answer`, `Keys`, `Reload`;
  - `remotessh.CredentialDoor`, `CredentialUser`;
  - treaty `remote-door-*` and `remote-policy-*`.
- **Line budgets** are re-checked in every task. `cmd/bench` stays exactly 4000.
