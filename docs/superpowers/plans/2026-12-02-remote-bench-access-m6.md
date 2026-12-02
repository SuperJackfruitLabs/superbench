# Remote bench access M6: the public listener — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** benchd can open a second SSH listener for outsiders (`remote_access_public`), with the same protocol and rules as the fleet listener, and limit failed authentications per source, without a public flood ever stopping benchd or starving the fleet listener.

**Architecture:** A new pure package `internal/remotelimit` keeps a bounded per-source table (failures in a window → a block). `remotessh` gains a per-listener `Listener` setting (fleet or public) and consults the table before the handshake on the public listener only, records failures, and gives the public listener its own sub-caps inside the one shared `Registry`. `remoteaccess` binds the second address with the same CA, host key, registry and handler; a public listener failure is logged and leaves the fleet listener and benchd running. `remote_status` and certificate replies gain an optional `public_address` and the feature `public`.

**Tech Stack:** Go (standard library, `golang.org/x/crypto/ssh` only where already allowed), Python 3 drill scripts, Astro docs site, treaty JSON Schemas.

**Spec:** `docs/superpowers/specs/2026-11-24-remote-bench-access-design.md` — §1 (two listeners; public "off by default and refused unless the operator also sets `remote_access_public: true`. Same protocol and rules as fleet"), §6 ("Public listener: the operator's choice of address, intended behind their own firewall; `benchd` rate-limits failed authentications per source"), §8 (off costs nothing), "Left to the builder" (names and defaults for rate limits).

## Global Constraints

- Off costs nothing: with `remote_access_public` off, no second listener, no limiter table, no new code path on the fleet listener. `TestOffStateOpensNoPortAndNoKey` keeps passing unchanged.
- The fleet listener's behaviour is unchanged: no per-source table, same caps (`MaxUnauthenticated = 16`, `MaxConnections = 64`, `MaxCredentialConns = 8`, per-bench 8 writer + 8 watcher sessions).
- Same CA, same host key, same handler, same grant checks and same leases on both listeners. A certificate works on either listener.
- Never a wildcard bind on either listener; the public address must differ from the fleet address.
- Package line budget (architecture test, tests included): ≤ 4000 per package, ≤ 1000 per file. `remotessh` must end M6 ≤ 3700.
- Lease tokens, ID tokens and private keys never appear in logs, audit rows or replies.
- Shipped code and docs never name local agents, hosts or teams; the product word is "workspace".
- One commit per item; never amend; run the package tests (`go test ./internal/<pkg>/...`) and `go vet` before each commit; full `scripts/check-ci.py` before final review.

## Decisions (rulings; the spec leaves these to the builder)

1. **Activation keys.** `remote_access_public: bool` and `remote_public_address: "ip:port"`. Rules: public requires `remote_access`; public requires the address; the address requires public; the address uses the same validation as `remote_fleet_address` (`fleetAddress`) and must not equal the fleet address (`remote_public_address must differ from remote_fleet_address`).
2. **Source key.** IPv4 (and IPv4-mapped IPv6, unmapped first) by the full /32; IPv6 by its /64 prefix.
3. **Failure limit (public only).** `MaxFailures = 10` failed authentications within `FailureWindow = 10 * time.Minute` block that source for `BlockFor = 10 * time.Minute`. A blocked source's connection is closed right after accept, before any SSH bytes. A success never resets the count.
4. **What counts as a failure (public only):** `ssh.NewServerConn` returning an error (handshake, timeout, refused auth, early disconnect), and a credential-door reply that is not `ok` with code `invalid_request`, `oidc_off` or `invalid_token`.
5. **Table bound.** `MaxSources = 4096` entries. When full, drop entries that are neither blocked nor within their window; if still full, an unknown source is refused (the public listener degrades; the fleet listener is untouched). Logged once per minute at most: `remote public: source table full, refusing new sources`.
6. **Public sub-caps inside the shared Registry.** Public: at most `PublicMaxUnauthenticated = 8` (of 16), at most `PublicMaxUnauthenticatedPerSource = 2`, at most `PublicMaxCredentialConns = 4` (of 8) door connections. So the fleet always keeps 8 unauthenticated and 4 door slots. Per-bench session caps and `MaxConnections` stay host-wide.
7. **Degrade, not stop.** A public bind or serve failure logs `remote access: public listener stopped: <err>` and leaves the fleet listener and benchd running; `public` then drops from `features`. No retry until restart. A fleet failure keeps today's behaviour.
8. **Wire.** `remoteproto.Status` and the certificate replies gain `PublicAddress string \`json:"public_address,omitempty"\``; feature `"public"` while the public listener is serving. `Address` stays the fleet address.
9. **Logs.** On block: `remote public: blocked <source key> for 10m after 10 failed authentications` (once per block). Nothing per failure.
10. **Production posture after the M6 check:** `remote_access_public` off again (the production bench host has no public address; the check uses its bridge address). Cost if wrong: one activation edit.
11. **remotessh split first (Task 1):** black-box tests move to a test-only package `internal/remotesshit`, as M5 did for `remoteaccessit`.

## Review Focus

1. A source that fails 10 times then succeeds once is still blocked on the 11th try within the window — `TestFailuresNotResetBySuccess` (Task 3).
2. IPv6 sources rotating within one /64 share one entry — `TestIPv6SharesSlash64` (Task 3).
3. A public flood of unauthenticated connections never takes a fleet slot — `TestPublicFloodLeavesFleetSlots` (Task 4).
4. The public listener failing to bind leaves fleet sessions working and benchd up — `TestPublicBindFailureDegrades` (Task 5).
5. A certificate issued over the fleet door works on the public listener and vice versa, and a lease release cuts sessions on both — `TestCertificateWorksOnBothListeners`, `TestReleaseCutsBothListeners` (Task 5).

---

### Task 1: Move remotessh black-box tests to `internal/remotesshit`

**Files:**
- Create: `internal/remotesshit/` (test-only package; `doc.go` with `// Package remotesshit holds remotessh's black-box tests.` and `_test.go` files)
- Modify: `internal/remotessh/*_test.go` (move tests that use only exported API), `internal/architecture/architecture_test.go` (allow-list `internal/remotesshit` → `remotessh, remoteca, remoteproto, remoteschema, remotestate, remotessh/remotesshtest`)
- Commit the plan: `docs/superpowers/plans/2026-12-02-remote-bench-access-m6.md` (copy of this file)

- [ ] **Step 1:** Move whole test functions (with their helpers) that use only exported identifiers, until `internal/remotessh` counts ≤ 3300 lines (`find internal/remotessh -maxdepth 1 -name '*.go' | xargs wc -l`). No test body changes except package qualifiers.
- [ ] **Step 2:** `go test ./internal/remotessh/... ./internal/remotesshit/... ./internal/architecture/...` PASS; the moved test count equals the removed count (`go test -list . ` before/after, summed).
- [ ] **Step 3:** Commit `remote: move remotessh black-box tests to remotesshit` (and the plan in a separate commit `docs: M6 plan`).

### Task 2: Activation keys

**Files:** Modify `internal/activation/activation.go`, `internal/activation/remote_test.go`.

**Interfaces — Produces:** `Switches.RemotePublic bool` (key `remote_access_public`), `Switches.RemotePublicAddress netip.AddrPort` (key `remote_public_address`); both in `Any()`, `String()`.

- [ ] **Step 1: Tests** (replace `TestPublicListenerKeyIsUnknown`):
  - `TestPublicNeedsRemoteAccess`: `{"remote_access_public":true,"remote_public_address":"203.0.113.5:2222", "fresh_payload":true}` → error containing `remote_access_public requires remote_access`.
  - `TestPublicNeedsAddress` → `remote_access_public requires remote_public_address`.
  - `TestPublicAddressNeedsPublic` → `remote_public_address requires remote_access_public`.
  - `TestPublicAddressValidated`: `"0.0.0.0:2222"`, `"[::]:2222"`, `"1.2.3.4:0"`, `"fe80::1%eth0:22"`, `"host:22"` each refused with `remote_public_address must be an ip:port string with a nonzero port, no zone and a specific address`.
  - `TestPublicAddressDiffersFromFleet`: same value as fleet → `remote_public_address must differ from remote_fleet_address`.
  - `TestPublicParses`: valid config → fields set, `String()` contains `remote_access_public=true`.
- [ ] **Step 2:** Run; FAIL. **Step 3:** Implement (reuse `fleetAddress` with the key name as a parameter). **Step 4:** PASS, `go vet`. **Step 5:** Commit `activation: remote_access_public and remote_public_address`.

### Task 3: `internal/remotelimit`

**Files:** Create `internal/remotelimit/limit.go`, `limit_test.go`. Modify `internal/architecture/architecture_test.go` (package allowed no internal imports; `remotessh` and `remoteaccess` may import it).

**Interfaces — Produces:**
```go
const (MaxFailures = 10; FailureWindow = 10 * time.Minute; BlockFor = 10 * time.Minute; MaxSources = 4096)
type Key netip.Prefix                      // /32 IPv4, /64 IPv6
func SourceKey(a netip.Addr) Key
func (k Key) String() string
type Sources struct{ /* mutex, map, now func() time.Time */ }
func New(now func() time.Time) *Sources
func (s *Sources) Allow(a netip.Addr) bool          // false while blocked, or table full and unknown
func (s *Sources) Fail(a netip.Addr) (blocked bool) // true exactly once, when this failure starts a block
func (s *Sources) Full() bool
```
- [ ] **Step 1: Tests:** `TestBlocksAfterTenFailures` (9 → Allow true; 10th Fail returns true; Allow false; 11th Fail returns false), `TestBlockLiftsAfterTenMinutes` (fake clock +10m → Allow true, count fresh), `TestWindowResets` (9 failures, +10m01s, 9 more → still allowed), `TestFailuresNotResetBySuccess` (there is no success method; document via 10 fails interleaved with Allow calls → blocked), `TestIPv6SharesSlash64` (`2001:db8::1` and `2001:db8::ffff` share; `2001:db8:0:1::1` does not), `TestIPv4MappedUnmapped` (`::ffff:192.0.2.1` == `192.0.2.1`), `TestTableFullRefusesUnknown` (4096 blocked sources → new source Allow false, known blocked false; after +10m new source true), `TestStaleEntriesEvicted` (4096 single failures, +10m01s, new source allowed), `TestConcurrentUse` with `-race`.
- [ ] **Steps 2–5:** FAIL → implement (fixed window per key: `start, count, blockedUntil`) → PASS with `-race` → commit `remote: per-source failure limits`.

### Task 4: remotessh — the public listener's gate and sub-caps

**Files:** Modify `internal/remotessh/server.go`, `registry.go`, `credential.go`, tests in `internal/remotessh` (white-box) and `internal/remotesshit` (black-box).

**Interfaces — Consumes:** `remotelimit` (Task 3). **Produces:**
```go
const (PublicMaxUnauthenticated = 8; PublicMaxUnauthenticatedPerSource = 2; PublicMaxCredentialConns = 4)
// Config gains:
Public  bool               // this listener is the public one
Sources *remotelimit.Sources // non-nil iff Public
```
`Serve(ctx, l, cfg)` unchanged in signature; two `Serve` calls may share one `Registry` (update its doc comment: "One Registry serves every listener and the renewal hook").

- [ ] **Step 1: Tests:**
  - `TestPublicBlockedSourceClosedBeforeHandshake`: pre-block a source; dial → connection closed with no server version line read.
  - `TestPublicFailuresCount`: 10 refused cert auths from 127.0.0.1 on a public config → 11th dial closed before handshake; same on a fleet config → never blocked.
  - `TestPublicDoorRefusalsCount`: 10 door replies `invalid_token` → blocked; 10 `forbidden` → not blocked.
  - `TestPublicFloodLeavesFleetSlots`: 8 idle unauthenticated public conns (from distinct test sources via a fake `RemoteAddr` listener) → 9th public closed; 8 fleet unauthenticated still admitted.
  - `TestPublicPerSourceUnauthenticated`: 3rd concurrent unauthenticated conn from one source closed.
  - `TestPublicDoorSlots`: 5th concurrent public door conn refused while fleet door conns still admitted up to 8 total.
  - `TestBlockLoggedOnce`: capture log; 12 failures → exactly one `remote public: blocked 127.0.0.1/32 for 10m after 10 failed authentications`.
- [ ] **Steps 2–5:** FAIL → implement (gate in `HandleConn` before `admitConn` using `netip.AddrPort` from `nc.RemoteAddr()`; non-IP addresses on a public listener are refused) → PASS; `remotessh` ≤ 3700 lines → commit `remote: public listener gate, per-source limits and sub-caps`.

### Task 5: remoteaccess — bind and serve the second listener

**Files:** Modify `internal/remoteaccess/access.go`, `listen.go`; tests in `internal/remoteaccessit` (privileged/e2e) and `internal/remoteaccess`.

**Interfaces — Consumes:** Task 2 switches, Task 4 `Config.Public/Sources`. **Produces:** `Access.publicAddress netip.AddrPort`; handler gets `PublicAddress string` (set only while public is serving); startup log `remote access: public listener on %s, host key %s`.

- [ ] **Step 1: Tests:** `TestPublicOffOpensOnePort` (public off → exactly one LISTEN socket, `features` lacks `public`), `TestPublicOnOpensTwo` (both addresses listen; `features` has `public`; status `public_address` set), `TestPublicBindFailureDegrades` (public address occupied by another socket → fleet serves a watcher session; benchd context not cancelled; log line `remote access: public listener stopped:`; `features` lacks `public`), `TestCertificateWorksOnBothListeners`, `TestReleaseCutsBothListeners` (writer sessions on fleet and public both end `fenced` within 2 s of release).
- [ ] **Steps 2–5:** FAIL → implement (`listenFleet` generalised to `listenOn(ctx, addr)`; public `remotessh.Serve` in its own goroutine whose error is logged, not returned) → PASS → commit `remote: serve the public listener`.

### Task 6: Wire fields

**Files:** Modify `internal/remoteproto/proto.go`, `internal/remoteapi/handler.go`, tests.

- [ ] **Step 1: Tests:** `TestStatusPublicAddress` (handler with `PublicAddress` → JSON has `public_address` and feature `public`; without → neither key present), `TestCertificateReplyPublicAddress` (same for writer, watcher, key and OIDC credential replies). Fix the `Features` comment to list `labels, keys, oidc, watchers, public`.
- [ ] **Steps 2–5:** FAIL → implement → PASS → commit `remote: report the public address`.

### Task 7: Drill and privileged fixture

**Files:** Create `scripts/test-remote-public.py`, `docs/remote-public-output.txt`; Modify `scripts/check-identity-ci.py` (a `TestInstalledPublicListener` lane with markers `PUBLIC_TWO_LISTENERS`, `PUBLIC_BLOCK`, `PUBLIC_FLEET_UNAFFECTED`, `PUBLIC_OFF_ONE_PORT`).

- [ ] **Step 1:** The drill (root, installed benchd) proves: two listeners; stock `ssh` with a bad certificate ×10 from one loopback source → 11th connection closed before banner (`ssh -v` shows no `remote software version`); fleet session still works meanwhile; block lifts after the window (the drill waits the real 10 minutes; no production knob shortens it). The privileged Go fixture in `internal/remoteaccessit` (`TestInstalledPublicListener`) proves the same with a fake clock passed through an unexported `remoteaccess` test seam (`export_test.go`: `WithLimitClock(func() time.Time)`), never through a flag or env var.
- [ ] **Step 2:** Run on the staging host as root; record output; commit `remote: public listener drill`.

### Task 8: Docs and changelog

**Files:** `docs-site/src/content/docs/concepts/remote-access.md` (switch rows, "Public listener" section with every limit and value from Decisions 3–7, remove "not built yet" and "No per-source limit yet" items, keep "behind your own firewall"), `docs/pilot-installation.md` (switch table and dependency rows), `docs-site/.../start/security-model.md` (per-source limits), `CHANGELOG.md` (Unreleased).

- [ ] Commit `docs: the public listener`.

### Task 9: Security review (gate)

Dispatch a security reviewer over the whole branch diff, focusing on pre-auth resource exhaustion, table eviction, the fleet/public slot split, and log injection through source addresses. Fix Important findings; record the rest as rulings.

### Task 10: Treaty pins

Treaty worktree, branch `superbench/remote-public`: `schemas/superbench/remote-status-response.v1.json` and the certificate-response schemas gain optional `public_address` (string `ip:port` pattern as `address`); `features` enum gains `public`; fixture cases in `fixtures/superbench-api/remote-public.json`; compat exceptions against the latest tag; CHANGELOG Unreleased. Merge after the SuperBench PR.

### Task 11: Staging

Upgrade the staging host to the branch build (backups as M5). Enable public on a second, non-tailnet address of the host (behind its firewall). Prove from a second machine: 10 bad attempts → blocked, fleet session unaffected, a good certificate works on public, doctor PASS. Posture after: public off.

### Task 12: Production

After release (SuperBench v0.0.7, treaty next): upgrade the production bench host as for v0.0.6; enable public on the production bench host's bridge address; from the VM host prove the block and that the fleet still serves; doctor 24 PASS; a real card through the remote stage; then `remote_access_public` off (Decision 10). Evidence on the PR.
