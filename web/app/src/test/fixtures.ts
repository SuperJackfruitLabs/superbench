// A fake bench-web for page tests: /api/* answers built to the observation
// contract, so every reply still passes the page's codec.
import { createHash } from 'node:crypto';
import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, vi } from 'vitest';
import { session } from '../lib/state.svelte';

export const BENCH = '0123456789abcdef0123456789abcdef';
export const SNAP = 'a'.repeat(64);

type Answer = [number, unknown];
export type Routes = Record<string, (q: URLSearchParams) => Answer | Promise<Answer>>;

export function ok(operation: string, result: unknown, snapshot = SNAP): Answer {
  return [200, { version: 'superbench.observation.v1', operation, ok: true, snapshot,
    observed_at: '2026-12-03T10:00:00Z', expires_at: '2026-12-03T10:05:00Z', result }];
}

export const noAccess = (principal = 'ada'): Answer => [404, { error: 'not_found', principal }];

export function content(text: string | Uint8Array) {
  const raw = typeof text === 'string' ? Buffer.from(text, 'utf8') : Buffer.from(text);
  return { data_base64: raw.toString('base64'), content_sha256: createHash('sha256').update(raw).digest('hex') };
}

export const item = (key: string, extra: Record<string, unknown> = {}) => ({
  key, bench_id: BENCH, kind: 'workspace', phase: 'ready', availability: 'unleased', member_names: ['api'], pending_checkpoint: false,
  history: 'retained', host: { id: 'host-1', label: 'bench-host-01' },
  storage: { used: { status: 'unavailable' }, quota: { status: 'unavailable' }, allocated: { status: 'unavailable' } }, ...extra,
});

export const now = (key: string) => ({
  key, bench_id: BENCH, phase: 'ready', availability: 'unleased', held_since: { status: 'unknown' }, last_write: { status: 'unknown' },
  pending_checkpoint: false, terminal_live: false, needs_person: [],
});

/** Serves routes (path after /api/) and records every call. */
export function serve(routes: Routes) {
  const calls: string[] = [];
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    const u = new URL(String(input), 'http://bench.test');
    const path = u.pathname.replace(/^\/api\//, '');
    calls.push(path + u.search);
    const route = routes[path];
    const [status, body] = route ? await route(u.searchParams) : [404, { error: 'not_found', principal: 'ada' }];
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
  });
  vi.stubGlobal('fetch', fetcher);
  return calls;
}

const mounted: Record<string, unknown>[] = [];
afterEach(() => {
  Object.assign(session, { hosts: null, picked: '', standalone: false, noTotals: [], signIn: '', benchTitle: '', repos: {} });
  while (mounted.length) unmount(mounted.pop()!);
  document.body.innerHTML = '';
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

export function render<P extends Record<string, unknown>>(c: Component<P>, props: P): HTMLElement {
  const target = document.createElement('div');
  document.body.append(target);
  mounted.push(mount(c, { target, props }) as Record<string, unknown>);
  flushSync();
  return target;
}

export function key(k: string, target: EventTarget = document) {
  target.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true }));
  flushSync();
}
