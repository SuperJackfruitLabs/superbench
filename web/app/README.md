# SuperBench web: the page app

The read-only pages `bench-web` serves: the bench list and a bench's Changes,
Timeline, Files and Logs. Svelte 5 and Vite, composed in vibekit's frame
(`@superjackfruitlabs/vibekit-ui`: AppShell, AppNav and the page components, as
SuperPipeline's web app composes them; `src/shell/`). Daylight is the default
vibe. The built
files are committed under `internal/webui/dist` and embedded in `bench-web`,
so `go build ./...` needs no Node. `scripts/check-webui.sh` rebuilds them and
fails if the committed copy differs.

- `npm ci && npm run build` builds into `internal/webui/dist`.
- `npx vitest run` runs the page tests (`src/**/*.test.ts`).
- `node --test web/app/src/lib/*.test.mjs` (from the repository root) runs the
  codec tests.

Every data call goes to bench-web's same-origin `/api/*` routes, which relay
one observation each to `benchd`. A 404 from any of them is the no-access page.

## The observation codec

`src/lib/contract` mirrors the proposed treaty contract
`superbench.observation.v1` (schemas, fixtures and the generated codec);
`src/lib/reader-contract.mjs` checks every reply against it and the request it
answers before the page reads it. Models expose display fields only; unknown
time and storage stay explicit, never invented.

Refresh the mirror deliberately with `node scripts/sync-reader-contract.mjs
--source /absolute/clean/treaty` after reviewing the owner revision and fixture
pins. Node is a development tool, not a CLI or daemon runtime dependency.
