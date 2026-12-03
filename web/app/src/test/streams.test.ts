import { flushSync } from 'svelte';
import { expect, test, vi } from 'vitest';
import Changes from '../routes/Changes.svelte';
import Files from '../routes/Files.svelte';
import { BENCH, content, ok, render, serve, SNAP } from './fixtures';

const PIECE = 65536;
const tree = (entries: unknown[]) => () => ok('tree', { key: 'b1', bench_id: BENCH, member: 'api', path: '', complete: true, entries });

function fileServer(name: string, bytes: Uint8Array) {
  return {
    'k/b1/tree': tree([{ name, kind: 'file', readable: true, size: bytes.length }]),
    'k/b1/file': (q: URLSearchParams) => {
      const offset = Number(q.get('offset') ?? 0);
      const piece = bytes.subarray(offset, offset + PIECE);
      return ok('file', { key: 'b1', bench_id: BENCH, member: 'api', path: name, offset, ...content(piece),
        total_bytes: bytes.length, complete: offset + piece.length >= bytes.length });
    },
  };
}

const more = async (page: HTMLElement) => {
  const button = await vi.waitFor(() => {
    const found = [...page.querySelectorAll('button')].find((b) => b.textContent?.includes('Show more'));
    if (!found) throw new Error('no Show more yet');
    return found;
  });
  button.click();
  flushSync();
};

test('TestFilePiecesDecodeAsOneStream', async () => {
  // é (0xC3 0xA9) split between the first and second piece.
  const bytes = new Uint8Array(PIECE + 3);
  bytes.fill(0x61, 0, PIECE - 1);
  bytes.set([0xc3, 0xa9, 0x62, 0x0a], PIECE - 1);
  serve(fileServer('split.txt', bytes));
  const page = render(Files, { key: 'b1', snapshot: SNAP, members: ['api'], rest: ['api', 'split.txt'] });
  await more(page);
  await vi.waitFor(() => expect(page.textContent).toContain('aéb'));
  expect(page.textContent).not.toContain('�');
});

test('TestFileNulInALaterPieceKeepsTheText', async () => {
  const bytes = new Uint8Array(PIECE + 10);
  bytes.fill(0x61, 0, PIECE);
  bytes.set([0x62, 0x63, 0x00, 0x64], PIECE);
  serve(fileServer('mixed.bin', bytes));
  const page = render(Files, { key: 'b1', snapshot: SNAP, members: ['api'], rest: ['api', 'mixed.bin'] });
  await more(page);
  await vi.waitFor(() => expect(page.textContent).toContain('Binary content from here on'));
  expect(page.textContent).toContain('a'.repeat(100));
  expect(page.textContent).toContain('aabc');
  expect(page.textContent).not.toContain('Show more');
});

// Opening another file stops the first diff's later pieces.
test('TestChangesStopsAStaleDiff', async () => {
  let release!: () => void;
  const held = new Promise<void>((r) => (release = r));
  const piece = (path: string, text: string, next?: string) =>
    ok('diff', { key: 'b1', bench_id: BENCH, member: 'api', compare: 'worktree_base', path, ...content(text), complete: !next, ...(next ? { next_cursor: next } : {}) });
  serve({
    'k/b1/changes': () => ok('diff', { key: 'b1', bench_id: BENCH, compare: 'worktree_base', complete: true, files: [
      { repository: 'api', path: 'a.go', status: 'modified', additions: 1, deletions: 0 },
      { repository: 'api', path: 'b.go', status: 'modified', additions: 1, deletions: 0 },
    ] }),
    'k/b1/diff': async (q) => {
      if (q.get('path') === 'b.go') return piece('b.go', '+bee\n');
      if (!q.get('cursor')) return piece('a.go', '+first of a\n', 'n1');
      await held;
      return piece('a.go', '+second of a\n');
    },
  });
  const page = render(Changes, { key: 'b1', snapshot: SNAP });
  const button = (name: string) => [...page.querySelectorAll('button')].find((b) => b.textContent?.includes(name))!;
  await vi.waitFor(() => expect(button('a.go')).toBeTruthy());
  button('a.go').click();
  await vi.waitFor(() => expect(page.textContent).toContain('+first of a'));
  button('b.go').click();
  await vi.waitFor(() => expect(page.textContent).toContain('+bee'));
  release();
  await new Promise((r) => setTimeout(r, 50));
  flushSync();
  expect(page.textContent).not.toContain('second of a');
  expect(page.textContent).not.toContain('first of a');
});
