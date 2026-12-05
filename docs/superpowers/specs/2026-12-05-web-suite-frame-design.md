# SuperBench web in the suite frame: design

Approved 2026-12-05 by the operator ("Looks much better. Start implementing.") from the mockups on
the SuperBench Web canvas, page "v2 · Suite frame" (https://claude.ai/artifact/FgdB4VPCbJ5aWDYJ2faYMb#page-v2).

## Intent

SuperBench web works but does not look like a sibling of the other suite apps. It has its own
96-line layout instead of vibekit's `AppShell` and `AppNav`, a cyan square instead of the
SuperBench mark, a hand-built bench list, and components that render distorted (the appearance
dialog is the operator's named example). The goal is parity: SuperBench web composes vibekit's frame
and components the way SuperPipeline's web app does, so it reads as the same suite.

## Goals

- Every page sits in vibekit's `AppShell` with `AppNav` (rail with the SuperBench mark, the
  account menu on the initials with name, Dark theme, Appearance… and Sign out; Appearance in the
  rail foot), `Masthead` and `StatusLine`, composed as SuperPipeline's `ShellView` does.
- Pages use vibekit components: `PageHead`, `SectionHeader`, `FigureRow` (host totals),
  `DataTable` (bench list, phone cards), `Segmented` (filters, including the host filter on a
  workspace front), `Tabs`, `FactList`, `StateLabel`, `CopyId`, `Notice`, `EmptyState`, `Button`,
  `Menu`, `Dialog`, `AppearancePicker`.
- The appearance dialog matches SuperPipeline's `AppearanceDialog` (sectioned Dialog, Close label,
  lead line, Done button) and renders undistorted under bench-web's real security headers.
- Phone width follows `AppShell`'s phone pattern (PhoneHeader, page, PhoneTabBar).
- Default appearance: **Daylight** (vibekit's `DEFAULT_APPEARANCE`, as SuperPipeline). The
  SuperBench accent stays cyan (`data-accent="cyan"`, `data-product="superbench"`) in every vibe.
- The sign-in, sign-in error and no-access pages look like the signed-out frame. The sign-in pages
  are rendered by bench-web's Go templates (`internal/webserver/signin.go`), so they get a static
  stylesheet built with the app and the same frame markup; their behaviour does not change.

## Non-goals

- Live (the Now panel stream, Terminal tab, `bench attach`) and "needs a person": drawn on the
  canvas, built in their own plans (web design steps 5 and 6) on this frame.
- Any writing from the web. Read-only stays.
- A Hosts page. The mockups' "Hosts" rail item is dropped (operator review correction): the rail
  has Benches only; hosts are a filter and the totals.
- New vibekit components. If a needed piece is missing (code, diff, tree, log and terminal panes),
  SuperBench keeps its own CSS built only from vibekit tokens.

## Anti-goals

- Commands that do not exist. Every command shown on a page is a real `bench` command (the
  mockups invented `bench web check-issuer`, `bench web key-link` and possibly `bench lease take`;
  they are corrections, not copy).
- Loosening `script-src`. Scripts stay `'self'` only.
- Behaviour changes hidden in a restyle: routes, polling, keys, reads, grants and refusals stay as
  they are, and the existing tests keep passing unchanged except where markup selectors must move.

## Constraints

- vibekit `@superjackfruitlabs/vibekit-ui` 0.0.21 (latest release; main has no unreleased
  commits). No other new dependency.
- bench-web's CSP is `style-src 'self'`. Inline `style="…"` attributes are blocked by it. If
  vibekit's components need inline styles (the likely cause of the distortion), allow
  `style-src 'self' 'unsafe-inline'` and nothing else; state the reason in `headers.go` and the
  bench-web reference. Style injection cannot run script, and every other directive stays.
- The built app is committed under `internal/webui/dist`; `scripts/check-webui.sh` must pass.
- No real host, agent, team or person names in tests or docs.

## Approaches

A. Mockups first, then rebuild on vibekit's frame (chosen by the operator).
B. Rebuild directly on AppShell and review on staging (rejected: layout seen late, Live/needs-a-person
   screens designed later).
C. Fix only visible defects (rejected: no parity).

## Left to the builder

- The mockups' composition file is a starting point (`Screen.svelte` from the canvas build), but the
  real app composes SuperPipeline's patterns from its source; where they differ, SuperPipeline wins.
- How the Go-rendered sign-in pages load the frame stylesheet (a Vite-emitted CSS asset with a
  stable name, or a small hand file in dist) as long as it is served by bench-web under its CSP.
