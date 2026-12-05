import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { BENCH, item, now, ok, render, serve } from './fixtures';
import { media } from './setup';

// Generated ids, as an agent's benches carry them.
const CP = 'cp_9c6d428f1ededa602dab9ad239a2350724a4671dd189be7600ebffc083875605';
const HOLDER = 'cp_c130cdc2b423e1562dae8930ec0bcdee33bf4de7272b46af10932e780304d9c2';
const totals = (label: string) => ok('host', { host: { id: 'local', label }, disk: { used: { status: 'unavailable' }, available: { status: 'unavailable' }, total: { status: 'unavailable' } }, benches: 7, benches_held: 6 });

function generatedBench() {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [item(CP, { member_names: ['sandbox'] })], complete: true }),
    [`k/${CP}/now`]: () => ok('now', { ...now(CP), availability: 'held', holder: { name: HOLDER, source: 'unknown', display: HOLDER } }),
    [`k/${CP}/changes`]: () => ok('diff', { key: CP, bench_id: BENCH, compare: 'worktree_base', complete: true, files: [] }),
  });
  history.replaceState(null, '', `/k/${CP}/changes`);
  return render(App, {});
}

// A generated key is not the title: the bench is named by its repositories, in the masthead,
// the page heading and the last crumb. The key moves under the title, shortened, with the full
// key on hover and copied whole; the holder's generated id is shortened the same way.
test('TestGeneratedKeyIsASubtitle', async () => {
  const page = generatedBench();
  await vi.waitFor(() => expect(page.querySelector('h1')?.textContent).toBe('sandbox'));
  expect(page.querySelector('.vk-masthead')?.textContent).toContain('sandbox');
  expect([...page.querySelectorAll('.vk-pagehead__crumbs [aria-current="page"]')].map((c) => c.textContent)).toEqual(['sandbox']);
  const key = [...page.querySelectorAll('.vk-copyid__id')].find((c) => c.getAttribute('title') === CP);
  expect(key?.textContent).toBe('cp_9c6d42…3875605');
  const holder = page.querySelector(`.sb-now [title="${HOLDER}"]`);
  expect(holder?.textContent).toBe('cp_c130cd…304d9c2');
  // The full ids are nowhere in the page's words.
  expect(page.textContent).not.toContain(CP);
  expect(page.textContent).not.toContain(HOLDER);
});

// A chosen key stays the title.
test('TestChosenKeyStaysTheTitle', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [item('claude-sbm2-spike', { member_names: ['sandbox'] })], complete: true }),
    'k/claude-sbm2-spike/now': () => ok('now', now('claude-sbm2-spike')),
    'k/claude-sbm2-spike/changes': () => ok('diff', { key: 'claude-sbm2-spike', bench_id: BENCH, compare: 'worktree_base', complete: true, files: [] }),
  });
  history.replaceState(null, '', '/k/claude-sbm2-spike/changes');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.querySelector('.sb-byline')?.textContent).toContain('sandbox'));
  expect(page.querySelector('h1')?.textContent).toBe('claude-sbm2-spike');
});

// At phone width the phone header's h1 carries the readable title, and the tabs sit in the
// one-row box (app.css: .sb-tabs scrolls sideways, its tabs never wrap).
test('TestPhoneBenchTitleAndTabs', async () => {
  media.phone = true;
  try {
    const page = generatedBench();
    await vi.waitFor(() => expect(page.querySelector('.vk-factlist')).not.toBeNull());
    expect([...document.querySelectorAll('h1')].map((h) => h.textContent?.trim())).toEqual(['sandbox']);
    expect(page.querySelector('.sb-tabs > .vk-tabs')).not.toBeNull();
  } finally {
    media.phone = false;
  }
});

// The list: a generated key's row is named by its repositories with the key shortened under
// it (full on hover), the holder shortened, and the local host's tile reads "this host".
test('TestListShortensGeneratedIds', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [
      item('claude-sbm2-spike', { bench_id: 'f'.repeat(32), member_names: ['app', 'lib'] }),
      item(CP, { member_names: ['sandbox'], availability: 'held', holder: { name: HOLDER, source: 'unknown', display: HOLDER } }),
    ], complete: true }),
    host: () => totals('This host'),
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.querySelectorAll('tbody tr')).toHaveLength(2));
  // The list comes in key order: the chosen key first.
  const [second, first] = [...page.querySelectorAll('tbody tr')];
  expect(first!.querySelector('.sb-benchcell')?.getAttribute('title')).toBe(CP);
  expect(first!.querySelector('.sb-name')?.textContent).toBe('sandbox');
  expect(first!.querySelector('.sb-benchcell')?.textContent).toContain('cp_9c6d42…3875605');
  expect(first!.querySelector(`.sb-holder[title="${HOLDER}"]`)?.textContent).toBe('cp_c130cd…304d9c2');
  expect(second!.querySelector('.sb-key')?.textContent).toBe('claude-sbm2-spike');
  expect(page.querySelector('tbody')?.textContent).not.toContain(CP);
  await vi.waitFor(() => expect(page.querySelector('.sb-tiles')?.textContent).toContain('Benches on this host'));
});

// The rules that keep names whole and the tabs in one row; jsdom draws no layout, so the
// stylesheet itself is pinned (the browser check is in the change's report).
test('TestLayoutRulesArePinned', () => {
  const css = readFileSync(join(process.cwd(), 'src/app.css'), 'utf8');
  expect(css).toMatch(/\.vk-datatable__table \.sb-key \{[^}]*white-space: nowrap/);
  expect(css).toMatch(/\.sb-holder \{[^}]*max-width:/);
  expect(css).toMatch(/\.sb-holder\.sb-mono \{[^}]*white-space: nowrap/);
  expect(css).toMatch(/\.vk-datatable__card dl \{[^}]*align-items: baseline/);
  expect(css).toMatch(/\.sb-tabs \{[^}]*overflow-x: auto/);
  expect(css).toMatch(/\.sb-tabs \.vk-tabs \{[^}]*flex-wrap: nowrap/);
});
