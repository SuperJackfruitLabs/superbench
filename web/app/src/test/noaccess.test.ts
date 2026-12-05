import { expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { BENCH, item, noAccess, now, ok, render, serve } from './fixtures';

const grant = 'bench workspace remote-grant --socket /run/superbench/benchd.sock add --principal ada b1';

test('TestLapsedGrantShowsNoAccess', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  let lapsed = false;
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => (lapsed ? noAccess() : ok('inventory', { items: [item('b1')], complete: true })),
    'k/b1/now': () => (lapsed ? noAccess() : ok('now', now('b1'))),
    'k/b1/timeline': () => (lapsed ? noAccess() : ok('timeline', { key: 'b1', bench_id: BENCH, coverage: 'retained', dropped: 0, complete: true,
      items: [{ source: 'history', id: 7, at: '2026-12-03T09:00:00Z', kind: 'created', generation: 1 }] })),
  });
  history.replaceState(null, '', '/k/b1/timeline');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.textContent).toContain('Bench created'));
  expect(page.textContent).not.toContain("You can't see this bench");

  // The grant is removed: the next poll is a 404, and the page is no access.
  lapsed = true;
  vi.advanceTimersByTime(10_000);
  await vi.waitFor(() => expect(page.querySelector('h1')?.textContent).toBe("You can't see this bench"));
  expect(page.textContent).not.toContain('Bench created');
  expect(page.querySelector('[data-command]')?.textContent).toBe(grant);
});

test('TestNoAccessOnFirstCall', async () => {
  serve({ me: () => [200, { principal: 'ada' }] });
  history.replaceState(null, '', '/k/b1/changes');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.querySelector('h1')?.textContent).toBe("You can't see this bench"));
  expect(page.querySelector('[data-command]')?.textContent).toBe(grant);
});

// A bench that does not exist and one outside the grants are the same page,
// inside the shell: only the key in it differs.
test('TestNoAccessIsOnePageInTheShell', async () => {
  const shown = async (key: string) => {
    serve({ me: () => [200, { principal: 'ada' }] });
    history.replaceState(null, '', `/k/${key}/changes`);
    const page = render(App, {});
    await vi.waitFor(() => expect(page.querySelector('h1')?.textContent).toBe("You can't see this bench"));
    expect(page.querySelector('.vk-appshell .vk-appshell__main h1')).not.toBeNull();
    const main = page.querySelector('.vk-appshell__main')!.innerHTML.replaceAll(key, 'KEY');
    page.remove();
    return main;
  };
  expect(await shown('gone')).toBe(await shown('b1'));
});
