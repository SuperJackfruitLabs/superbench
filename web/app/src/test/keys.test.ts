import { expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { keyHandler } from '../lib/keys';
import { BENCH, item, key, now, ok, render, serve } from './fixtures';

test('TestKeyboardShortcuts', async () => {
  const seen: string[] = [];
  let t = 0;
  const handle = keyHandler({ tab: (n) => seen.push(`tab ${n}`), benches: () => seen.push('benches'), copy: () => seen.push('copy') }, () => t);
  const press = (k: string, init: KeyboardEventInit = {}, target?: HTMLElement) => {
    const e = new KeyboardEvent('keydown', { key: k, cancelable: true, ...init });
    if (target) Object.defineProperty(e, 'target', { value: target });
    handle(e);
  };
  for (const k of ['1', '2', '3', '4', '5', '6']) press(k);
  press('g');
  t = 500;
  press('b');
  press('b'); // b alone is nothing
  press('g');
  t = 3000;
  press('b'); // too late
  press('y');
  press('1', { ctrlKey: true });
  press('2', {}, document.createElement('input'));
  expect(seen).toEqual(['tab 1', 'tab 2', 'tab 3', 'tab 4', 'tab 5', 'benches', 'copy']);

  // While a dialog (Appearance) is open, its keys are its own.
  const dialog = document.createElement('div');
  dialog.setAttribute('role', 'dialog');
  document.body.append(dialog);
  const open = keyHandler({ tab: (n) => seen.push(`tab ${n}`), benches: () => seen.push('benches'), copy: () => seen.push('copy') });
  for (const k of ['1', 'y', 'g', 'b']) open(new KeyboardEvent('keydown', { key: k, cancelable: true }));
  dialog.remove();
  expect(seen).toHaveLength(7);

  // In the page: 2 opens the timeline, g b the bench list, y copies the grant command.
  serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [item('b1')], complete: true }),
    'k/b1/now': () => ok('now', now('b1')),
    'k/b1/changes': () => ok('diff', { key: 'b1', bench_id: BENCH, compare: 'worktree_base', complete: true, files: [] }),
    'k/b1/timeline': () => ok('timeline', { key: 'b1', bench_id: BENCH, coverage: 'retained', dropped: 0, complete: true, items: [] }),
  });
  history.replaceState(null, '', '/k/b1/changes');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.querySelector('h1')?.textContent).toBe('b1'));
  key('2');
  expect(location.pathname).toBe('/k/b1/timeline');
  key('g');
  key('b');
  expect(location.pathname).toBe('/');
  await vi.waitFor(() => expect(page.textContent).toContain('b1'));

  const writeText = vi.fn(async () => undefined);
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  history.replaceState(null, '', '/k/gone/changes');
  dispatchEvent(new PopStateEvent('popstate'));
  await vi.waitFor(() => expect(page.querySelector('[data-command]')).not.toBeNull());
  key('y');
  await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith('bench workspace remote-grant --socket /run/superbench/benchd.sock add --principal ada gone'));
});
