<script lang="ts">
  // A bench page (artboards 2–5): the page head, the Now panel and the tabs.
  // Now is read again on the poll; while the Terminal tab is open, whether a
  // terminal is live comes from its stream. Watching is read-only: nothing
  // here takes or writes.
  import { CopyId, FactList, Notice, StateLabel, Tabs, type State } from '@superjackfruitlabs/vibekit-ui';
  import PageHeading from '../shell/PageHeading.svelte';
  import { onMount } from 'svelte';
  import { inventory, observe, Refused, type InventoryItem, type Now, type Observed } from '../lib/api';
  import { PHASE_WORDS, short, since } from '../lib/format';
  import { benchName, isGenerated, shortId } from '../lib/names';
  import { poll } from '../lib/poll';
  import { benchHref, currentHost, type Tab } from '../lib/route';
  import { repoKey, session } from '../lib/state.svelte';
  import Changes from './Changes.svelte';
  import Files from './Files.svelte';
  import Logs from './Logs.svelte';
  import Terminal from './Terminal.svelte';
  import Timeline from './Timeline.svelte';

  let { key, tab, rest }: { key: string; tab: Tab; rest: string[] } = $props();
  // The first read: the tabs read at its snapshot.
  let now = $state<Observed<Now> | null>(null);
  // The latest read (the poll), and the stream's word on live while the Terminal tab is open.
  let latest = $state<Now | null>(null);
  let streamLive = $state<boolean | null>(null);
  let item = $state<InventoryItem | null>(null);
  let failed = $state('');
  const host = currentHost();

  const readNow = () => observe<Now>(`k/${encodeURIComponent(key)}/now`, { operation: 'now', key });
  async function load() {
    try {
      if (now) {
        latest = (await readNow()).result;
        return;
      }
      const [n, list] = await Promise.all([readNow(), inventory()]);
      now = n;
      latest = n.result;
      item = list.items.find((i) => i.key === key) ?? null;
      failed = '';
    } catch (e) {
      if (!now) failed = e instanceof Refused ? e.code : 'unavailable';
    }
  }
  onMount(() => poll(load));

  const tabs = $derived(
    (['changes', 'timeline', 'files', 'logs', 'terminal'] as const).map((value) => ({
      value, label: value[0]!.toUpperCase() + value.slice(1), href: benchHref(key, value),
    })),
  );
  const n = $derived(latest ?? now?.result);
  const live = $derived(streamLive ?? n?.terminal_live ?? false);
  // A person reads the title: a chosen key, or what a generated key's bench holds (lib/names.ts).
  // Until this page's own read answers, the list's row (if the page was opened from it) names the bench.
  const name = $derived(benchName(key, item?.member_names ?? session.repos[repoKey(host, key)]));
  $effect(() => {
    session.benchTitle = name.title;
    return () => (session.benchTitle = '');
  });
  // Where the bench is, and its repositories unless they are already the title.
  const where = $derived(item ? [item.host.label, ...(name.title === item.member_names.join(', ') ? [] : [item.member_names.join(', ')])].filter(Boolean).join(' · ') : '');
  // Only the last crumb is the current page: the host's is the list filtered to that host.
  const crumbs = $derived([{ label: 'Benches', href: '/' }, ...(host ? [{ label: host, href: `/?host=${encodeURIComponent(host)}` }] : []), { label: name.title }]);
  const state = $derived<State>(
    !n ? 'resting' : n.needs_person?.length ? 'needs' : n.availability === 'held' ? 'working'
      : PHASE_WORDS[n.phase] === 'ready' ? 'resting' : PHASE_WORDS[n.phase] === 'archived' ? 'off' : 'queued',
  );
  const facts = $derived(n ? [
    { term: 'Holder', value: n.holder ? holderValue : 'nobody', note: n.holder?.source },
    { term: 'Held for', value: n.holder ? since(n.held_since) : '—' },
    { term: 'Last write', value: since(n.last_write) === 'unknown' ? 'unknown' : `${since(n.last_write)} ago` },
    { term: 'Terminal', value: live ? 'live' : 'not live' },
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
      {#if name.subtitle}<span class="sb-fullid"><span class="vk-visually-hidden">Bench key {key}</span><CopyId value={key} display={name.subtitle} label="bench key" /></span>{/if}
      {#if where}<span class="sb-meta">{where}</span>{/if}</span>
  {/if}
{/snippet}
<!-- A generated holder id gets the key's treatment: shortened, the full id read aloud and copied whole. -->
{#snippet holderValue()}{#if n?.holder}{@const d = n.holder.display}{#if isGenerated(d)}<span class="sb-fullid"><span class="vk-visually-hidden">Holder {d}</span><CopyId value={d} display={shortId(d)} label="holder id" /></span>{:else}{d}{/if}{/if}{/snippet}
{#snippet copy()}{#if n}<CopyId value={n.bench_id} display={`${n.bench_id.slice(0, 8)}…`} label="bench id" />{/if}{/snippet}

{#if failed && failed !== 'no_access' && failed !== 'reauth'}
  <Notice tone="error" title="This bench is not available right now">benchd did not answer ({failed}). Reload to try again.</Notice>
{/if}

<section class="sb-benchhead">
  <div class="sb-benchhead__main">
    <PageHeading {crumbs} eyebrow="Bench" title={name.title} {byline} actions={copy} />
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

<!-- One row of tabs at every width: on a phone the row scrolls sideways, the page does not. -->
<div class="sb-tabs"><Tabs label="Bench" items={tabs} value={tab} /></div>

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
    <Terminal {key} onlive={(l) => (streamLive = l)} />
  {/if}
{/if}
