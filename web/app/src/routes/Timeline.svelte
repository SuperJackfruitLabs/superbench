<script lang="ts">
  // Timeline (artboard 3): history, saved runs and setup, newest first,
  // polled every 10 s while visible. People watching is off by default.
  import { Button } from '@superjackfruitlabs/vibekit-ui';
  import { onMount } from 'svelte';
  import { observe, Refused, type Timeline, type TimelineItem } from '../lib/api';
  import { category, describe, members, type Category } from '../lib/events';
  import { ago } from '../lib/format';
  import { poll } from '../lib/poll';
  import { benchHref } from '../lib/route';

  let { key }: { key: string } = $props();
  let first = $state<Timeline | null>(null);
  let rows = $state<TimelineItem[]>([]);
  // The oldest page read so far: its cursor and the snapshot it came with.
  let cursor = $state('');
  let snapshot = '';
  let paged = false; // an Earlier page has been read

  // One row's identity, so a poll's newest page and the pages read before it
  // join without repeating a row.
  const id = (i: TimelineItem) => (i.source === 'history' ? `h${i.id}` : `${i.source}:${i.run_id ?? ''}:${i.at}`);
  function join(newer: TimelineItem[], known: TimelineItem[]) {
    const seen = new Set(newer.map(id));
    return [...newer, ...known.filter((i) => !seen.has(id(i)))];
  }
  let failed = $state('');
  let show = $state<Record<string, boolean>>({ checkpoints: true, handoffs: true, setup: true, watching: false });
  const path = $derived(`k/${encodeURIComponent(key)}/timeline`);

  async function load() {
    try {
      const r = await observe<Timeline>(path, { operation: 'timeline', key });
      first = r.result;
      rows = join(r.result.items, rows);
      if (!paged) {
        cursor = r.result.next_cursor ?? '';
        snapshot = r.snapshot;
      }
      failed = '';
    } catch (e) {
      failed = e instanceof Refused ? e.code : 'unavailable';
    }
  }

  async function earlier() {
    try {
      const r = await observe<Timeline>(path, { operation: 'timeline', key, cursor, snapshot }, { before: cursor, snapshot });
      rows = join(rows, r.result.items);
      paged = true;
      cursor = r.result.next_cursor ?? '';
      snapshot = r.snapshot;
    } catch (e) {
      failed = e instanceof Refused ? e.code : 'unavailable';
    }
  }

  onMount(() => poll(load));

  const all = $derived(rows);
  const counts = $derived(all.reduce<Record<string, number>>((c, i) => ((c[category(i)] = (c[category(i)] ?? 0) + 1), c), {}));
  const shown = $derived(all.filter((i) => show[category(i) as Category] !== false));
  const filters: [string, string][] = [['checkpoints', 'Checkpoints'], ['handoffs', 'Handoffs'], ['setup', 'Setup'], ['watching', 'People watching']];
</script>

<section class="sb-section">
  <fieldset class="sb-filters">
    <legend class="sb-meta">Show</legend>
    {#each filters as [name, label] (name)}
      <label><input type="checkbox" bind:checked={show[name]} />{label} {counts[name] ?? 0}</label>
    {/each}
  </fieldset>
  {#if failed && failed !== 'no_access' && failed !== 'reauth'}
    <p class="sb-note">The timeline is not available right now; this page tries again every 10 seconds.</p>
  {/if}
  {#if first}
    {#if first.coverage === 'unavailable'}<p class="sb-note">This bench's history is not available.</p>{/if}
    {#if first.dropped}<p class="sb-meta">{first.dropped} older events were dropped.</p>{/if}
    <ol class="sb-events">
      {#each shown as i, n (n)}
        <li>
          <span class="sb-meta">{ago(i.at)}</span>
          <span><span class="sb-tag">{category(i)}</span></span>
          <span>
            {describe(i)}{#if i.count && i.count > 1} · {i.count} times{#if i.last_at}, last {ago(i.last_at)}{/if}{/if}
            {#if members(i)}<div class="sb-meta">{members(i)}</div>{/if}
            {#if i.run_id}<div class="sb-meta"><a class="vk-link" href={benchHref(key, 'logs', i.run_id)}>log</a></div>{/if}
          </span>
        </li>
      {:else}
        <li><span></span><span></span><span class="sb-meta">Nothing to show.</span></li>
      {/each}
    </ol>
    {#if cursor}
      <Button variant="secondary" size="sm" onclick={earlier}>Earlier</Button>
    {:else if first.complete}
      <p class="sb-meta">History starts here.</p>
    {/if}
  {:else if !failed}
    <p class="sb-meta">Reading the timeline…</p>
  {/if}
</section>
