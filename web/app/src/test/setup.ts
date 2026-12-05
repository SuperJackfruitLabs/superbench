import { webcrypto } from 'node:crypto';

// The codec checks content digests with WebCrypto, as a browser does.
if (!globalThis.crypto?.subtle) Object.defineProperty(globalThis, 'crypto', { value: webcrypto, configurable: true });

// jsdom has no matchMedia; vibekit's usePhone and the theme read it. Every
// query is false (a desktop, light device) unless a test sets `phoneWidth`.
export const media = { phone: false };
const fake = (query: string) => ({
  matches: media.phone && /max-width/.test(query), media: query, onchange: null,
  addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
});
Object.defineProperty(window, 'matchMedia', { value: fake, configurable: true, writable: true });
