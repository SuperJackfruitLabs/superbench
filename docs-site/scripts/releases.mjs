// The releases the docs may name. A version is released when CHANGELOG.md, one directory up from
// docs-site/, has a stamped section for it (`## vX.Y.Z — YYYY-MM-DD`, written by the release-prep
// script before the tag) dated today or earlier. `## Unreleased`, an undated heading, a pre-release
// suffix or a future date does not count. The honesty rules refuse any other version number.
//
// DOCUMENTED is the release these docs describe: the newest stamped release in CHANGELOG.md. The
// banner, the site description, llms.txt and the sidebar's install entry take it from here, and
// check-copy requires it on every page, so the release-prep PR that stamps CHANGELOG.md moves the
// docs with it, and the home page renders it (llms-full.txt must name it). Entries under
// `## Unreleased` are on `main` but not in DOCUMENTED. Other pages do not write the current version:
// they say "the latest release", and the banner names it.
import { existsSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

export const REPO = 'https://github.com/SuperJackfruitLabs/superbench';
export const releaseUrl = (tag) => `${REPO}/releases/tag/${tag}`;

// Next to this file when Node runs it (the checks); from docs-site/ when Astro has bundled it into
// a prerender chunk under dist/, where import.meta.url no longer points here. npm runs the build
// from docs-site/, and so does scripts/deploy-sites.sh.
const changelog = [fileURLToPath(new URL('../../CHANGELOG.md', import.meta.url)), resolve(process.cwd(), '../CHANGELOG.md')]
  .find((p) => existsSync(p) && readFileSync(p, 'utf8').startsWith('# Changelog'))
  ?? fileURLToPath(new URL('../../CHANGELOG.md', import.meta.url));

const parts = (tag) => tag.slice(1).split('.').map(Number);
const newer = (a, b) => {
  const [x, y] = [parts(a.tag), parts(b.tag)];
  return y[0] - x[0] || y[1] - x[1] || y[2] - x[2];
};

/** Released tags, newest version first, as [{ tag: 'v0.0.1', date: '2026-11-22' }]. */
export function releases(text = readFileSync(changelog, 'utf8'), today = new Date().toISOString().slice(0, 10)) {
  return [...text.matchAll(/^## (v\d+\.\d+\.\d+) — (\d{4}-\d{2}-\d{2})\s*$/gm)]
    .map((m) => ({ tag: m[1], date: m[2] }))
    .filter((r) => r.date <= today)
    .sort(newer);
}

/** The released versions with and without their "v", for matching copy ("v0.0.1", "0.0.1"). */
export function releasedVersions(list = releases()) {
  return new Set(list.flatMap((r) => [r.tag, r.tag.slice(1)]));
}

/** The newest stamped release, or null when CHANGELOG.md has none. */
export const latest = (list = releases()) => list[0] ?? null;

/** The release these docs describe, as { tag, date }. Throws when nothing is released. */
export const DOCUMENTED_RELEASE = latest() ?? (() => {
  throw new Error('releases.mjs: CHANGELOG.md has no stamped release (## vX.Y.Z — YYYY-MM-DD) for the docs to describe');
})();
export const DOCUMENTED = DOCUMENTED_RELEASE.tag;
