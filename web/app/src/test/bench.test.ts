import { expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { BENCH, item, now, ok, render, serve } from './fixtures';

const held = (key: string) => ({
  ...now(key), availability: 'held', holder: { name: 'agent-writer', source: 'agent', agent: 'writer', display: 'agent:writer' },
  held_since: { status: 'known', at: '2026-12-03T09:00:00Z' },
});

function bench() {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [item('b1')], complete: true }),
    'k/b1/now': () => ok('now', held('b1')),
    'k/b1/changes': () => ok('diff', { key: 'b1', bench_id: BENCH, compare: 'worktree_base', complete: true, files: [] }),
  });
  history.replaceState(null, '', '/k/b1/changes');
  return render(App, {});
}

// The bench head: the key as the page's title, its state as a StateLabel, the
// holder in the Now FactList and the bench id in a CopyId.
test('TestBenchHeadUsesVibekitParts', async () => {
  const page = bench();
  await vi.waitFor(() => expect(page.querySelector('.vk-factlist')).not.toBeNull());
  expect(page.querySelector('h1')?.textContent).toBe('b1');
  expect(page.querySelector('.vk-pagehead__crumbs')?.textContent).toContain('Benches');
  expect(page.querySelector('.vk-statelabel')?.textContent).toContain('held');
  const facts = page.querySelector('.sb-now .vk-factlist')!.textContent ?? '';
  expect(facts).toContain('Holder');
  expect(facts).toContain('agent:writer');
  expect(facts).toContain('Last write');
  expect(page.querySelector('.vk-copyid')?.textContent).toContain(BENCH.slice(0, 8));
});

// The tabs are vibekit's Tabs, the same five, each a link to its page.
test('TestBenchTabsAreVibekitTabs', async () => {
  const page = bench();
  await vi.waitFor(() => expect(page.querySelector('.vk-factlist')).not.toBeNull());
  const tabs = [...page.querySelectorAll<HTMLAnchorElement>('[class*="vk-tabs"] a')];
  expect(tabs.map((a) => a.textContent?.trim())).toEqual(['Changes', 'Timeline', 'Files', 'Logs', 'Terminal']);
  expect(tabs.map((a) => a.getAttribute('href'))).toEqual(['/k/b1/changes', '/k/b1/timeline', '/k/b1/files', '/k/b1/logs', '/k/b1/terminal']);
});

// Read-only: no control on the page takes the bench over or watches a terminal that is not there.
test('TestNoTakeOver', async () => {
  const page = bench();
  await vi.waitFor(() => expect(page.querySelector('.vk-factlist')).not.toBeNull());
  expect(page.textContent).not.toMatch(/take over/i);
  const buttons = [...document.querySelectorAll('button')].map((b) => b.textContent?.trim() ?? '');
  expect(buttons.some((b) => /take over|watch terminal/i.test(b))).toBe(false);
});
