import { expect, test, vi } from 'vitest';
import { poll } from '../lib/poll';

test('TestPollingPausesWhenHidden', () => {
  vi.useFakeTimers();
  let state: DocumentVisibilityState = 'visible';
  Object.defineProperty(document, 'visibilityState', { get: () => state, configurable: true });
  const run = vi.fn();
  const stop = poll(run, 10_000);
  expect(run).toHaveBeenCalledTimes(1);
  vi.advanceTimersByTime(20_000);
  expect(run).toHaveBeenCalledTimes(3);

  state = 'hidden';
  document.dispatchEvent(new Event('visibilitychange'));
  vi.advanceTimersByTime(60_000);
  expect(run).toHaveBeenCalledTimes(3);

  state = 'visible';
  document.dispatchEvent(new Event('visibilitychange'));
  expect(run).toHaveBeenCalledTimes(4);
  vi.advanceTimersByTime(10_000);
  expect(run).toHaveBeenCalledTimes(5);

  stop();
  vi.advanceTimersByTime(60_000);
  document.dispatchEvent(new Event('visibilitychange'));
  expect(run).toHaveBeenCalledTimes(5);
});
