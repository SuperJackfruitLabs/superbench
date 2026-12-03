import { expect, test, vi } from 'vitest';
import Changes from '../routes/Changes.svelte';
import Files from '../routes/Files.svelte';
import { BENCH, ok, render, serve, SNAP } from './fixtures';

// Review Focus 5: a name with <script> or "><img in it is text, never markup.
const hostile = ['<script>alert(1)</script>.ts', '"><img src=x onerror=alert(1)>'];

test('TestHostileNamesRenderAsText', async () => {
  serve({
    'k/b1/changes': () => ok('diff', { key: 'b1', bench_id: BENCH, compare: 'worktree_base', complete: true,
      files: hostile.map((path) => ({ repository: 'api', path, status: 'added', additions: 1, deletions: 0 })) }),
    'k/b1/tree': () => ok('tree', { key: 'b1', bench_id: BENCH, member: 'api', path: '', complete: true,
      entries: [{ name: '<script>alert(1)', kind: 'file', readable: true, size: 3 }, { name: hostile[1], kind: 'directory', readable: true }] }),
  });
  const changes = render(Changes, { key: 'b1', snapshot: SNAP });
  await vi.waitFor(() => expect(changes.textContent).toContain(hostile[0]));
  expect(changes.textContent).toContain(hostile[1]);
  expect(changes.querySelector('script, img')).toBeNull();

  const files = render(Files, { key: 'b1', snapshot: SNAP, members: ['api'], rest: [] });
  await vi.waitFor(() => expect(files.textContent).toContain('<script>alert(1)'));
  expect(files.textContent).toContain(hostile[1]);
  expect(files.querySelector('script, img')).toBeNull();
  expect(document.querySelector('script, img')).toBeNull();
});
