<script lang="ts">
  // A bench page (artboards 2–5): the Now panel and the tabs. Last write
  // stays unknown and the terminal is not live until the live terminal ships.
  import { Button, Notice, Tabs } from '@superjackfruitlabs/vibekit-ui';
  import { onMount } from 'svelte';
  import { inventory, observe, Refused, type InventoryItem, type Now, type Observed } from '../lib/api';
  import { PHASE_WORDS, short, since } from '../lib/format';
  import { benchHref, type Tab } from '../lib/route';
  import Changes from './Changes.svelte';
  import Files from './Files.svelte';
  import Logs from './Logs.svelte';
  import Timeline from './Timeline.svelte';

  let { key, tab, rest }: { key: string; tab: Tab; rest: string[] } = $props();
  let now = $state<Observed<Now> | null>(null);
  let item = $state<InventoryItem | null>(null);
  let failed = $state('');
  let takeover = $state(false);

  onMount(async () => {
    try {
      const [n, list] = await Promise.all([observe<Now>(`k/${encodeURIComponent(key)}/now`, { operation: 'now', key }), inventory()]);
      now = n;
      item = list.items.find((i) => i.key === key) ?? null;
    } catch (e) {
      failed = e instanceof Refused ? e.code : 'unavailable';
    }
  });

  const tabs = $derived(
    (['changes', 'timeline', 'files', 'logs', 'terminal'] as const).map((value) => ({
      value, label: value[0]!.toUpperCase() + value.slice(1), href: benchHref(key, value),
    })),
  );
  const n = $derived(now?.result);
</script>

{#if failed && failed !== 'no_access' && failed !== 'reauth'}
  <Notice tone="error" title="This bench is not available right now">benchd did not answer ({failed}). Reload to try again.</Notice>
{/if}

<section class="sb-bench">
  <div>
    <div class="sb-row">
      {#if n}<span class={['sb-tag', n.availability === 'held' && 'sb-tag--held']}>{n.availability === 'held' ? 'held' : (PHASE_WORDS[n.phase] ?? n.phase)}</span>{/if}
      {#if item}<span class="sb-meta">{item.host.label} · {item.member_names.join(', ')}</span>{/if}
    </div>
    <h1>{key}</h1>
    {#if n && (n.phase === 'archived' || n.phase === 'reaped' || n.phase === 'reclaimed')}
      <p class="sb-meta">No live bench for this key: this is the newest archived one.</p>
    {/if}
  </div>
  {#if n}
    <aside class="sb-now" aria-label="Now">
      <div class="sb-meta">Now</div>
      <dl>
        <div><dt>Holder</dt><dd>{n.holder ? `${n.holder.display} (${n.holder.source})` : 'nobody'}</dd></div>
        <div><dt>Held for</dt><dd>{n.holder ? since(n.held_since) : '—'}</dd></div>
        <div><dt>Last write</dt><dd>{since(n.last_write) === 'unknown' ? 'unknown' : `${since(n.last_write)} ago`}</dd></div>
        <div><dt>Last checkpoint</dt><dd>{n.checkpoint ? short(n.checkpoint.id) : 'none yet'}{#if n.checkpoint_confirmed_at?.status === 'known'} · confirmed {since(n.checkpoint_confirmed_at)} ago{/if}{#if n.pending_checkpoint} · one pending{/if}</dd></div>
      </dl>
      <div class="sb-row">
        <Button variant="secondary" disabled={!n.terminal_live}>Watch terminal</Button>
        <Button variant="ghost" pressed={takeover} onclick={() => (takeover = !takeover)}>Take over…</Button>
      </div>
      {#if takeover}
        <p class="sb-meta" role="note">
          Taking over is not built yet. If a SuperPipeline card holds this bench, pause the card there. Otherwise wait until the lease is
          released, then take it on the host with <span class="sb-mono">bench lease</span>.
        </p>
      {/if}
    </aside>
  {/if}
</section>

<Tabs label="Bench" items={tabs} value={tab} />

{#if n && now}
  {#if tab === 'changes'}
    <Changes {key} snapshot={now.snapshot} checkpoint={n.checkpoint?.id} />
  {:else if tab === 'timeline'}
    <Timeline {key} />
  {:else if tab === 'files'}
    <Files {key} snapshot={now.snapshot} members={item?.member_names ?? n.checkpoint?.members?.map((m) => m.name) ?? []} {rest} />
  {:else if tab === 'logs'}
    <Logs {key} snapshot={now.snapshot} run={rest[0] ?? ''} />
  {:else}
    <p class="sb-note">The live terminal is not available on this host yet. Saved output is under Logs.</p>
  {/if}
{/if}
