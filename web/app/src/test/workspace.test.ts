import { flushSync } from 'svelte';
import { expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { parseRoute } from '../lib/route';
import { item, now, ok, render, serve } from './fixtures';

// A workspace front's /api/benches is its own merged list, not an observation.
const merged = (rows: [string, ReturnType<typeof item>][], unreachable: string[] = []) =>
  [200, { benches: rows.map(([host, bench]) => ({ host, bench })), unreachable, observed_at: '2026-12-03T10:00:00Z' }] as [number, unknown];
const totals = (label: string) => ok('host', { host: { id: 'host-1', label }, disk: { used: { status: 'unavailable' }, available: { status: 'unavailable' }, total: { status: 'unavailable' } }, benches: 2, benches_held: 1 });

const rows = (page: HTMLElement) => [...page.querySelectorAll('tbody tr')].map((r) => r.textContent ?? '');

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
  const select = page.querySelector('select')!;
  expect([...select.options].map((o) => o.value)).toEqual(['', 'east', 'west']);

  select.value = 'west';
  select.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
  expect(rows(page)).toHaveLength(2);
  expect(rows(page).join()).not.toContain('e1');
  // Only east returned totals, and they are hidden while west is picked.
  expect(page.querySelector('.sb-tiles')).toBeNull();
  select.value = '';
  select.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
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
  const quiet = page.querySelectorAll('tr.sb-quiet');
  expect(quiet).toHaveLength(1);
  expect(quiet[0]!.textContent).toContain('west is unreachable');
  expect(page.querySelector('[role="alert"], .vk-notice')).toBeNull();
  expect(page.querySelector('.sb-tiles')).toBeNull(); // east gave no totals: none shown
  expect([...page.querySelector('select')!.options].map((o) => o.value)).toEqual(['', 'east', 'west']);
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
  expect(page.querySelector('.sb-crumbs')!.textContent).toContain('east');
  expect(page.querySelector('select')).toBeNull();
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
  expect(page.querySelector('select')).toBeNull();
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
  expect(page.querySelector('select')).not.toBeNull();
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
