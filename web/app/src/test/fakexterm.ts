// A stand-in for @xterm/xterm in page tests (jsdom cannot lay out a real
// one): it records the options it was made with and everything written to
// it, in order. A real terminal's input would come back through onData.
export const terms: FakeTerminal[] = [];

export class FakeTerminal {
  options: Record<string, unknown>;
  // Bytes and text in the order they were written; 'RESET' marks a reset.
  writes: (Uint8Array | string)[] = [];
  scrolledToBottom = 0;
  element: HTMLElement | undefined;
  dataListeners: ((data: string) => void)[] = [];
  disposed = false;

  constructor(options: Record<string, unknown> = {}) {
    this.options = options;
    terms.push(this);
  }
  open(parent: HTMLElement) {
    for (const a of this.addons) a.activate(this);
    this.element = document.createElement('div');
    this.element.className = 'xterm';
    const input = document.createElement('textarea');
    input.className = 'xterm-helper-textarea';
    // As xterm does: a key typed into the terminal becomes data, unless stdin is disabled.
    input.addEventListener('keydown', (e) => {
      if (!this.options.disableStdin) for (const l of this.dataListeners) l(e.key);
    });
    this.element.append(input);
    parent.append(this.element);
  }
  write(data: Uint8Array | string, done?: () => void) {
    this.writes.push(data);
    done?.();
  }
  reset() {
    this.writes.push('RESET');
  }
  addons: { activate(t: unknown): void; dispose(): void }[] = [];
  // As xterm does: an addon loaded before open is activated by open, and
  // open throws when it cannot start.
  loadAddon(addon: { activate(t: unknown): void; dispose(): void }) {
    this.addons.push(addon);
    if (this.element) addon.activate(this);
  }
  scrollToBottom() {
    this.scrolledToBottom++;
  }
  onData(listener: (data: string) => void) {
    this.dataListeners.push(listener);
    return { dispose: () => (this.dataListeners = this.dataListeners.filter((l) => l !== listener)) };
  }
  dispose() {
    this.disposed = true;
    this.element?.remove();
  }
  /** The bytes written since the last reset, as one array (text notices as UTF-8). */
  shown(): Uint8Array {
    const from = this.writes.lastIndexOf('RESET') + 1;
    const parts = this.writes.slice(from).map((w) => (typeof w === 'string' ? new TextEncoder().encode(w) : w));
    const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
    let at = 0;
    for (const p of parts) {
      out.set(p, at);
      at += p.length;
    }
    return out;
  }
}

export const Terminal = FakeTerminal;
