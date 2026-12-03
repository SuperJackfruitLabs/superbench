// Display words for observed values. Unknown stays unknown; nothing is invented.
import type { Bytes, Known } from './api';

export function span(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s} s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m} m`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h} h ${m % 60} m`;
  return `${Math.floor(h / 24)} d`;
}

export const ago = (at: string, now = Date.now()) => `${span(now - Date.parse(at))} ago`;

export const since = (k: Known | undefined, now = Date.now()) => (k?.status === 'known' && k.at ? span(now - Date.parse(k.at)) : 'unknown');

export function size(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let v = n / 1024, i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${units[i]}`;
}

export const bytes = (b: Bytes | undefined) => (b?.status === 'available' && b.bytes !== undefined ? size(b.bytes) : 'unavailable');

export const short = (id: string | undefined) => (id ? id.slice(0, 7) : '');

export function base64(data: string | undefined): Uint8Array {
  if (!data) return new Uint8Array();
  try {
    return Uint8Array.from(atob(data), (c) => c.charCodeAt(0));
  } catch {
    return new Uint8Array();
  }
}

/**
 * Text from the consecutive pieces of one byte stream: a character split
 * between two pieces decodes whole. The text ends at the first NUL byte:
 * from there on the stream is binary and push returns no more.
 */
export function pieces() {
  const decoder = new TextDecoder('utf-8');
  let binary = false;
  return {
    push(raw: Uint8Array, last: boolean): string {
      if (binary) return '';
      const nul = raw.indexOf(0);
      if (nul < 0) return decoder.decode(raw, { stream: !last });
      binary = true;
      return decoder.decode(raw.subarray(0, nul));
    },
    get binary() {
      return binary;
    },
  };
}

export function concat(a: Uint8Array, b: Uint8Array): Uint8Array {
  const out = new Uint8Array(a.length + b.length);
  out.set(a);
  out.set(b, a.length);
  return out;
}

/** Bytes as text; a NUL byte means binary (null). */
export function text(raw: Uint8Array): string | null {
  if (raw.includes(0)) return null;
  return new TextDecoder('utf-8').decode(raw);
}

export const PHASE_WORDS: Record<string, string> = {
  materializing: 'setting up', initializing: 'setting up', prepared: 'setting up', ready: 'ready', archived: 'archived',
  reaping: 'archived', reaped: 'archived', reclaiming: 'archived', reclaimed: 'archived',
};

export const NEED_WORDS: Record<string, string> = {
  archive_refused: 'Automatic archive refused for over an hour',
  held_for_reconciliation: 'Held for reconciliation: the holder was lost',
  setup_failed: 'Setup failed and no lease is held',
  over_quota: 'Storage is over its quota',
};
