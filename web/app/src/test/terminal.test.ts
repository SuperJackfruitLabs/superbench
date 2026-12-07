// The Terminal tab and the live Now panel: the bench's output mirrored over
// one-way server-sent events into a read-only terminal.
import { flushSync } from 'svelte';
import { beforeEach, expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { now, ok, render, serve } from './fixtures';
import { streamUrl, watchersLine } from '../lib/stream';
import { navigate } from '../lib/route';
import { terms } from './fakexterm';
import { webgl } from './fakewebgl';

vi.mock('@xterm/xterm', () => import('./fakexterm'));
vi.mock('@xterm/addon-webgl', () => import('./fakewebgl'));

// A stand-in for the browser's EventSource that a test drives by hand.
class FakeSource extends EventTarget {
  static all: FakeSource[] = [];
  readyState = 0;
  closed = false;
  constructor(public url: string, public init?: EventSourceInit) {
    super();
    FakeSource.all.push(this);
  }
  close() {
    this.readyState = 2;
    this.closed = true;
  }
  emit(type: string, data?: string) {
    if (type === 'open') this.readyState = 1;
    this.dispatchEvent(data === undefined ? new Event(type) : new MessageEvent(type, { data }));
    flushSync();
  }
  state(s: { live?: boolean; gap?: boolean; count?: number; principals?: string[] }) {
    const principals = s.principals ?? [];
    this.emit('state', JSON.stringify({ live: s.live ?? false, gap: s.gap ?? false, watchers: { count: s.count ?? principals.length, principals } }));
  }
  out(bytes: Uint8Array | string) {
    this.emit('out', Buffer.from(typeof bytes === 'string' ? Buffer.from(bytes, 'utf8') : bytes).toString('base64'));
  }
}

beforeEach(() => {
  FakeSource.all = [];
  terms.length = 0;
  webgl.supported = false;
  webgl.addons.length = 0;
});

let current: Record<string, unknown> = {};
function page(path = '/k/b1/terminal', extra: Record<string, unknown> = {}) {
  current = { ...now('b1'), ...extra };
  const calls = serve({
    me: () => [200, { principal: 'ada' }],
    benches: () => ok('inventory', { items: [], complete: true }),
    'k/b1/now': () => ok('now', current),
    'k/b1/changes': () => ok('diff', { key: 'b1', bench_id: current.bench_id, compare: 'worktree_base', complete: true, files: [] }),
  });
  vi.stubGlobal('EventSource', FakeSource);
  history.replaceState(null, '', path);
  return { calls, el: render(App, {}) };
}

// The terminal is open and its stream connected.
async function connected(path?: string, extra?: Record<string, unknown>) {
  const p = page(path, extra);
  await vi.waitFor(() => expect(FakeSource.all).toHaveLength(1));
  const es = FakeSource.all[0]!;
  es.emit('open');
  return { ...p, es, term: terms.at(-1)! };
}

// The Now panel's value for a term.
const fact = (el: HTMLElement, term: string) =>
  [...el.querySelectorAll('.sb-now dt')].find((d) => d.textContent?.trim() === term)?.nextElementSibling?.textContent?.trim();

const RAW = Uint8Array.from([0x68, 0x69, 0xff, 0xfe, 0x1b, 0x5b, 0x33, 0x31, 0x6d, 0xc3, 0x28, 0x07, 0x1b, 0x5d, 0x30, 0x3b, 0x78, 0x07, 0x0d, 0x0a]);

// Review Focus 5: bytes reach xterm as bytes (invalid UTF-8 and escape
// sequences untouched), and every name the host supplies is text.
test('TestRawBytesAndTextNames', async () => {
  const { el, es, term } = await connected('/k/b1/terminal', {
    availability: 'held', holder: { name: 'h', source: 'agent', display: '<img src=x id=holder-img>' },
  });
  es.state({ live: true, count: 2, principals: ['<b>bold</b>', '<img src=x id=w-img>'] });
  es.out(RAW);
  const bytes = term.writes.filter((w) => typeof w !== 'string');
  expect(bytes).toHaveLength(1);
  expect(bytes[0]).toBeInstanceOf(Uint8Array);
  expect([...(bytes[0] as Uint8Array)]).toEqual([...RAW]);
  expect(el.textContent).toContain('2 watching: <b>bold</b>, <img src=x id=w-img>');
  expect(fact(el, 'Holder')).toContain('<img src=x id=holder-img>');
  expect(el.querySelector('img')).toBeNull();
  expect(el.querySelector('.sb-live b, .sb-now b')).toBeNull();
});

// The terminal takes no input: xterm is made with stdin disabled, the page
// never listens for its data, and a key typed into it sends nothing.
test('TestTerminalReadOnly', async () => {
  const { calls, el, es, term } = await connected();
  expect(term.options.disableStdin).toBe(true);
  expect(term.dataListeners).toHaveLength(0);
  const before = calls.length;
  const input = el.querySelector('textarea')!;
  for (const k of ['a', 'Enter', 'c']) input.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true }));
  flushSync();
  expect(calls.length).toBe(before);
  expect(FakeSource.all).toHaveLength(1);
  expect(es.url).toBe('/api/k/b1/stream');
});

// Output of an exec without a terminal ends lines with a bare \n: each line
// still starts at the left edge.
test('TestBareNewlineStartsALine', async () => {
  const { term } = await connected();
  expect(term.options.convertEol).toBe(true);
});

// Paused, the view stays while bytes arrive; resuming shows them and jumps to the end.
test('TestPauseScrolling', async () => {
  const { el, es, term } = await connected();
  es.out('first\r\n');
  const toggle = el.querySelector<HTMLButtonElement>('button[role="switch"]')!;
  expect(toggle.getAttribute('aria-label')).toBe('Pause scrolling');
  toggle.click();
  flushSync();
  expect(toggle.getAttribute('aria-checked')).toBe('true');
  es.out('second\r\n');
  es.out('third\r\n');
  expect(new TextDecoder().decode(term.shown())).toBe('first\r\n');
  const scrolled = term.scrolledToBottom;
  toggle.click();
  flushSync();
  expect(new TextDecoder().decode(term.shown())).toBe('first\r\nsecond\r\nthird\r\n');
  expect(term.scrolledToBottom).toBeGreaterThan(scrolled);
  es.out('fourth\r\n');
  expect(new TextDecoder().decode(term.shown())).toBe('first\r\nsecond\r\nthird\r\nfourth\r\n');
});

// Every connect replays the ring from its start: the terminal starts again
// each time. A gap on a connect's first state is the ring's start; a gap
// later in one connection is output that was missed, said once.
test('TestReconnectReplaysWithoutDuplicates', async () => {
  const { es, term } = await connected();
  es.state({ gap: true, count: 1, principals: ['ada'] });
  es.out('one\r\n');
  expect(new TextDecoder().decode(term.shown())).toBe('one\r\n');
  es.emit('error'); // a dropped connection: the browser reconnects by itself
  es.emit('open');
  es.state({ gap: true, count: 1, principals: ['ada'] });
  es.out('one\r\ntwo\r\n');
  expect(new TextDecoder().decode(term.shown())).toBe('one\r\ntwo\r\n');
  es.state({ gap: false, count: 2, principals: ['ada', 'bo'] });
  es.state({ gap: true, count: 2, principals: ['ada', 'bo'] });
  es.state({ gap: true, count: 1, principals: ['ada'] });
  es.out('five\r\n');
  const text = new TextDecoder().decode(term.shown());
  expect(text.match(/some output was missed/g)).toHaveLength(1);
  expect(text.startsWith('one\r\ntwo\r\n')).toBe(true);
  expect(text.endsWith('five\r\n')).toBe(true);
  expect(es.closed).toBe(false);
});

const ENDS: [string, string][] = [
  ['revoked', 'Your access to this bench ended.'],
  ['busy', 'Too many live terminals on this host; try again shortly.'],
  ['unavailable', 'The live terminal is not available on this host yet. Saved output is under Logs.'],
];

// An end closes the stream for good and its reason takes the terminal's place.
test.each(ENDS)('TestEndReasonsShown %s', async (reason, words) => {
  const { el, es } = await connected();
  es.emit('end', JSON.stringify({ reason }));
  expect(es.closed).toBe(true);
  expect(el.querySelector('.sb-live')!.textContent).toContain(words);
  expect(el.querySelector('.xterm')).toBeNull();
});

test('TestEndReasonsShown signed_out', async () => {
  const { el, es } = await connected();
  es.emit('end', JSON.stringify({ reason: 'signed_out' }));
  expect(es.closed).toBe(true);
  expect(el.querySelector('.xterm')).toBeNull();
  const link = [...el.querySelectorAll<HTMLAnchorElement>('.sb-live a')].find((a) => a.textContent?.includes('Sign in'));
  expect(link?.getAttribute('href')).toBe('/signin');
});

test('TestWatchersLine', async () => {
  const { el, es } = await connected();
  es.state({ live: true, count: 2, principals: ['a', 'b'] });
  expect(el.querySelector('.sb-live')!.textContent).toContain('2 watching: a, b');
  es.state({ live: true, count: 1, principals: ['a'] });
  expect(el.querySelector('.sb-live')!.textContent).toContain('1 watching: a');
  expect(el.querySelector('.sb-live')!.textContent).not.toContain('2 watching');
});

// Last write and whether a terminal is live: from state events while the
// Terminal tab is open, and from the now poll.
test('TestNowPanelLive', async () => {
  const { el, es } = await connected();
  expect(fact(el, 'Last write')).toBe('unknown');
  expect(fact(el, 'Terminal')).toBe('not live');
  es.state({ live: true, count: 1, principals: ['ada'] });
  expect(fact(el, 'Terminal')).toBe('live');
  es.state({ live: false, count: 1, principals: ['ada'] });
  expect(fact(el, 'Terminal')).toBe('not live');

  current = { ...current, last_write: { status: 'known', at: new Date(Date.now() - 5_000).toISOString() } };
  document.dispatchEvent(new Event('visibilitychange')); // the poll reads now again at once
  await vi.waitFor(() => expect(fact(el, 'Last write')).toMatch(/^\d+ s ago$/));
});

test('TestNowPanelLiveFromPoll', async () => {
  const { el } = page('/k/b1/changes');
  await vi.waitFor(() => expect(fact(el, 'Terminal')).toBe('not live'));
  expect(FakeSource.all).toHaveLength(0);
  current = { ...current, terminal_live: true, last_write: { status: 'known', at: new Date(Date.now() - 65_000).toISOString() } };
  document.dispatchEvent(new Event('visibilitychange'));
  await vi.waitFor(() => expect(fact(el, 'Terminal')).toBe('live'));
  expect(fact(el, 'Last write')).toBe('1 m ago');
});

test('TestHandRunNote', async () => {
  const { el } = await connected();
  const tab = el.querySelector('.sb-live')!;
  expect(tab.textContent).toContain('Runs started on the host by hand are not shown.');
  expect(tab.textContent).toContain('Watch from your machine');
  // The command as it must run: attach needs the door, its pinned host key and an identity.
  const cmd = 'bench attach --remote HOST:PORT --known-hosts FILE --identity FILE b1';
  expect(tab.querySelector('.vk-copyid')!.textContent).toContain(cmd);
  const writeText = vi.fn(async () => undefined);
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  tab.querySelector<HTMLButtonElement>('.vk-copyid button')!.click();
  await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith(cmd));
  const docs = [...tab.querySelectorAll<HTMLAnchorElement>('a')].find((a) => a.textContent?.includes('bench attach'));
  expect(docs?.getAttribute('href')).toBe('https://docs.superbench.dev/reference/bench/#bench-attach');
});

// Leaving the tab closes the stream.
test('TestLeavingTabClosesStream', async () => {
  const { el, es } = await connected();
  el.querySelector<HTMLAnchorElement>('a[href="/k/b1/changes"]')!.click();
  await vi.waitFor(() => expect(es.closed).toBe(true));
});

// The stream is on the page's own origin, under the host the page is on.
test('TestStreamURL', () => {
  expect(streamUrl('b 1', '')).toBe('/api/k/b%201/stream');
  expect(streamUrl('b1', 'east')).toBe('/api/h/east/k/b1/stream');
  expect(watchersLine({ count: 3, principals: [] })).toBe('3 watching');
});

// The terminal draws with WebGL where it can (truecolour needs no inline
// styles there; the addon is loaded before open, so xterm never makes its DOM
// renderer), and with the DOM renderer where it cannot: when WebGL2 is
// missing (the terminal is made again without it), and when the context is lost.
test('TestWebglWithDomFallback', async () => {
  webgl.supported = true;
  const { es, term } = await connected();
  expect(terms).toHaveLength(1);
  expect(term.addons).toHaveLength(1);
  const addon = webgl.addons[0]!;
  addon.loseContext();
  expect(addon.disposed).toBe(true);
  es.out('still here\r\n');
  expect(new TextDecoder().decode(term.shown())).toBe('still here\r\n');
});

test('TestNoWebglUsesDom', async () => {
  const { el, es, term } = await connected();
  expect(terms).toHaveLength(2);
  expect(terms[0]!.disposed).toBe(true);
  expect(term.addons).toHaveLength(0);
  expect(term.options.disableStdin).toBe(true);
  expect(el.querySelectorAll('.xterm')).toHaveLength(1);
  es.out('dom\r\n');
  expect(new TextDecoder().decode(term.shown())).toBe('dom\r\n');
});

// An OSC 8 link in the output opens only http(s), in a new window with no
// opener; a javascript: or data: link does nothing. Both renderers.
test.each([true, false])('TestLinksOpenOnlyHttp webgl=%s', async (gl) => {
  webgl.supported = gl;
  const { term } = await connected();
  const open = vi.spyOn(window, 'open').mockImplementation(() => null);
  const handler = term.options.linkHandler as { activate(e: MouseEvent, uri: string): void };
  for (const uri of ['javascript:alert(1)', 'JavaScript:alert(1)', 'data:text/html,<script>alert(1)</script>', 'file:///etc/passwd', 'vbscript:x']) {
    handler.activate(new MouseEvent('click'), uri);
  }
  expect(open).not.toHaveBeenCalled();
  handler.activate(new MouseEvent('click'), 'https://example.test/a');
  expect(open).toHaveBeenCalledWith('https://example.test/a', '_blank', 'noopener,noreferrer');
  open.mockRestore();
});

// The same key on another host is another bench: moving there ends the first
// host's terminal and opens one on the new host.
test('TestSameKeyOtherHostReconnects', async () => {
  const routes: Record<string, () => [number, unknown]> = { me: () => [200, { principal: 'ada' }] };
  for (const h of ['east', 'west']) {
    routes[`h/${h}/benches`] = () => ok('inventory', { items: [], complete: true });
    routes[`h/${h}/k/b1/now`] = () => ok('now', now('b1'));
  }
  serve(routes);
  vi.stubGlobal('EventSource', FakeSource);
  history.replaceState(null, '', '/h/east/k/b1/terminal');
  render(App, {});
  await vi.waitFor(() => expect(FakeSource.all).toHaveLength(1));
  const east = FakeSource.all[0]!;
  expect(east.url).toBe('/api/h/east/k/b1/stream');
  navigate('/h/west/k/b1/terminal');
  flushSync();
  await vi.waitFor(() => expect(FakeSource.all).toHaveLength(2));
  expect(east.closed).toBe(true);
  expect(FakeSource.all[1]!.url).toBe('/api/h/west/k/b1/stream');
});
