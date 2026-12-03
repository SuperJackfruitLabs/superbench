import { expect, test, vi } from 'vitest';
import Changes from '../routes/Changes.svelte';
import Files from '../routes/Files.svelte';
import { BENCH, ok, render, serve, SNAP } from './fixtures';

test('TestHiddenAndIgnoredMarkers', async () => {
  const calls = serve({
    'k/b1/tree': () => ok('tree', { key: 'b1', bench_id: BENCH, member: 'api', path: '', complete: true, entries: [
      { name: '.env', kind: 'file', readable: false, hidden: true },
      { name: 'node_modules', kind: 'directory', readable: false, ignored: true },
      { name: 'main.go', kind: 'file', readable: true, size: 12 },
    ] }),
    'k/b1/changes': () => ok('diff', { key: 'b1', bench_id: BENCH, compare: 'worktree_base', complete: true, files: [
      { repository: 'api', path: '.env', status: 'modified', hidden: true },
      { repository: 'api', path: 'logo.png', status: 'added', binary: true },
    ] }),
  });
  const files = render(Files, { key: 'b1', snapshot: SNAP, members: ['api'], rest: [] });
  await vi.waitFor(() => expect(files.textContent).toContain('main.go'));
  const row = (name: string) => [...files.querySelectorAll('li')].find((li) => li.textContent?.includes(name))!;
  expect(row('.env').textContent).toContain('hidden');
  expect(row('.env').querySelector('a, button')).toBeNull();
  expect(row('node_modules').textContent).toContain('ignored');
  expect(row('node_modules').querySelector('a, button')).toBeNull();
  expect(row('main.go').querySelector('a')?.getAttribute('href')).toBe('/k/b1/files/api/main.go');

  const changes = render(Changes, { key: 'b1', snapshot: SNAP });
  await vi.waitFor(() => expect(changes.textContent).toContain('logo.png'));
  const env = [...changes.querySelectorAll('li')].find((li) => li.textContent?.includes('.env'))!;
  expect(env.textContent).toContain('hidden');
  expect(env.textContent).not.toMatch(/[+−-]\d/);
  env.querySelector('button')!.click();
  await vi.waitFor(() => expect(changes.textContent).toContain('contents are not shown'));
  expect(calls.some((c) => c.startsWith('k/b1/diff'))).toBe(false);
});
