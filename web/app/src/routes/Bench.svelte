<script lang="ts">
  // A bench page (artboards 2–5): the page head, the Now panel and the tabs.
  // Last write stays unknown and the terminal is not live until the live
  // terminal ships. Watching is read-only: nothing here takes or writes.
  import { CopyId, FactList, Notice, StateLabel, Tabs, type State } from '@superjackfruitlabs/vibekit-ui';
  import PageHeading from '../shell/PageHeading.svelte';
  import { onMount } from 'svelte';
  import { inventory, observe, Refused, type InventoryItem, type Now, type Observed } from '../lib/api';
  import { PHASE_WORDS, short, since } from '../lib/format';
  import { benchHref, currentHost, type Tab } from '../lib/route';
  import Changes from './Changes.svelte';
  import Files from './Files.svelte';
  import Logs from './Logs.svelte';
  import Timeline from './Timeline.svelte';

  let { key, tab, rest }: { key: string; tab: Tab; rest: string[] } = $props();
  let now = $state<Observed<Now> | null>(null);
  let item = $state<InventoryItem | null>(null);
  let failed = $state('');
  const host = currentHost();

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
  // Only the last crumb is the current page: the host's is the list filtered to that host.
  const crumbs = $derived([{ label: 'Benches', href: '/' }, ...(host ? [{ label: host, href: `/?host=${encodeURIComponent(host)}` }] : []), { label: key }]);
  const state = $derived<State>(
    !n ? 'resting' : n.needs_person?.length ? 'needs' : n.availability === 'held' ? 'working'
      : PHASE_WORDS[n.phase] === 'ready' ? 'resting' : PHASE_WORDS[n.phase] === 'archived' ? 'off' : 'queued',
  );
  const facts = $derived(n ? [
    { term: 'Holder', value: n.holder ? n.holder.display : 'nobody', note: n.holder?.source },
    { term: 'Held for', value: n.holder ? since(n.held_since) : '—' },
    { term: 'Last write', value: since(n.last_write) === 'unknown' ? 'unknown' : `${since(n.last_write)} ago` },
    {
      term: 'Last checkpoint', value: n.checkpoint ? short(n.checkpoint.id) : 'none yet',
      note: [n.checkpoint_confirmed_at?.status === 'known' ? `confirmed ${since(n.checkpoint_confirmed_at)} ago` : '', n.pending_checkpoint ? 'one pending' : '']
        .filter(Boolean).join(' · ') || undefined,
    },
  ] : []);
</script>

{#snippet byline()}
  {#if n}
    <span class="sb-byline"><StateLabel {state} label={n.availability === 'held' ? 'held' : (PHASE_WORDS[n.phase] ?? n.phase)} />
      {#if item}<span class="sb-meta">{item.host.label} · {item.member_names.join(', ')}</span>{/if}</span>
  {/if}
{/snippet}
{#snippet copy()}{#if n}<CopyId value={n.bench_id} display={`${n.bench_id.slice(0, 8)}…`} label="bench id" />{/if}{/snippet}

{#if failed && failed !== 'no_access' && failed !== 'reauth'}
  <Notice tone="error" title="This bench is not available right now">benchd did not answer ({failed}). Reload to try again.</Notice>
{/if}

<section class="sb-benchhead">
  <div class="sb-benchhead__main">
    <PageHeading {crumbs} eyebrow="Bench" title={key} {byline} actions={copy} />
    {#if n && (n.phase === 'archived' || n.phase === 'reaped' || n.phase === 'reclaimed')}
      <p class="sb-meta">No live bench for this key: this is the newest archived one.</p>
    {/if}
  </div>
  {#if n}
    <aside class="sb-now" aria-labelledby="now-h">
      <h2 id="now-h" class="sb-now__title">Now</h2>
      <FactList label="Now" items={facts} />
      <p class="sb-meta sb-tight">Watching is read-only. Writing takes the lease, on the host.</p>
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
