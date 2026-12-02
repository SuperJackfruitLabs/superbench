# Remote Bench Access, Milestone 5 Implementation Plan: OIDC issuers

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** benchd can trust one or more OIDC issuers. A caller with no listed key and no socket access presents a short-lived signed token (a JWT) from a trusted issuer to the SSH door: `ssh -i KEY credential@HOST oidc read|write WORKSPACE < token`. benchd verifies the token against the issuer's published keys, maps its subject to a principal (`<issuer name>:<sub>`), applies the operator's rules (claim match → grants), and certifies the key that logged in, for one bench. The fleet's issuer is Accounts, which gains one SuperBench audience per bench host, so a token for host A is useless at host B.

**Architecture:**
- **SuperBench (producer).**
  - `remote-policy.json` gains an optional `issuers` array; a new default-off activation switch `remote_oidc` turns it on.
  - A new package `internal/remoteoidc` verifies compact JWS tokens (EdDSA/Ed25519, ES256, RS256) with the standard library only, fetches and caches each issuer's JWKS (or uses an inline key set), enforces single use, and matches rules.
  - A verified token materialises **issuer grants** in M3's grant cache (in memory, deterministic IDs, never written to `remote_grants`, so **no schema change**). Each lives only as long as the certificate it backs. One grant check stays `remotegrant.Grant.Covers`.
  - The door's `credential` user also accepts unlisted plain keys when `remote_oidc` is on and an issuer is configured; such a connection may only run `oidc read|write KEY`, with the token on stdin.
  - `bench workspace remote-credential --remote … --id-token-file FILE|-` wraps it.
- **treaty** pins the `oidc` door command, the `issuers` policy summary, the `oidc` feature, and adds `superbench` to the identity corpus's `ent` enum.
- **Accounts** gains a `superbench` product whose audiences come from `SUPERBENCH_HOSTS` (one per bench host), like `SUPERWITNESS_DEPLOYMENTS`.
- **AgentPod** gains `fleet token --audience A`, which prints a 300-second Accounts access token from the stored device credential to a pipe (never to a terminal).

**Tech Stack:** Go 1.26.4 stdlib (`crypto/ed25519`, `crypto/ecdsa`, `crypto/rsa`, `net/http`), `golang.org/x/crypto/ssh` (as pinned, still only in `remoteca`/`remotessh`), stock OpenSSH and `openssl` in tests; treaty JSON Schema + bun; Accounts TypeScript/Bun; AgentPod Go (`apps/node-agent`).

**Spec:** SuperBench `docs/superpowers/specs/2026-11-24-remote-bench-access-design.md`, section "Operator decisions (2026-11-24)", bullet **OIDC (optional)**, and "Both feed one grant check; neither bypasses leases". M4's plan (`docs/superpowers/plans/2026-11-30-remote-bench-access-m4.md` on main after this plan's Task 1 commit, or the archived copy) for the door, the key list and Rulings P1–P28.

## Operator answers (2026-12-01)

1. **Accounts is in M5.** SuperBench gets generic OIDC; Accounts gains one audience per bench host; production is proven with a real Accounts token. Cost: an Accounts PR the operator reviews and an Accounts release.

## Global Constraints

**Charter and scope**
- The dependency points suite → SuperBench only. benchd knows nothing Accounts-specific: no Accounts URL, claim name or product id appears in SuperBench code. Accounts is configured like any issuer. CI proves standalone use with a test issuer.
- With `remote_oidc` off: unlisted keys are refused at authentication exactly as in M4, `issuers` is parsed but never consulted, no JWKS is fetched, no new goroutine runs (spec §8).
- No issuer is trusted by default, including ours.
- Neither path bypasses leases: an OIDC `write` needs the bench's lease held with `Holder` equal to the OIDC principal. The remote caller never sees a lease or its token.
- A token is a bearer secret. It never appears in a log line, audit row, reply, error message, command line (it travels on stdin), state file or test golden. Logs name only the refusal class (`expired`, `audience`, `signature`, `unknown_key`, `replayed`, …).
- M6 (public listener, per-source rate limits) is **not** built: `remote_access_public` stays refused.

**SuperBench code shape**
- Package cap 4,000 lines including tests, file cap 1,000 (`internal/architecture/architecture_test.go`). Totals at `origin/main` b8aaf0f and M5 budgets:

  | Package | Lines | M5 budget |
  | --- | --- | --- |
  | `cmd/bench` | 4000 | **net 0** |
  | `internal/remoteaccess` | 3990 | **≤ 4000**: if wiring does not fit, Task 6 first moves one self-contained test file to a new test-only package (own commit, no behaviour change) |
  | `internal/remotessh` | 3861 | ≤ 3960 (M6 must open with a split) |
  | `internal/remotestate` | 3134 | ≤ 3500 |
  | `internal/remoteapi` | 2138 | ≤ 2400 |
  | `internal/activation` | 1252 | ≤ 1290 |
  | `internal/remoteproto` | 960 | ≤ 1150 |
  | `internal/remotegrant` | 867 | ≤ 1050 |
  | `internal/remotepolicy` | 929 | ≤ 1600 |
  | `internal/remotecli` | 776 | ≤ 900 |
  | `internal/remoteoidc` (new) | 0 | ≤ 2000 |
- **No new external import.** JWS/JWK are implemented on the standard library. `remoteoidc` is added to the architecture import table: it may import `internal/remotepolicy` and `internal/benchlabels` only; `remoteapi` and `remoteaccess` may import it.
- One source per rule: principal syntax `benchlabels.ValidPrincipal`; holder pattern `protocolv2.HolderPattern` (via the remotepolicy copy); scope `benchlabels.ParseScope`; grant syntax is M4's `KeyGrant` parser (reuse `decoder.grant`); grant matching `Grant.Covers`.
- No payload change, no session-frame field, no schema change (state stays 32).
- Time format: RFC 3339 UTC to whole seconds.

**Process**
- Branches: SuperBench `feat/remote-access-m5` (forge); treaty `superbench/remote-oidc` (forge); Accounts `feat/superbench-audiences` (GitHub, `gh`; operator-reviewed); AgentPod `feat/fleet-token` (GitHub, `gh`).
- Merge/release order: treaty (release v0.0.25) → Accounts (bumps treaty; merge → staging; tag → prod) and SuperBench (merge, then v0.0.6) → AgentPod (`fleet token`, tag). Re-read `git tag --sort=-v:refname | head -1` per repo at release time.
- Before every push: SuperBench `python3 scripts/check-ci.py` (+ docs-site build when docs change); treaty `bun run check`; Accounts and AgentPod: read their workflow and run what it runs. Check the PR is open first (`pr-state`).
- Shipped code and docs never name a local host, agent or team; the product word is "workspace". Audiences in docs are examples (`https://h-0f3a9c.hosts.example`).
- Staging hygiene: every name made on the staging host starts with `sbm5-`; remove only recorded names, never by glob. `df -h /` ≥ 2 GiB before builds.
- Rollback hazard: v0.0.5 refuses `remote_oidc` and `issuers`; a rollback removes both first.

## Review Focus

1. **Token confusion.** A token signed by issuer A's key but claiming issuer B; a token whose `aud` is another host's audience or an array that does not contain ours; `alg: none`, `alg: HS256` with the public key as the secret, `alg` differing from the JWK's `alg`/`kty`/`crv`; a JWK of the wrong curve; an RSA key under 2048 bits; a `crit` header; duplicate JSON keys in header or claims. All refused `invalid_token`. Tests: Task 2 `TestVerifyRefusals`, `FuzzVerify`.
2. **Replay and lifetime.** The same token presented twice (second refused `invalid_token`, class `replayed`), a token with `exp - iat` above `max_token_seconds`, `iat` in the future beyond 60 s skew, `nbf` in the future, no `exp`. Tests: Task 2 `TestReplayRefused`, `TestLifetimeRefusals`.
3. **The issuer is down or rotates keys.** Unknown `kid` refetches at most once per 30 s; an unreachable JWKS serves the last good set for up to 24 h, then refuses `unavailable`; a redirect, non-https URL, >64 KiB body or >5 s response is a fetch failure; benchd starts and serves keys/watchers with every issuer unreachable. Tests: Task 3.
4. **A rule or issuer is removed, then reloaded**, while an OIDC watcher, writer and idle `ssh -N` are open: all close within 2 s; key-list and socket sessions stay up. Tests: Task 4 `TestReloadDropsIssuerGrants`, Task 6 `TestReloadCutsIssuerSessions`.
5. **Unlisted keys at the door.** With `remote_oidc` off, or on with no issuer, an unlisted key is refused at authentication. With it on, an unlisted key gets nothing but the `oidc` command: `read KEY`, `write KEY`, no command, `-t`, `-s sftp`, forwards, a second exec, stdin over 8 KiB or never closed (closed at 30 s) — each refused, launcher never called, no session row. Tests: Task 6 `TestUnlistedKeyOnlyOIDC`, `TestOIDCStdinBounds`.

---

## Rulings

Planner's calls where the design leaves a choice; the operator can overturn any.

1. **Switch** `remote_oidc` (bool, default false) requires `remote_access`. benchd reads the policy file when `remote_watchers`, `remote_keys` or `remote_oidc` is on. OIDC `read` also needs `remote_watchers` (else `watchers_off`). `issuers` with `remote_oidc` off is parsed (a malformed entry still refuses start) but never consulted. — Cost if wrong: one more switch in the pilot guide.
2. **Issuer entry** (`issuers`, optional, 0–8 entries):
   ```json
   {"name":"accounts","issuer":"https://id.example","audience":"https://h-0f3a9c.hosts.example",
    "jwks_uri":"https://id.example/api/auth/jwks","max_token_seconds":900,
    "rules":[{"match":{"sub":"prn_abc"},"grants":[{"mode":"read","scope":"label:board=brd_1"}]}]}
   ```
   - `name`: `namePattern`, unique. `issuer`: an `https://` URL, compared exactly with `iss`, unique. `audience`: 1–256 printable ASCII, must equal `aud` or be contained in an `aud` array.
   - Exactly one of `jwks_uri` (`https://` only) or `jwks` (an inline JWK Set object, 1–16 keys, parsed at load so a bad key refuses the file).
   - `max_token_seconds`: 60–3600, default 900; a token with `exp - iat` above it is refused.
   - `rules`: 0–64. Each rule is exactly `match` (1–8 entries, claim name `^[A-Za-z_][A-Za-z0-9_]{0,63}$` excluding `iss aud exp nbf iat jti`, value 1–256 chars) and `grants` (M4's grant syntax, 1–32, no duplicates). A rule with a write grant is allowed; whether the principal is a valid holder is checked per token (Ruling 4).
   - Unknown, duplicate, missing or mistyped fields refuse the file, as in M4.
   — Why: inline `jwks` gives air-gapped hosts and tests an issuer without network; no discovery fetch keeps one network call. — Cost if wrong: an operator copies `jwks_uri` from the issuer's discovery document by hand.
3. **Token acceptance** (`remoteoidc.Verify`): compact JWS of at most 8 KiB; header is a strict JSON object with `alg` ∈ {`EdDSA` (OKP/Ed25519), `ES256` (EC/P-256, raw r‖s signature), `RS256` (RSA ≥ 2048 bits)}, optional `kid`, `typ`; any `crit`, `jku`, `x5u`, `jwk`, `x5c` header refuses. Key selection: by `kid` when present; with no `kid`, only when the set has exactly one key usable for `alg`. A JWK with `use` other than `sig` or `alg` other than the header's is never used. Claims: duplicate keys refuse; `iss` exact; `aud` string or array; `exp` and `iat` required numbers, `nbf` optional; skew 60 s; `sub` required string. — Cost if wrong: an issuer using PS256/ES384 cannot be trusted until added.
4. **Principal** is `<issuer name>:<sub>`; it must pass `benchlabels.ValidPrincipal`, else `invalid_token` (class `subject`). For `write` it must also match the holder pattern, else `forbidden`. Rule match: each `match` entry holds if the claim is a string equal to the value, or an array containing that string; all entries must hold. The principal claim is always `sub` (no configuration). — Cost if wrong: an issuer whose subjects exceed 128 characters cannot be used.
5. **Single use.** A verified token's SHA-256 is remembered until its `exp` + 60 s; a second presentation is refused (`replayed`). The set holds at most 4,096 entries; when full after dropping expired ones, refuse `unavailable`. A benchd restart forgets the set. — Why: Accounts tokens live 300 s; one token, one certificate. — Cost if wrong: a stolen token is replayable once after a restart within its lifetime.
6. **JWKS fetch** (`jwks_uri`): lazily on the first token for that issuer, never at start; HTTPS with system roots, no proxy, no redirects, 5 s timeout, 64 KiB cap, `application/json` or `application/jwk-set+json`; cache 10 minutes; unknown `kid` refetches at most once per 30 s per issuer; on failure serve the last good set up to 24 h old, then `unavailable`. A reload that keeps an issuer's `jwks_uri` keeps its cache. — Why: matches Accounts' contract (≤ 10 min, refetch on unknown kid, last good set when unreachable). — Cost if wrong: a revoked signing key stays trusted ≤ 10 minutes.
7. **Issuer grants.** A verified token yields, for each matching rule and each of its grants, a `remotegrant.Grant` with `Principal` = the OIDC principal, `CreatedBy` = `issuer:<name>/<rule id>` (rule id = first 16 hex of SHA-256 over the canonical issuer fields `name, issuer, audience, jwks source` and the rule's canonical JSON), ID = first 32 hex of SHA-256(`superbench.issuer-grant.v1`, created-by, principal, mode, scope), and `ExpiresAt` = the certificate's validity end (15 min read, 30 min write). Re-presenting extends `ExpiresAt` to the later. Grants live only in the cache: a reload drops every issuer grant whose created-by no longer names a rule in the new policy (P26: removing a rule cuts only certificates issued under it); a restart drops them all. — Why: claims are proven only at token time, so rights last only as long as the certificate. — Cost if wrong: after a restart, OIDC certificates stop admitting until the caller asks again.
8. **Caller.** `remotestate.Caller` gains `Issuer string`. An issuer caller owns grants created by its own issuer whose principal is its principal, and operator socket grants for its principal (as Ruling 5 of M4 for keys). It never uses key-list or coordinator grants. An operator's socket watch never uses an issuer grant (as P28).
9. **Door transport.** On the `credential` user: a listed key keeps M4's `read|write KEY`; any key (listed or not), when `remote_oidc` is on and ≥ 1 issuer is configured, may run `oidc read KEY` / `oidc write KEY`. An unlisted key may run nothing else. The token is the exec's stdin: the door reads up to 8 KiB until EOF (more → `invalid_request`), inside M4's 30 s / 8-connection limits. Trailing ASCII whitespace is trimmed. The certificate is for the key that authenticated. — Why: stock `ssh` stays the whole client and the key's possession is proven by the handshake. — Cost if wrong: unauthenticated callers can hold one of the 8 door slots for 30 s until M6's per-source limits.
10. **Reply codes** (`OperationOIDCCredential = "oidc_credential"`, same reply shape as `KeyCredential`): `invalid_request`, `oidc_off`, `invalid_token` (static message "token not accepted"), `forbidden`, `not_holder`, `workspace_not_found` (only after a token verified), `watchers_off`, `conflict`, `unavailable`.
11. **Show and features.** `remote-policy show` lists each issuer's name, issuer, audience, JWKS source (`uri` or `inline (N keys)`), `max_token_seconds`, rules, and JWKS status (`last_fetched`, `keys`, `last_error` class). The status's `features` gains `oidc` when `remote_oidc` is on.
12. **Log lines:** one per issue, `remote oidc credential: <mode> <key> for <principal> (<fingerprint>)`; one per refusal, `remote oidc refused: <issuer name or -> <class>`. Never the token, never claim values other than the principal.
13. **Accounts audience values** are opaque, per host, chosen by the operator (`https://h-<12 hex>.hosts.superbench.dev`), never the host's name. SuperBench never checks `ent`; an operator who wants it writes `"match":{"ent":"superbench", …}`.
14. **`fleet token`** refuses when stdout is a terminal ("pipe it: fleet token … | bench …"), prints only the token and a newline, and takes `--audience` (required, must be an `https://` URL).

## File structure

| Path | Responsibility |
| --- | --- |
| `internal/activation` | `RemoteOIDC`, key `remote_oidc` |
| `internal/remotepolicy/issuers.go` (new) | `Issuer`, `Rule`, parsing, `ByIssuerName`, rule ids |
| `internal/remoteoidc/` (new) | `jws.go` (header/claims/signature), `jwk.go`, `jwks.go` (fetch/cache/status), `replay.go`, `verifier.go` (`Verifier`, `Verify`, `Identity`) |
| `internal/remotegrant/issuer.go` (new) | `IssuerCreator`, `FromIssuer`, `IssuerGrants`, `Cache.PutIssuer`, `Cache.PruneIssuers` |
| `internal/remotestate/oidc.go` (new) | `Caller.Issuer`, `OIDCWatchGrant`, `OIDCWriterGrant`, reload prune |
| `internal/remoteproto` | `oidc` door grammar, `OperationOIDCCredential`, issuer summary |
| `internal/remoteapi/oidc.go` (new) | `AnswerOIDC`, policy-show issuers, `oidc` feature |
| `internal/remotessh/credential.go` | unlisted keys, stdin token |
| `internal/remoteaccess` | builds the verifier, reload hook |
| `internal/remotecli/door.go` | `--id-token-file` |
| `scripts/test-remote-oidc.py` (new) | throwaway-instance drill with an inline-JWKS issuer signed by `openssl` |

## Which tests need what

| Lane | Tests |
| --- | --- |
| Ordinary CI | Tasks 1–7; tokens signed in-test with stdlib keys; JWKS over `httptest.NewTLSServer` with its client injected; stock OpenSSH door tests. |
| Privileged (`check / privileged-identity`) | Task 6 `TestInstalledOIDCSessions` (tag `serviceidentityfixture`), added to `scripts/check-identity-ci.py`. |
| Drill (staging host) | Task 9 `scripts/test-remote-oidc.py`, names `sbm5-drill-*`, output to `docs/remote-oidc-output.txt`. |

---

### Task 1: `remote_oidc` and `issuers` in the policy file (SuperBench)

**Files:** Modify `internal/activation/activation.go` (+ tests); Create `internal/remotepolicy/issuers.go`, `issuers_test.go`; Modify `internal/remotepolicy/policy.go` (accept `issuers`), `fuzz_test.go`. Commit this plan as `docs/superpowers/plans/2026-12-01-remote-bench-access-m5.md` in the same commit.

**Interfaces — Produces:**
```go
// activation
type Switches struct{ /* … */ RemoteOIDC bool } // key "remote_oidc"; Check: "remote_oidc requires remote_access"
// remotepolicy
const MaxIssuers, MaxRules, MaxRuleMatch, MaxInlineKeys = 8, 64, 8, 16
type Rule struct { ID string; Match map[string]string; Grants []KeyGrant } // ID per Ruling 7
type Issuer struct {
    Name, Issuer, Audience, JWKSURI string
    JWKS            json.RawMessage // inline set, compacted; nil with JWKSURI
    MaxTokenSeconds uint32
    Rules           []Rule
}
type Policy struct{ /* … */ Issuers []Issuer }
func (p Policy) ByIssuerName(name string) (Issuer, bool)
func (p Policy) ByIssuerURL(iss string) (Issuer, bool)
```
Inline `jwks` shape is validated in Task 2's parser; Task 1 checks it is an object with a `keys` array of 1–16 objects and stores the compact bytes. Task 2 adds a call from `Parse` to `remoteoidc`? **No** (import direction): Task 2 exposes `remoteoidc.CheckPolicy(p) error`, which `remoteaccess` calls at load and reload before serving the policy.

- [ ] **Step 1: Failing tests**
```go
func TestRemoteOIDCSwitch(t *testing.T)        // parses; refused without remote_access; String() names remote_oidc
func TestPolicyIssuers(t *testing.T)           // the Ruling 2 example parses; defaults max_token_seconds 900; rule IDs stable across parses
func TestPolicyIssuerRefusals(t *testing.T)    // table: http issuer, both/neither jwks_uri+jwks, http jwks_uri, dup name, dup issuer, 9 issuers, 65 rules, empty match, 9 match entries, match on "aud"/"exp", bad claim name, empty value, 0 grants, dup grant, max_token_seconds 59/3601, unknown field, 17 inline keys, jwks without keys
func TestRuleIDChangesWithIssuerFields(t *testing.T) // changing audience, issuer, jwks source or any rule byte changes the ID; reordering other rules does not
```
- [ ] **Step 2:** `go test ./internal/activation ./internal/remotepolicy` → FAIL.
- [ ] **Step 3:** Implement; reuse `decoder.object/array/text/whole/grant`.
- [ ] **Step 4:** `go test -race ./internal/activation ./internal/remotepolicy ./internal/architecture`; 60 s of `FuzzParse` locally; `wc -l` per package. PASS, within budget.
- [ ] **Step 5:** `git commit -m "remote: the remote_oidc switch and issuers in the policy file"`

### Task 2: `remoteoidc`: verify a token (SuperBench, security-sensitive)

**Files:** Create `internal/remoteoidc/{jws.go,jwk.go,replay.go,verifier.go}` + tests, `fuzz_test.go`; Modify `internal/architecture/architecture_test.go` (import row).

**Interfaces — Produces:**
```go
type Keys interface{ Keys(ctx context.Context, iss remotepolicy.Issuer, kid string) ([]JWK, error) } // Task 3 implements; tests fake it
type JWK struct{ Kid, Alg, Use string; Public crypto.PublicKey }
func ParseJWKS(raw []byte) ([]JWK, error)       // OKP/Ed25519, EC/P-256, RSA ≥2048; unknown kty skipped; none usable → error
func CheckPolicy(p remotepolicy.Policy) error   // every inline jwks parses with ≥1 usable key
type Identity struct {
    Issuer, Principal string
    Grants []RuleGrant   // CreatedBy per Ruling 7, Mode, Scope
    ExpiresAt time.Time  // token exp
}
type RuleGrant struct{ CreatedBy, Mode string; Scope benchlabels.Scope }
type Verifier struct{ Keys Keys; Now func() time.Time; /* replay set */ }
var ErrToken = errors.New("token not accepted"); var ErrUnavailable = errors.New("issuer keys unavailable")
type Refusal struct{ Class string } // Error() == Class; errors.Is(r, ErrToken)
func (v *Verifier) Verify(ctx context.Context, p remotepolicy.Policy, token []byte) (Identity, error)
```
`Verify`: split, size, strict header, find issuer by unverified `iss` (unknown → `Refusal{"issuer"}`), select key, verify signature, then strict claims (Ruling 3), principal (Ruling 4), lifetime, replay **last** (only a fully valid token is remembered), rule match.

- [ ] **Step 1: Failing tests**
```go
func TestVerifyEdDSA(t *testing.T); func TestVerifyES256(t *testing.T); func TestVerifyRS256(t *testing.T) // principal "acme:alice", grants from matching rules only
func TestVerifyRefusals(t *testing.T)   // Review Focus 1 table, each with its Class; HS256-with-public-key; ES256 DER signature; RSA 1024; kid miss; no kid with 2 keys; header crit; dup claim key
func TestLifetimeRefusals(t *testing.T) // expired, nbf future, iat future+61s, exp-iat > max, no exp, no iat, no sub, sub making principal invalid
func TestReplayRefused(t *testing.T)    // second Verify of same bytes → Class "replayed"; an invalid token is not remembered; entry dropped after exp+60s
func TestReplayFull(t *testing.T)       // 4096 live entries → ErrUnavailable
func TestRuleMatch(t *testing.T)        // string equal, array contains, number/bool/object never match, all entries required
func TestRefusalNeverContainsToken(t *testing.T) // for every refusal, err.Error() contains no 8-byte window of the token
func FuzzVerify(f *testing.F)           // never panics; accepted → principal valid, grants ⊆ policy
```
- [ ] **Step 2–4:** `go test -race ./internal/remoteoidc ./internal/architecture`, 60 s `FuzzVerify` locally, `wc -l`.
- [ ] **Step 5:** `git commit -m "remote: verify OIDC tokens on the standard library"`

### Task 3: JWKS sources (SuperBench)

**Files:** Create `internal/remoteoidc/jwks.go` + `jwks_test.go`.

**Interfaces — Produces:**
```go
type Source struct{ Client *http.Client; Now func() time.Time } // Client nil → Ruling 6 transport
func (s *Source) Keys(ctx context.Context, iss remotepolicy.Issuer, kid string) ([]JWK, error) // inline: parsed set; uri: cached per Ruling 6
type Status struct{ LastFetched string; Keys int; LastError string } // LastError is a class: "", "network", "status", "too_large", "redirect", "content_type", "parse"
func (s *Source) Status(name string) Status
func (s *Source) Retain(p remotepolicy.Policy) // drop caches of issuers no longer present or whose jwks_uri changed
```
- [ ] **Step 1: Failing tests** (`httptest.NewTLSServer`, its `Client()` injected):
```go
func TestJWKSFetchAndCache(t *testing.T)       // one fetch per 10 min; second issuer separate
func TestJWKSUnknownKidRefetchLimited(t *testing.T) // unknown kid refetches; again within 30 s does not
func TestJWKSLastGoodSet(t *testing.T)         // server 500 → last good set until 24 h, then ErrUnavailable
func TestJWKSFetchRefusals(t *testing.T)       // redirect, 64 KiB+1, text/html, slow > 5 s (fake clock + context), http:// never dialed
func TestJWKSInlineNoNetwork(t *testing.T)     // transport that fails the test if used
func TestRetainKeepsUnchanged(t *testing.T)
```
- [ ] **Steps 2–4:** `go test -race ./internal/remoteoidc`; `wc -l`.
- [ ] **Step 5:** `git commit -m "remote: fetch and cache issuer key sets"`

### Task 4: Issuer grants and OIDC callers (SuperBench, security-sensitive)

**Files:** Create `internal/remotegrant/issuer.go` + test, `internal/remotestate/oidc.go` + test; Modify `internal/remotestate/grants.go` (`Caller.Issuer`, `owns`), `keys.go` (`ReloadPolicy` prunes), `internal/remotegrant/grant.go` (`Covers` accepts `FromIssuer`).

**Interfaces — Produces:**
```go
// remotegrant
func IssuerCreator(issuerName, ruleID string) string        // "issuer:<name>/<rule id>"
func (g Grant) FromIssuer() bool
func IssuerGrant(createdBy, principal, mode string, scope Scope, expires time.Time) Grant // ID per Ruling 7
func (c *Cache) PutIssuer(g Grant)                          // insert or extend ExpiresAt to the later; drop expired issuer grants
func (c *Cache) PruneIssuers(keep func(createdBy string) bool)
// remotestate
type Caller struct{ UID uint32; Coordinator, Key, Issuer, Principal string }
func (m Manager) OIDCWatchGrant(id remoteoidc.Identity, key string) (WatchGrantResult, error)   // same result type WatchGrant returns
func (m Manager) OIDCWriterGrant(ctx context.Context, id remoteoidc.Identity, key string) (Grant, error)
```
`remotestate` may import `remoteoidc` only for `Identity` — **or**, to keep the import table small, take a plain struct `remotestate.OIDCIdentity{Issuer, Principal string; Grants []remotegrant.Grant}` that `remoteapi` builds. **Ruling:** the plain struct; `remotestate` does not import `remoteoidc`. Write `PutIssuer`s happen under the grant write lock before issuance; a fence on any later failure, as `KeyWriterGrant`. `ReloadPolicy` prunes issuer grants whose created-by is not `IssuerCreator(name, rule.ID)` for a rule in the new policy, and all of them when `remote_oidc` is off.

- [ ] **Step 1: Failing tests**
```go
func TestIssuerGrantIDStable(t *testing.T)         // same inputs same ID; any input changes it
func TestPutIssuerExtends(t *testing.T)            // later expiry wins; earlier never shortens
func TestIssuerGrantExpires(t *testing.T)          // Covers false after ExpiresAt
func TestOIDCCallerOwnsOnlyItsIssuer(t *testing.T) // not key-list, not coordinator, not another issuer's, yes operator grant for its principal
func TestOperatorWatchIgnoresIssuerGrant(t *testing.T) // P28 analogue
func TestOIDCWriterNeedsHolder(t *testing.T)       // holder != principal → ErrNotHolder; principal not holder-pattern → ErrForbidden
func TestReloadDropsIssuerGrants(t *testing.T)     // removed rule → its grants gone, others kept; remote_oidc off → all gone
```
- [ ] **Steps 2–4:** `go test -race ./internal/remotegrant ./internal/remotestate ./internal/architecture`; `wc -l`.
- [ ] **Step 5:** `git commit -m "remote: issuer grants that live as long as their certificate"`

### Task 5: The door's OIDC answer (SuperBench)

**Files:** Create `internal/remoteapi/oidc.go` + test; Modify `internal/remoteproto/proto.go` (+ tests, fuzz), `internal/remoteapi/policy.go`, `handler.go` (feature `oidc`, `Handler.OIDC *remoteoidc.Verifier`, `Handler.OIDCOn bool`).

**Interfaces — Produces:**
```go
// remoteproto
const OperationOIDCCredential = "oidc_credential"; const MaxDoorToken = 8 << 10
type DoorCommand struct{ OIDC bool; Mode, Key string }
func ParseDoorCommand(s string) (DoorCommand, error) // M4 grammar plus exactly "oidc read KEY" / "oidc write KEY"
type IssuerSummary struct{ Name, Issuer, Audience, JWKS string; MaxTokenSeconds uint32; Rules []RuleSummary; Status IssuerStatus } // snake_case
// remoteapi
func (h Handler) AnswerOIDC(ctx context.Context, publicKey string, cmd remoteproto.DoorCommand, token []byte) (reply []byte, exit uint32)
```
Order: `oidc_off` (switch off or no issuer) → `Verify` (errors.Is ErrToken → `invalid_token`; ErrUnavailable → `unavailable`) → grants (Ruling 7 expiry) → read/write as M4's `Answer` (`issueWatch`/`issueWriter`, `RecordCertificate`, `Extend`). Reply `KeyCredential` shape with operation `oidc_credential`.

- [ ] **Step 1: Failing tests**
```go
func TestParseDoorCommandOIDC(t *testing.T)   // ok "oidc read k", "oidc write k"; refused "oidc", "oidc  read k", "OIDC read k", "oidc delete k", "oidc read k x"
func TestOIDCDoorRead(t *testing.T)           // cert user b-<id>, principal acme:alice, grant id = issuer grant, record principal
func TestOIDCDoorWrite(t *testing.T)          // lease held for acme:alice → writer cert 7-field extension
func TestOIDCDoorCodes(t *testing.T)          // oidc_off, invalid_token, forbidden, not_holder, workspace_not_found, watchers_off, unavailable
func TestOIDCDoorNeverLeaksToken(t *testing.T) // reply and captured log contain no part of the token
func TestPolicyShowIssuers(t *testing.T)      // summary fields; inline shows "inline (1 keys)"; no key material beyond kids
func TestFeaturesOIDC(t *testing.T)
```
- [ ] **Steps 2–4:** `go test -race ./internal/remoteproto ./internal/remoteapi ./internal/architecture`; 60 s `FuzzParseDoorCommand`; `wc -l`.
- [ ] **Step 5:** `git commit -m "remote: answer an OIDC credential request"`

### Task 6: The door accepts OIDC callers, wired into benchd (SuperBench, security gate)

**Files:** Modify `internal/remotessh/credential.go` (+ tests, `openssh_linux_test.go`), `internal/remoteaccess` (build `Verifier`+`Source`, `CheckPolicy` at load and reload, `Retain` on reload, `OIDCOn`), privileged `internal/remoteaccess/oidc_privileged_linux_test.go` or a new test-only package if `remoteaccess` has no room; `scripts/check-identity-ci.py`.

**Interfaces:** `CredentialDoor` gains `OIDC() bool` and `AnswerOIDC(ctx, publicKey string, cmd remoteproto.DoorCommand, token []byte) ([]byte, uint32)`. `listedKey`: a listed key → M4 identity; unlisted and `OIDC()` → identity with no caller; else refuse. `requests`: an `oidc` command reads stdin to EOF (≤ `MaxDoorToken`), then answers; an unlisted identity running a non-`oidc` command is refused `forbidden` without reading.

- [ ] **Step 1: Failing tests**
```go
func TestUnlistedKeyRefusedWhenOIDCOff(t *testing.T)
func TestUnlistedKeyOnlyOIDC(t *testing.T)     // Review Focus 5 list; launcher never called; no session row
func TestOIDCStdinBounds(t *testing.T)         // 8 KiB+1 → invalid_request; no EOF → closed at the door timeout
func TestOIDCOpenSSHReadAndWatch(t *testing.T) // stock ssh: get cert via `ssh … oidc read k < token`, then `ssh -i id b-<id>@… git log` works, touch fails
func TestReloadCutsIssuerSessions(t *testing.T) // Review Focus 4, within 2 s; key-list session survives
func TestInstalledOIDCSessions(t *testing.T)   // privileged, tag serviceidentityfixture: installed benchd, inline-JWKS issuer, read + write + rule removal
```
- [ ] **Steps 2–4:** `go test -race ./internal/remotessh ./internal/remoteaccess ./internal/architecture`; the privileged test on the staging host's fixture at the branch head; `wc -l` (budgets!).
- [ ] **Step 5:** `git commit -m "remote: the door certifies keys for OIDC callers"`

### Task 7: `remote-credential --remote --id-token-file` (SuperBench)

**Files:** Modify `internal/remotecli/cli.go`, `door.go` (+ tests).
`--id-token-file FILE` (or `-` for stdin) needs `--remote`; reads ≤ 8 KiB, refuses a file readable by group/other (`chmod 600`), sends `oidc <mode> KEY` with the token as ssh's stdin. Usage string updated in `remotecli` only.

- [ ] Tests: `TestIDTokenFileNeedsRemote`, `TestIDTokenFileModeRefused`, `TestIDTokenOnStdinNotArgv` (fake `ssh` on PATH records argv and stdin: token only on stdin), `TestIDTokenTooLarge`.
- [ ] `go test -race ./internal/remotecli`; commit `remote: remote-credential takes an OIDC token`.

### Task 8: Security review (gate)

A fresh reviewer on the most capable model reads Tasks 2, 3, 4, 6 against Review Focus 1–5 and Rulings 3–9: JWS parsing, algorithm confusion, key selection, replay, fetch bounds, grant ownership, door pre-auth surface. Findings fixed before Task 9.

### Task 9: Privileged OIDC drill on the staging host (SuperBench)

`scripts/test-remote-oidc.py`, modelled on `scripts/test-remote-keys.py`: throwaway container and benchd (`sbm5-drill-*`), an inline-JWKS issuer whose Ed25519 key `openssl genpkey` makes and whose tokens `openssl pkeyutl -sign -rawin` signs. Checks: read cert → `git log` ok, `touch` refused; write cert with lease held for `drill:alice`; replay refused; wrong audience refused; expired refused; rule removal + reload cuts within 2 s; `remote_oidc` off → unlisted key refused. Records `docs/remote-oidc-output.txt` with placeholders. Commit `remote: OIDC drill`.

### Task 10: Docs, upgrade notes and CHANGELOG (SuperBench)

`docs-site` remote-access concept page and pilot guide: issuers, rules, `remote_oidc`, token on stdin, single use, JWKS behaviour, Accounts as one example issuer (generic wording), `--id-token-file`, rollback hazard; security-model page; CHANGELOG `## Unreleased`. `docs-site` build + `honesty.mjs`. Commit `docs: OIDC issuers`.

### Task 11: Treaty pins (treaty, parallel after Task 5)

`schemas/superbench/remote-door-command.v1.json` (add `oidc` forms; token on stdin noted), `remote-door-response.v1.json` (operation `oidc_credential`, code `oidc_off`, `invalid_token`), `remote-policy-response.v1.json` (`issuers` summary), feature `oidc`; fixture `fixtures/superbench-api/remote-oidc.json`; identity corpus `token_claims.json` `ent` enum adds `superbench`. `bun run check`. PR `superbench/remote-oidc`; after merge, release prep v0.0.25.

### Task 12: Accounts: SuperBench audiences (Accounts, operator-reviewed)

Per the recon: `src/products/registry.ts` (`"superbench"` in `PRODUCT_IDS`; `parseSuperbenchHosts(raw)` accepting `name=https-origin` pairs, names `^[a-z0-9-]{1,40}$`, unset → none; product entry with `audiences` from it, no web or CLI clients), `src/config.ts` (`SUPERBENCH_HOSTS`, `loadRegistry`), `scripts/service.ts` (3 call sites), `src/pages/products.tsx` (`TAGLINES`), `deploy/staging/products.json`, seed migration `0015_seed_superbench_entitlement.sql` (+ journal), tests (`registry`, `config`, `entitlements`, `pages-*`, `token-fixture`), treaty dependency bump to v0.0.25, issuer contract §1 resources table row "SuperBench host: one audience per host, from `SUPERBENCH_HOSTS`". Run the repo's CI commands. PR `feat/superbench-audiences` (needs the treaty release first). Production env gets `SUPERBENCH_HOSTS` with the production bench host's opaque audience; staging env the staging host's.

### Task 13: `fleet token` (AgentPod)

`apps/node-agent/cmd/agentpod-fleet`: `fleet token --audience URL`, Ruling 14; uses `fleetcred` exchange with the given audience instead of the stored one. Tests: refuses a TTY stdout, refuses a non-https audience, posts the given audience, prints only the token. Run the repo's CI; PR `feat/fleet-token`.

### Task 14: Staging deployment and test on the staging host

Install the branch build on the staging bench host. Accounts staging must have the staging host's audience. Policy: issuer `accounts` → staging Accounts, `jwks_uri` from its discovery, rule `{"match":{"sub":"<operator prn on staging>"},"grants":[read label:sbm5=1]}`. From the staging host (staging CLIs): `fleet token --audience <aud> | bench workspace remote-credential --remote … --id-token-file - KEY` → read works; replay of the same token refused; a token for another audience (the hub's) refused; lease held for `accounts:<prn>` → write works; rule removed + reload → sessions cut within 2 s; doctor PASS; a staging card runs a remote stage. Clean up by recorded names; leave `remote_oidc` on with the issuer and no rules.

### Task 15: Production release and check on the production bench host

Releases in order (operator tags): treaty v0.0.25, Accounts (tag after merge), SuperBench v0.0.6, AgentPod (fleet). Upgrade the production bench host as for v0.0.5 (checksums, backups, `.pre-v0.0.6` copies). Policy: issuer `accounts` (production), audience = the production bench host's opaque audience, **no rules**; operator socket grant for `accounts:<operator prn>` read on a test bench with `--expires 1h`. From the laptop: `fleet token --audience … | bench … --id-token-file -` → `git log` works, `touch` refused; grant removal cuts within 2 s; replay refused; audit rows show principal and no token; doctor 24 PASS; a real card through the remote stage. Evidence on the SuperBench PR. Posture after: `remote_oidc` on, issuer kept, no rules, no grants.

## Test plan against the design

OIDC bullet: "verifies it against the issuer's published keys" → Tasks 2, 3; "maps the configured claim (subject, and group or role claims) to a principal" → Rulings 4, 7, Task 2 `TestRuleMatch`; "applies the same grants" → Task 4; "Off unless an issuer is configured. No issuer is trusted by default" → Task 1, Task 6 `TestUnlistedKeyRefusedWhenOIDCOff`; "neither bypasses leases" → Task 4 `TestOIDCWriterNeedsHolder`; §8 off → Tasks 1, 6.
