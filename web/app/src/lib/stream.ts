// The live terminal's one data path: GET /api/k/<key>/stream on this origin,
// one-way server-sent events from bench-web. Nothing is ever sent back.
//   out    base64 of raw output bytes
//   state  {live, gap, watchers: {count, principals}}, on change
//   end    {reason}: the stream is over; it is not reopened
// Every connect replays the bench's output from the start of its ring, so the
// caller starts its terminal again on each one.
import { base64 } from './format';
import { currentHost, hostPrefix } from './route';

export type EndReason = 'revoked' | 'busy' | 'bench_gone' | 'signed_out' | 'unavailable';
export interface Watchers { count: number; principals: string[] }
export interface StreamState { live: boolean; gap: boolean; watchers: Watchers }

export interface Watch {
  /** A connect: what was shown is replayed from here on. */
  reset(): void;
  out(bytes: Uint8Array): void;
  /** Output was missed in this connection (said once per gap). */
  missed(): void;
  state(s: StreamState): void;
  end(reason: EndReason): void;
}

const REASONS: readonly string[] = ['revoked', 'busy', 'bench_gone', 'signed_out', 'unavailable'];

export const streamUrl = (key: string, host = currentHost()) => `/api${hostPrefix(host)}/k/${encodeURIComponent(key)}/stream`;

export const watchersLine = (w: Watchers) => `${w.count} watching${w.principals.length ? `: ${w.principals.join(', ')}` : ''}`;

function json(data: unknown): Record<string, unknown> | null {
  try {
    const v = JSON.parse(String(data));
    return v !== null && typeof v === 'object' && !Array.isArray(v) ? v : null;
  } catch {
    return null;
  }
}

function parseState(data: unknown): StreamState | null {
  const v = json(data);
  const w = v?.watchers as { count?: unknown; principals?: unknown } | undefined;
  if (!v || typeof v.live !== 'boolean' || typeof v.gap !== 'boolean' || !w || typeof w.count !== 'number' || !Array.isArray(w.principals)) return null;
  return { live: v.live, gap: v.gap, watchers: { count: w.count, principals: w.principals.filter((p): p is string => typeof p === 'string') } };
}

/** Opens the bench's stream; the returned function closes it. */
export function watch(key: string, h: Watch, host = currentHost()): () => void {
  const es = new EventSource(streamUrl(key, host));
  let first = true; // the next state is a connect's first
  let gap = false;
  let over = false;
  const stop = (reason: EndReason) => {
    if (over) return;
    over = true;
    es.close();
    h.end(reason);
  };
  es.addEventListener('open', () => {
    first = true;
    gap = false;
    h.reset();
  });
  es.addEventListener('out', (e) => {
    if (!over) h.out(base64((e as MessageEvent).data));
  });
  es.addEventListener('state', (e) => {
    const s = parseState((e as MessageEvent).data);
    if (!s || over) return;
    // A connect's first gap is only where the ring starts; a new one later is output missed.
    if (!first && s.gap && !gap) h.missed();
    first = false;
    gap = s.gap;
    h.state(s);
  });
  es.addEventListener('end', (e) => {
    const r = json((e as MessageEvent).data)?.reason;
    stop(typeof r === 'string' && REASONS.includes(r) ? (r as EndReason) : 'unavailable');
  });
  // A drop with no end: the browser reconnects by itself, unless it gave up
  // (the reply was not an event stream at all).
  es.addEventListener('error', () => {
    if (es.readyState === 2) stop('unavailable');
  });
  return () => {
    over = true;
    es.close();
  };
}
