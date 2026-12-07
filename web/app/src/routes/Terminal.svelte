<script lang="ts">
  // The Terminal tab (artboard 6): the bench's output, mirrored read-only.
  // There is no input path: xterm is made with stdin off, nothing listens for
  // its data, and the stream only flows from the host. Output reaches xterm as
  // raw bytes. Names the host sends are text, never HTML.
  import '@xterm/xterm/css/xterm.css';
  import type { Terminal } from '@xterm/xterm';
  import { Button, CopyId, Switch } from '@superjackfruitlabs/vibekit-ui';
  import { onMount } from 'svelte';
  import { watch, watchersLine, type EndReason, type Watchers } from '../lib/stream';
  import { adoptXtermStyles } from '../lib/xtermcss';

  let { key, onlive }: { key: string; onlive?: (live: boolean | null) => void } = $props();

  const ENDED: Record<EndReason, string> = {
    revoked: 'Your access to this bench ended.',
    busy: 'Too many live terminals on this host; try again shortly.',
    unavailable: 'The live terminal is not available on this host yet. Saved output is under Logs.',
    bench_gone: 'This bench is no longer on the host.',
    signed_out: 'You are signed out.',
  };
  const MISSED = '\r\n── some output was missed ──\r\n';
  // While paused, at most this much output waits; past it the oldest is dropped and said missed.
  const HOLD = 1 << 20;

  let box = $state<HTMLElement>();
  let ended = $state<EndReason | null>(null);
  let watchers = $state<Watchers | null>(null);
  let paused = $state(false);
  let term: Terminal | null = null;
  let held: (Uint8Array | string)[] = [];
  let heldBytes = 0;
  let heldReset = false; // a connect came while paused: start again on resume
  let heldLost = false;

  function put(chunk: Uint8Array | string) {
    if (!paused) return void term?.write(chunk);
    held.push(chunk);
    heldBytes += chunk.length;
    while (heldBytes > HOLD && held.length > 1) {
      heldBytes -= held.shift()!.length;
      heldLost = true;
    }
  }

  function restart() {
    if (!paused) return void term?.reset();
    held = [];
    heldBytes = 0;
    heldLost = false;
    heldReset = true;
  }

  // Resuming writes what waited and jumps to the end.
  function resume() {
    if (!term) return;
    const t = term;
    if (heldReset) t.reset();
    const chunks: (Uint8Array | string)[] = heldLost ? [MISSED, ...held] : held;
    held = [];
    heldBytes = 0;
    heldReset = heldLost = false;
    if (!chunks.length) return t.scrollToBottom();
    chunks.forEach((c, i) => t.write(c, i === chunks.length - 1 ? () => t.scrollToBottom() : undefined));
  }

  // A design token as an xterm colour (xterm reads hex), or xterm's own default.
  function token(name: string): string | undefined {
    const v = box ? getComputedStyle(box).getPropertyValue(name).trim() : '';
    return /^#[0-9a-f]{3,8}$/i.test(v) ? v : undefined;
  }

  // WebGL draws every cell itself, truecolour included, with no inline style
  // (the page's CSP refuses those). It is loaded before open, so xterm's DOM
  // renderer (whose <style> elements the CSP refuses) is not made at all.
  // Without WebGL2 the terminal is made again with the DOM renderer, its
  // rules through the CSSOM (lib/xtermcss.ts), 24-bit colours then in the
  // default colour; a lost context drops back to it the same way.
  async function loadWebgl(t: Terminal) {
    let gl: import('@xterm/addon-webgl').WebglAddon | undefined;
    try {
      const { WebglAddon } = await import('@xterm/addon-webgl');
      gl = new WebglAddon();
      gl.onContextLoss(() => gl?.dispose());
      t.loadAddon(gl);
    } catch {
      try {
        gl?.dispose();
      } catch {
        // never activated
      }
    }
  }

  onMount(() => {
    let gone = false;
    let close = () => {};
    let unstyle = () => {};
    (async () => {
      const { Terminal } = await import('@xterm/xterm');
      if (gone || !box) return;
      const el = box;
      const mono = getComputedStyle(el).getPropertyValue('--vk-font-mono').trim();
      const make = () => new Terminal({
        disableStdin: true, cols: 120, rows: 30, scrollback: 5000, fontSize: 13, fontFamily: mono || 'monospace',
        cursorBlink: false, cursorInactiveStyle: 'none',
        // An exec without a terminal writes a bare \n; without this each line starts where the last ended.
        convertEol: true,
        // An OSC 8 link in agent output opens only http(s), with no opener; any other scheme does nothing.
        linkHandler: { activate: (_e: MouseEvent, uri: string) => void (/^https?:\/\//i.test(uri) && window.open(uri, '_blank', 'noopener,noreferrer')) },
        theme: { background: token('--vk-color-surface'), foreground: token('--vk-color-text'), selectionBackground: token('--vk-color-accent-wash') },
      });
      unstyle = adoptXtermStyles(el);
      let t = make();
      await loadWebgl(t);
      if (gone) return t.dispose();
      try {
        t.open(el); // a WebGL addon that cannot start throws here
      } catch {
        t.dispose();
        el.replaceChildren();
        t = make();
        t.open(el);
      }
      term = t;
      // xterm keeps a focusable text box for keys; here it takes none and says so.
      term.textarea?.setAttribute('readonly', '');
      term.textarea?.setAttribute('aria-label', 'Terminal output, read-only');
      close = watch(key, {
        reset: restart,
        out: put,
        missed: () => put(MISSED),
        state: (s) => {
          watchers = s.watchers;
          onlive?.(s.live);
        },
        end: (reason) => {
          ended = reason;
          term?.dispose();
          term = null;
          onlive?.(null);
        },
      });
    })();
    return () => {
      gone = true;
      close();
      term?.dispose();
      term = null;
      unstyle();
      onlive?.(null);
    };
  });
</script>

<section class="sb-live" aria-label="Live terminal">
  {#if ended}
    <div class="sb-live__ended">
      <p class="sb-tight">{ENDED[ended]}</p>
      {#if ended === 'signed_out'}<div class="sb-actions"><Button href="/signin">Sign in</Button></div>{/if}
    </div>
  {:else}
    <div class="sb-live__bar">
      <span class="sb-meta" aria-live="polite">{watchers ? watchersLine(watchers) : 'Connecting…'}</span>
      <span class="sb-live__pause"><span class="sb-meta" aria-hidden="true">Pause scrolling</span>
        <Switch label="Pause scrolling" bind:checked={paused} oncheckedchange={(p) => { if (!p) resume(); }} /></span>
    </div>
    <div class="sb-term" bind:this={box} role="region" aria-label="Terminal output, read-only"></div>
  {/if}
  <div class="sb-attach">
    <h3 class="sb-attach__title">Watch from your machine</h3>
    <CopyId value={`bench attach --remote HOST:PORT --known-hosts FILE --identity FILE ${key}`} label="command" />
    <p class="sb-meta sb-tight">Fill in your host's SSH door, its known_hosts file and your private key; on the host itself use <code>--socket</code> and <code>--principal</code>. See <a class="vk-link" href="https://docs.superbench.dev/reference/bench/#bench-attach" target="_blank" rel="noopener noreferrer">bench attach</a>.</p>
  </div>
  <p class="sb-meta sb-tight">Runs started on the host by hand are not shown.</p>
</section>
