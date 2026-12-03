<script lang="ts">
  // Logs (artboard 5): saved setup and run logs, newest first, each shown
  // from its end, up to its last 1 MB.
  import { Button } from '@superjackfruitlabs/vibekit-ui';
  import { untrack } from 'svelte';
  import { observe, Refused, type LogChunk, type Timeline, type TimelineItem } from '../lib/api';
  import { ago, base64, size, text } from '../lib/format';
  import { benchHref } from '../lib/route';

  let { key, snapshot, run }: { key: string; snapshot: string; run: string } = $props();
  const CHUNK = 65536;
  const MAX_SHOWN = 1 << 20;
  const k = $derived(encodeURIComponent(key));
  let logs = $state<TimelineItem[] | null>(null);
  let failed = $state('');
  let body = $state('');
  let from = $state(0);
  let total = $state(0);
  let info = $state<LogChunk | null>(null);
  let note = $state('');

  $effect(() => {
    untrack(async () => {
      try {
        const r = await observe<Timeline>(`k/${k}/logs`, { operation: 'timeline', key });
        logs = r.result.items.filter((i) => (i.source === 'run' || i.source === 'setup') && i.run_id);
      } catch (e) {
        failed = e instanceof Refused ? e.code : 'unavailable';
        logs = [];
      }
    });
  });

  async function chunk(offset: number) {
    const r = await observe<LogChunk>(`k/${k}/logs/${run}`, { operation: 'log', key, snapshot, run_id: run, offset, length: CHUNK },
      { offset: offset || undefined, snapshot });
    return r.result;
  }

  async function open(id: string) {
    body = '';
    note = '';
    info = null;
    if (!id) return;
    try {
      let c = await chunk(0);
      total = c.observed_bytes;
      if (total > CHUNK) c = await chunk(total - CHUNK);
      info = c;
      from = c.offset;
      const t = text(base64(c.data_base64));
      if (t === null) note = 'This log holds binary output; it is not shown.';
      else body = t;
      if (c.capture === 'absent' || c.capture === 'collected') note = 'No saved output for this run.';
    } catch (e) {
      note = e instanceof Refused && e.code === 'content_unavailable' ? 'This log is not available.' : 'This log is not available right now.';
    }
  }

  async function earlier() {
    const offset = Math.max(0, from - CHUNK);
    try {
      const c = await chunk(offset);
      const t = text(base64(c.data_base64).subarray(0, from - offset));
      if (t === null) return;
      body = t + body;
      from = offset;
    } catch {
      note = 'Earlier output is not available right now.';
    }
  }

  $effect(() => {
    const id = run;
    untrack(() => open(id));
  });

  const label = (i: TimelineItem) => (i.source === 'setup' ? 'Setup' : 'Run');
  const outcome = (i: TimelineItem) => (i.outcome === 'known' && i.exit_code !== undefined ? `exit ${i.exit_code}` : 'outcome unknown');
</script>

<section class="sb-split">
  <nav class="sb-list" aria-label="Logs">
    <div class="sb-group">Saved logs</div>
    {#if logs === null}
      <p class="sb-note">Reading logs…</p>
    {:else if failed && !logs.length}
      <p class="sb-note">Logs are not available right now.</p>
    {:else if !logs.length}
      <p class="sb-note">No saved logs yet.</p>
    {:else}
      <ul>
        {#each logs as i (i.run_id)}
          <li><a class="sb-item" href={benchHref(key, 'logs', i.run_id!)} aria-current={i.run_id === run ? 'page' : undefined}>
            <span>{label(i)}</span><span class="sb-meta">{ago(i.at)} · {outcome(i)}</span></a></li>
        {/each}
      </ul>
    {/if}
    <p class="sb-note sb-meta">Saved logs show what ran, not whether anything runs now.</p>
  </nav>
  <div class="sb-view">
    {#if run}
      <div class="sb-viewhead">
        <span class="sb-mono">{run}</span>
        {#if info}<span class="sb-meta">{info.capture} · {size(total)}{info.capture_complete ? '' : ' so far'}</span>{/if}
      </div>
      {#if note}<p class="sb-note">{note}</p>{/if}
      {#if from > 0 && total - from < MAX_SHOWN}
        <div class="sb-note"><Button variant="secondary" size="sm" onclick={earlier}>Earlier output</Button></div>
      {:else if from > 0}
        <p class="sb-note">Only the last 1 MB is shown.</p>
      {/if}
      <div class="sb-lines">{#each body.split('\n') as line, n (n)}<div>{line}</div>{/each}</div>
    {:else}
      <p class="sb-note">Choose a log to read it.</p>
    {/if}
  </div>
</section>
