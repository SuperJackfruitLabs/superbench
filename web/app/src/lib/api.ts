// The page's one data path: GET /api/* on this origin, each one observation
// that bench-web relayed from benchd. Every reply is checked against the
// observation contract and the request it answers before a page reads it.
import { parseObservation } from './reader-contract.mjs';
import { currentHost, hostPrefix } from './route';
import { session } from './state.svelte';

export class Refused extends Error {
  constructor(public code: string) {
    super(code);
  }
}

export interface Observed<T> {
  operation: string;
  snapshot: string;
  observed_at: string;
  expires_at: string;
  result: T;
}

export type Query = Record<string, string | number | undefined>;

const VERSION = 'superbench.observation.v1';

// On /h/<host>/... every call is that host's: /api/h/<host>/.... The list and
// /api/me are the front's own.
function url(path: string, query: Query, host = path === 'me' ? '' : currentHost()): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) if (v !== undefined) q.set(k, String(v));
  const s = q.toString();
  return `/api${hostPrefix(host)}/${path}${s ? `?${s}` : ''}`;
}

async function get(path: string, query: Query = {}, page = true, host?: string): Promise<Response> {
  const res = await fetch(url(path, query, host), { headers: { Accept: 'application/json' }, credentials: 'same-origin', cache: 'no-store' });
  if (res.status === 401) {
    const body = await res.json().catch(() => ({}));
    const to = typeof body.reauth === 'string' && body.reauth.startsWith('/signin') ? body.reauth : '/signin';
    session.signIn = to;
    location.assign(to);
    throw new Refused('reauth');
  }
  if (res.status === 404) {
    const body = await res.json().catch(() => ({}));
    if (typeof body.principal === 'string') session.principal = body.principal;
    if (page) session.noAccess = true;
    throw new Refused('no_access');
  }
  return res;
}

/**
 * One observation. `request` is what the page asked for (the fields bench-web
 * sends besides the bench ID), so the reply is held to it. A 404 is the
 * no-access page, unless `page` is false (host totals: absent for most).
 */
export async function observe<T>(path: string, request: Record<string, unknown>, query: Query = {}, page = true, host?: string): Promise<Observed<T>> {
  const res = await get(path, query, page, host);
  if (res.status === 502) throw new Refused('unavailable');
  const text = await res.text();
  let value;
  try {
    value = await parseObservation(text, 'response', { version: VERSION, ...request }, res.status);
  } catch {
    throw new Refused('unavailable');
  }
  if (!value.ok) throw new Refused(value.error.code);
  return value as Observed<T>;
}

/** The signed-in principal. */
export async function whoami(): Promise<string> {
  const res = await get('me');
  const body = await res.json().catch(() => ({}));
  return typeof body.principal === 'string' ? body.principal : '';
}

/** The workspace front's merged list: rows from the hosts that answered, and the hosts that did not. */
export interface Merged { benches: { host: string; bench: InventoryItem }[]; unreachable: string[]; observed_at?: string }

const isRow = (r: unknown): r is { host: string; bench: InventoryItem } => {
  const row = r as { host?: unknown; bench?: { key?: unknown } } | null;
  return !!row && typeof row.host === 'string' && typeof row.bench === 'object' && row.bench !== null && typeof row.bench.key === 'string';
};

/**
 * The first read of the bench list. A workspace front answers with its merged
 * list (not an observation envelope); a standalone front with plan 2's first
 * inventory page, which comes back as null so the caller reads every page.
 */
export async function merged(): Promise<Merged | null> {
  if (session.standalone) return null;
  const res = await get('benches');
  if (res.status === 502) throw new Refused('unavailable');
  const body = await res.json().catch(() => null);
  const object = body !== null && typeof body === 'object';
  // Standalone only when the reply positively is an observation envelope; anything else
  // off the merged shape (a 500, a proxy's page) is unavailable and leaves the mode alone.
  if (res.ok && object && 'version' in body) {
    session.standalone = true;
    return null;
  }
  if (!res.ok || !object || !Array.isArray(body.benches) || !Array.isArray(body.unreachable)) throw new Refused('unavailable');
  return {
    benches: body.benches.filter(isRow),
    unreachable: body.unreachable.filter((x: unknown): x is string => typeof x === 'string'),
    observed_at: typeof body.observed_at === 'string' ? body.observed_at : undefined,
  };
}

/** Every page of the viewer's bench list (at most 20). */
export async function inventory(): Promise<{ items: InventoryItem[]; observedAt: string }> {
  const items: InventoryItem[] = [];
  let cursor: string | undefined, snapshot: string | undefined, observedAt = '';
  for (let page = 0; page < 20; page++) {
    const r = await observe<{ items: InventoryItem[]; next_cursor?: string; complete: boolean }>(
      'benches', { operation: 'inventory', cursor, snapshot }, { cursor, snapshot });
    observedAt ||= r.observed_at;
    items.push(...r.result.items);
    if (r.result.complete || !r.result.next_cursor) break;
    cursor = r.result.next_cursor;
    snapshot = r.snapshot;
  }
  return { items, observedAt };
}

export interface Bytes { status: 'available' | 'unavailable'; bytes?: number }
export interface Known { status: 'known' | 'unknown'; at?: string }
export interface Holder { name: string; source: string; display: string; run?: string; agent?: string }
export interface Checkpoint { kind: 'scalar' | 'workspace'; id: string; commit?: string; seal?: string; members?: { name: string; commit: string }[] }
export interface Need { reason: string; since?: string }
export interface InventoryItem {
  key: string; bench_id: string; kind: string; phase: string; availability: string; member_names: string[];
  checkpoint?: Checkpoint; pending_checkpoint: boolean; host: { id: string; label: string };
  storage: { used: Bytes; quota: Bytes; allocated: Bytes }; holder?: Holder; held_since?: Known; needs_person?: Need[];
}
export interface Now {
  key: string; bench_id: string; phase: string; availability: string; holder?: Holder; held_since: Known; last_write: Known;
  checkpoint?: Checkpoint; checkpoint_confirmed_at?: Known; pending_checkpoint: boolean; terminal_live: boolean; needs_person: Need[];
}
export interface HostTotals { host: { label: string }; disk: { used: Bytes; available: Bytes; total: Bytes }; benches: number; benches_held: number }
export interface TimelineItem {
  source: 'history' | 'run' | 'setup'; at: string; id?: number; kind?: string; holder?: string; count?: number; last_at?: string;
  detail?: { reason?: string; from?: string; to?: string; commit?: string; members?: { name: string; commit: string }[] };
  run_id?: string; finished_at?: string; outcome?: 'known' | 'unknown'; exit_code?: number;
}
export interface Timeline { coverage: string; dropped: number; items: TimelineItem[]; next_cursor?: string; complete: boolean }
export interface TreeEntry { name: string; kind: 'file' | 'directory' | 'symlink' | 'unavailable'; readable: boolean; size?: number; hidden?: boolean; ignored?: boolean }
export interface DiffFile { repository: string; path: string; status: string; hidden?: true; binary?: true; too_large?: true; additions?: number; deletions?: number }
export interface Diff { files?: DiffFile[]; data_base64?: string; next_cursor?: string; complete: boolean; truncated?: boolean }
export interface FileChunk { data_base64: string; total_bytes: number; offset: number; complete: boolean }
export interface LogChunk { capture: string; outcome: string; offset: number; data_base64?: string; observed_bytes: number; capture_complete: boolean; complete: boolean }
