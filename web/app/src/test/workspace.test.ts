import { flushSync } from 'svelte';
import { expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { parseRoute } from '../lib/route';
import { item, now, ok, render, serve } from './fixtures';

// A workspace front's /api/benches is its own merged list, not an observation.
const merged = (rows: [string, ReturnType<typeof item>][], unreachable: string[] = []) =>
  [200, { benches: rows.map(([host, bench]) => ({ host, bench })), unreachable, observed_at: '2026-12-03T10:00:00Z' }] as [number, unknown];
const totals = (label: string) => ok('host', { host: { id: 'host-1', label }, disk: { used: { status: 'unavailable' }, available: { status: 'unavailable' }, total: { status: 'unavailable' } }, benches: 2, benches_held: 1 });

// A bench is a table row; an unreachable host is one calm line under the table.
const rows = (page: HTMLElement) => [...page.querySelectorAll('tbody tr, .sb-quiet')].map((r) => r.textContent ?? '');
// The host filter: vibekit's Segmented, a radio group named Host.
const hostFilter = (page: HTMLElement) => page.querySelector<HTMLElement>('[role="radiogroup"][aria-label="Host"]');
const hostChoices = (page: HTMLElement) => [...hostFilter(page)!.querySelectorAll<HTMLElement>('[role="radio"]')];
function pickHost(page: HTMLElement, label: string) {
  hostChoices(page).find((r) => r.textContent?.trim() === label)!.click();
  flushSync();
}

test('TestPickerFiltersTheListByHost', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => merged([['east', item('e1')], ['west', item('w1')], ['west', item('w2')]]),
    'h/east/host': () => totals('east-box'),
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(rows(page)).toHaveLength(3));
  const links = [...page.querySelectorAll('tbody a')].map((a) => a.getAttribute('href'));
  expect(links).toEqual(['/h/east/k/e1/changes', '/h/west/k/w1/changes', '/h/west/k/w2/changes']);
  await vi.waitFor(() => expect(page.querySelectorAll('.sb-tiles')).toHaveLength(1));
  expect(hostChoices(page).map((o) => o.textContent?.trim())).toEqual(['All hosts', 'east', 'west']);

  pickHost(page, 'west');
  expect(rows(page)).toHaveLength(2);
  expect(rows(page).join()).not.toContain('e1');
  // Only east returned totals, and they are hidden while west is picked.
  expect(page.querySelector('.sb-tiles')).toBeNull();
  pickHost(page, 'All hosts');
  expect(page.querySelectorAll('.sb-tiles')).toHaveLength(1);
});

test('TestUnreachableHostIsOneCalmRow', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => merged([['east', item('e1')]], ['west']),
    'h/east/host': () => [404, { error: 'not_found', principal: 'ada' }],
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(rows(page)).toHaveLength(2));
  const quiet = page.querySelectorAll('.sb-quiet');
  expect(quiet).toHaveLength(1);
  expect(quiet[0]!.textContent).toContain('west is unreachable');
  expect(page.querySelector('[role="alert"], .vk-notice')).toBeNull();
  expect(page.querySelector('.sb-tiles')).toBeNull(); // east gave no totals: none shown
  expect(hostChoices(page).map((o) => o.textContent?.trim())).toEqual(['All hosts', 'east', 'west']);
});

test('TestHostileHostNamesRenderAsText', async () => {
  const bad = '<img src=x onerror=alert(1)>';
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => merged([[bad, item('b1', { host: { id: 'h', label: '"><script>alert(1)</script>' } })]], ['<b>down</b>']),
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(rows(page)).toHaveLength(2));
  expect(page.textContent).toContain(bad);
  expect(page.textContent).toContain('<b>down</b>');
  expect(page.querySelector('img, script, b')).toBeNull();
  expect(page.querySelector('tbody a')!.getAttribute('href')).toBe(`/h/${encodeURIComponent(bad)}/k/b1/changes`);
});

test('TestHostQualifiedBenchPageReadsThatHost', async () => {
  const calls = serve({
    me: () => [200, { principal: 'ada' }],
    'h/east/benches': () => ok('inventory', { items: [item('b1')], complete: true }),
    'h/east/k/b1/now': () => ok('now', now('b1')),
    'h/east/k/b1/changes': () => ok('diff', { key: 'b1', bench_id: item('b1').bench_id, compare: 'worktree_base', complete: true, files: [] }),
  });
  history.replaceState(null, '', '/h/east/k/b1/changes');
  expect(parseRoute('/h/east/k/b1/files/api/a.ts')).toMatchObject({ name: 'bench', host: 'east', key: 'b1', tab: 'files', rest: ['api', 'a.ts'] });
  const page = render(App, {});
  await vi.waitFor(() => expect(calls).toContain('h/east/k/b1/now'));
  expect(calls.every((c) => c === 'me' || c.startsWith('h/east/'))).toBe(true);
  expect(page.querySelector('.vk-pagehead__crumbs')!.textContent).toContain('east');
  expect(hostFilter(page)).toBeNull();
});

test('TestStandaloneShowsNoPicker', async () => {
  const calls = serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [item('b1')], complete: true }),
    host: () => [404, { error: 'not_found', principal: 'ada' }],
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(rows(page)).toHaveLength(1));
  expect(hostFilter(page)).toBeNull();
  expect(page.querySelectorAll('thead th')).toHaveLength(6); // no host column
  expect(page.querySelector('tbody a')!.getAttribute('href')).toBe('/k/b1/changes');
  expect(calls).toContain('host');
});

test('TestTransientErrorsDoNotFlipMode', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  let n = 0;
  const calls = serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => (++n === 1 ? [500, { error: 'boom' }] : n === 2 ? [200, '<html>proxy</html>' as unknown] : merged([['east', item('e1')]])),
    'h/east/host': () => [404, { error: 'not_found', principal: 'ada' }],
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(calls.filter((c) => c === 'benches')).toHaveLength(1));
  vi.advanceTimersByTime(10_000);
  await vi.waitFor(() => expect(calls.filter((c) => c === 'benches')).toHaveLength(2));
  vi.advanceTimersByTime(10_000);
  await vi.waitFor(() => expect(rows(page)).toHaveLength(1));
  // Still a workspace front: its rows link to their host.
  expect(page.querySelector('tbody a')!.getAttribute('href')).toBe('/h/east/k/e1/changes');
  // The 404 totals answer is remembered: not asked again on the next poll.
  vi.advanceTimersByTime(10_000);
  await vi.waitFor(() => expect(calls.filter((c) => c === 'benches')).toHaveLength(4));
  expect(calls.filter((c) => c === 'h/east/host')).toHaveLength(1);
});

test('TestStandaloneProbesOnce', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  const calls = serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [item('b1')], complete: true }),
    host: () => [404, { error: 'not_found', principal: 'ada' }],
  });
  history.replaceState(null, '', '/');
  render(App, {});
  await vi.waitFor(() => expect(calls.filter((c) => c === 'benches')).toHaveLength(2)); // probe + page 1
  vi.advanceTimersByTime(10_000);
  await vi.waitFor(() => expect(calls.filter((c) => c === 'benches')).toHaveLength(3)); // page 1 only
});

// One host on a workspace front: nothing to tell apart, so no host filter
// and no host column; several hosts get both.
test('TestHostFilterAndColumnOnlyWithSeveralHosts', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => merged([['east', item('e1')]]),
    'h/east/host': () => totals('east-box'),
  });
  history.replaceState(null, '', '/');
  const one = render(App, {});
  await vi.waitFor(() => expect(rows(one)).toHaveLength(1));
  expect(hostFilter(one)).toBeNull();
  expect([...one.querySelectorAll('thead th')].map((th) => th.textContent?.trim())).toEqual(['Bench', 'Phase', 'Holder', 'Held for', 'Size', 'Last checkpoint']);
  // The host's totals are a FigureRow.
  await vi.waitFor(() => expect(one.querySelector('.sb-tiles .vk-figurerow')).not.toBeNull());
  expect(one.querySelector('.sb-tiles')!.textContent).toContain('Held now');
});

test('TestSeveralHostsShowTheHostColumn', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => merged([['east', item('e1')], ['west', item('w1')]]),
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(rows(page)).toHaveLength(2));
  expect(hostFilter(page)).not.toBeNull();
  expect([...page.querySelectorAll('thead th')].map((th) => th.textContent?.trim())).toContain('Host');
  expect(page.querySelector('.vk-datatable__table')).not.toBeNull();
});

test('TestNoBenchesIsAnEmptyState', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [], complete: true }),
    host: () => [404, { error: 'not_found', principal: 'ada' }],
  });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.textContent).toContain('No benches you can see'));
  expect(page.textContent).toContain("Your grants on this host cover no bench yet. The host's operator gives grants.");
  expect(page.querySelector('.vk-emptystate, [class*="vk-empty"]')).not.toBeNull();
});

// A bench page's crumbs: only the key is the current page; the host's crumb
// opens the list filtered to that host.
test('TestHostCrumbOpensTheFilteredList', async () => {
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => merged([['east', item('e1')], ['west', item('w1')]]),
    'h/west/benches': () => ok('inventory', { items: [item('w1')], complete: true }),
    'h/west/k/w1/now': () => ok('now', now('w1')),
    'h/west/k/w1/changes': () => ok('diff', { key: 'w1', bench_id: item('w1').bench_id, compare: 'worktree_base', complete: true, files: [] }),
  });
  history.replaceState(null, '', '/h/west/k/w1/changes');
  const page = render(App, {});
  const crumbs = await vi.waitFor(() => {
    const c = page.querySelector('.vk-pagehead__crumbs');
    if (!c) throw new Error('no crumbs yet');
    return c;
  });
  expect([...crumbs.querySelectorAll('[aria-current="page"]')].map((c) => c.textContent)).toEqual(['w1']);
  const west = [...crumbs.querySelectorAll('a')].find((a) => a.textContent === 'west')!;
  expect(west.getAttribute('href')).toBe('/?host=west');
  west.click();
  flushSync();
  await vi.waitFor(() => expect(rows(page)).toHaveLength(1));
  expect(rows(page).join()).toContain('w1');
  expect(hostChoices(page).find((r) => r.getAttribute('aria-checked') === 'true')?.textContent?.trim()).toBe('west');
});
