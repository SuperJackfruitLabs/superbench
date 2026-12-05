import { expect, test, vi } from 'vitest';
import Timeline from '../routes/Timeline.svelte';
import { BENCH, ok, render, serve } from './fixtures';

const row = (id: number) => ({ source: 'history', id, at: `2026-12-03T0${id}:00:00Z`, kind: 'ready', generation: 1 });
const S1 = 'b'.repeat(64);
const S2 = 'c'.repeat(64);

// Polling joins the newest page to the Earlier pages without repeating a
// row, and Earlier sends each cursor with the snapshot it came with.
test('TestTimelinePollingKeepsTheSeam', async () => {
  // The rows are told apart by their "x h ago": the clock is pinned to the fixtures' day, or after it every row reads "2 d ago".
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
  vi.setSystemTime(new Date('2026-12-03T10:00:00Z'));
  let polls = 0;
  const calls = serve({
    'k/b1/timeline': (q) => {
      const page = (items: unknown[], snapshot: string, next?: string) =>
        ok('timeline', { key: 'b1', bench_id: BENCH, coverage: 'retained', dropped: 0, items, complete: !next, ...(next ? { next_cursor: next } : {}) }, snapshot);
      if (q.get('before') === 'c1' && q.get('snapshot') === S1) return page([row(3), row(2)], S1, 'c2');
      if (q.get('before') === 'c2' && q.get('snapshot') === S1) return page([row(1)], S1);
      if (q.get('before')) return [409, { version: 'superbench.observation.v1', operation: 'timeline', ok: false, error: { code: 'stale_snapshot', message: 'Observation unavailable' } }];
      polls++;
      return polls === 1 ? page([row(5), row(4)], S1, 'c1') : page([row(6), row(5), row(4)], S2, 'c9');
    },
  });
  const page = render(Timeline, { key: 'b1' });
  const earlier = () => [...page.querySelectorAll('button')].find((b) => b.textContent?.includes('Earlier'));
  const ids = () => [...page.querySelectorAll('.sb-events li')].map((li) => li.querySelector('.sb-meta')?.textContent);
  await vi.waitFor(() => expect(earlier()).toBeTruthy());
  earlier()!.click();
  await vi.waitFor(() => expect(page.querySelectorAll('.sb-events li')).toHaveLength(4));
  vi.advanceTimersByTime(10_000); // a newer snapshot and cursor arrive with the poll
  await vi.waitFor(() => expect(page.querySelectorAll('.sb-events li')).toHaveLength(5));
  earlier()!.click();
  await vi.waitFor(() => expect(page.querySelectorAll('.sb-events li')).toHaveLength(6));
  expect(new Set(ids()).size).toBe(6);
  expect(calls).toContain(`k/b1/timeline?before=c2&snapshot=${S1}`);
  expect(calls.some((c) => c.includes(`snapshot=${S2}`))).toBe(false);
});
