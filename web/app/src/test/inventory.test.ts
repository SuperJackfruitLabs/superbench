import { expect, test } from 'vitest';
import { inventory } from '../lib/api';
import { item, ok, serve } from './fixtures';

// The bench list reads every page, each with the cursor and the snapshot
// of the page before.
test('TestInventoryReadsEveryPage', async () => {
  const s1 = 'b'.repeat(64);
  const calls = serve({
    benches: (q) => {
      if (!q.get('cursor')) return ok('inventory', { items: [item('a1')], next_cursor: 'p1', complete: false }, s1);
      if (q.get('cursor') === 'p1' && q.get('snapshot') === s1)
        return ok('inventory', { items: [item('a2', { bench_id: 'f'.repeat(32) })], next_cursor: 'p2', complete: false }, s1);
      if (q.get('cursor') === 'p2' && q.get('snapshot') === s1)
        return ok('inventory', { items: [item('a3', { bench_id: 'e'.repeat(32) })], complete: true }, s1);
      return [409, { version: 'superbench.observation.v1', operation: 'inventory', ok: false, error: { code: 'stale_snapshot', message: 'Observation unavailable' } }];
    },
  });
  const { items } = await inventory();
  expect(items.map((i) => i.key)).toEqual(['a1', 'a2', 'a3']);
  expect(calls).toEqual(['benches', `benches?cursor=p1&snapshot=${s1}`, `benches?cursor=p2&snapshot=${s1}`]);
});

// At most 20 pages: a list that never ends stops there.
test('TestInventoryStopsAtTwentyPages', async () => {
  const calls = serve({
    benches: (q) => {
      const n = Number((q.get('cursor') ?? 'p0').slice(1));
      return ok('inventory', { items: [item(`k${n}`, { bench_id: (n + 1).toString(16).padStart(32, '0') })], next_cursor: `p${n + 1}`, complete: false });
    },
  });
  const { items } = await inventory();
  expect(items).toHaveLength(20);
  expect(calls).toHaveLength(20);
});
