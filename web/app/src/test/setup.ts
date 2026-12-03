import { webcrypto } from 'node:crypto';

// The codec checks content digests with WebCrypto, as a browser does.
if (!globalThis.crypto?.subtle) Object.defineProperty(globalThis, 'crypto', { value: webcrypto, configurable: true });
