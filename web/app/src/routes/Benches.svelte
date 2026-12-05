<script lang="ts">
  // The bench list (artboard 1): benches needing a person first, host totals
  // only for a viewer whose grants include the host, then every bench the
  // viewer's grants cover. Polled every 10 s while the tab is visible.
  import {
    DataTable, EmptyState, FigureRow, Notice, SectionHeader, Segmented, StateLabel, type Column, type State,
  } from '@superjackfruitlabs/vibekit-ui';
  import PageHeading from '../shell/PageHeading.svelte';
  import { onMount } from 'svelte';
  import { inventory, merged, observe, Refused, type HostTotals, type InventoryItem } from '../lib/api';
  import { ago, bytes, NEED_WORDS, PHASE_WORDS, short, since } from '../lib/format';
  import { poll } from '../lib/poll';
  import { benchName, hostInSentence, isGenerated } from '../lib/names';
  import { benchHrefOn } from '../lib/route';
  import { repoKey, session } from '../lib/state.svelte';
  import IdText from '../shell/IdText.svelte';

  type Filter = 'all' | 'held' | 'ready' | 'setup' | 'archived';
  // A row is a bench and the workspace host it is on ('' on a standalone front).
  type Row = { host: string; item: InventoryItem };
  let rows = $state<Row[] | null>(null);
  let unreachable = $state<string[]>([]);
  let totals = $state<{ host: string; totals: HostTotals }[]>([]);
  let observedAt = $state('');
  let failed = $state('');
  let filter = $state<Filter>('all');
  let text = $state('');

  const group = (i: InventoryItem): Filter =>
    i.availability === 'held' ? 'held' : PHASE_WORDS[i.phase] === 'ready' ? 'ready' : PHASE_WORDS[i.phase] === 'archived' ? 'archived' : 'setup';
  const workspace = $derived(session.hosts !== null);
  // The host filter and the host column only matter with more than one host to tell apart.
  const several = $derived((session.hosts?.length ?? 0) > 1);
  const onHost = $derived((rows ?? []).filter((r) => !session.picked || r.host === session.picked));
  const count = (f: Filter) => onHost.filter((r) => f === 'all' || group(r.item) === f).length;
  const needing = $derived(onHost.filter((r) => r.item.needs_person?.length));
  const shown = $derived(
    onHost.filter((r) => (filter === 'all' || group(r.item) === filter) && (!text || r.item.key.toLowerCase().includes(text.toLowerCase()))),
  );
  const downHosts = $derived(unreachable.filter((h) => !session.picked || h === session.picked));
  const shownTotals = $derived(totals.filter((t) => !session.picked || t.host === session.picked));

  // The host filter's values: "all", or "h:" and the host's name (any string a host may have).
  const ALL = 'all';
  const hostValue = (h: string) => `h:${h}`;
  const picked = $derived(session.picked ? hostValue(session.picked) : ALL);
  const pick = (v: string) => (session.picked = v === ALL ? '' : v.slice(2));

  // A bench page opened from the list is titled from these until its own read answers.
  $effect(() => {
    for (const r of rows ?? []) session.repos[repoKey(r.host, r.item.key)] = r.item.member_names;
  });

  async function load() {
    let names: string[] = [];
    try {
      const m = await merged();
      if (m) {
        rows = m.benches.map((r) => ({ host: r.host, item: r.bench }));
        unreachable = m.unreachable;
        observedAt = m.observed_at ?? '';
        // Every host the list names, in the order it names them: those with benches, then the unreachable.
        names = [...new Set([...m.benches.map((r) => r.host), ...m.unreachable])];
        session.hosts = names;
        if (session.picked && !names.includes(session.picked)) session.picked = '';
      } else {
        const list = await inventory();
        rows = list.items.map((item) => ({ host: '', item }));
        unreachable = [];
        observedAt = list.observedAt;
      }
      failed = '';
    } catch (e) {
      failed = e instanceof Refused ? e.code : 'unavailable';
      return;
    }
    // Totals only from a host that returned them: no host grant, no tiles.
    const reading = (workspace ? names.filter((h) => !unreachable.includes(h)) : ['']).filter((h) => !session.noTotals.includes(h));
    const got = await Promise.all(reading.map(async (h) => {
      try {
        return { host: h, totals: (await observe<HostTotals>('host', { operation: 'host' }, {}, false, h)).result };
      } catch (e) {
        if (e instanceof Refused && e.code === 'no_access') session.noTotals.push(h);
        return null;
      }
    }));
    // A host not asked this time keeps the totals it last returned.
    totals = [...totals.filter((t) => !reading.includes(t.host)), ...got.filter((t) => t !== null)];
  }

  onMount(() => {
    // /?host=<name> (a bench page's host crumb) opens the list filtered to that host; the first read clears an unknown one.
    const host = new URLSearchParams(location.search).get('host');
    if (host) session.picked = host;
    return poll(load);
  });

  // A row's state in the suite's words: needs a person, held (working), ready (resting), setting up (queued), archived (off).
  const stateOf = (i: InventoryItem): State =>
    i.needs_person?.length ? 'needs' : i.availability === 'held' ? 'working' : group(i) === 'ready' ? 'resting' : group(i) === 'archived' ? 'off' : 'queued';
  const phaseWord = (i: InventoryItem) => (i.availability === 'held' ? 'held' : (PHASE_WORDS[i.phase] ?? i.phase));
  const columns = $derived<Column<Row>[]>([
    { key: 'bench', label: 'Bench', cell: benchCell },
    ...(several ? [{ key: 'host', label: 'Host', cell: hostCell }] : []),
    { key: 'phase', label: 'Phase', cell: phaseCell },
    { key: 'holder', label: 'Holder', cell: holderCell },
    { key: 'held', label: 'Held for', cell: heldCell },
    { key: 'size', label: 'Size', cell: sizeCell },
    { key: 'checkpoint', label: 'Last checkpoint', cell: checkpointCell },
  ]);
  const rowKey = (r: Row) => `${r.host}\u0000${r.item.key}`;
  const needs = (r: Row) => !!r.item.needs_person?.length;
  const rowHref = (r: Row) => benchHrefOn(r.host, r.item.key, 'changes');
</script>

<!-- A chosen key is the row's name, its repositories under it; a generated key's bench is named by its
     repositories, the key shortened under them (lib/names.ts). Names never break mid-word. -->
{#snippet benchCell(r: Row)}{@const name = benchName(r.item.key, r.item.member_names)}<span class="sb-benchcell">{#if name.subtitle}<span class="sb-name">{name.title}</span><IdText id={r.item.key} class="sb-meta sb-nowrap" />{:else}<span class="sb-key">{name.title}</span><span class="sb-meta">{r.item.member_names.join(', ')}</span>{/if}</span>{/snippet}
{#snippet hostCell(r: Row)}<span class="sb-nowrap">{r.host}</span>{/snippet}
{#snippet phaseCell(r: Row)}<StateLabel state={stateOf(r.item)} label={phaseWord(r.item)} />{/snippet}
{#snippet holderCell(r: Row)}{#if r.item.holder}<IdText id={r.item.holder.display} class="sb-holder" /><span class="sb-meta sb-block">{r.item.holder.source}</span>{:else}<span class="sb-meta">—</span>{/if}{/snippet}
{#snippet heldCell(r: Row)}<span class="sb-nowrap">{r.item.holder ? since(r.item.held_since) : '—'}</span>{/snippet}
{#snippet sizeCell(r: Row)}<span class="sb-nowrap">{bytes(r.item.storage.used)}</span>{#if r.item.storage.quota.status === 'available'}<span class="sb-meta sb-block sb-nowrap">of {bytes(r.item.storage.quota)}</span>{/if}{/snippet}
{#snippet checkpointCell(r: Row)}<span class="sb-nowrap">{r.item.checkpoint ? short(r.item.checkpoint.id) : 'none yet'}</span>{#if r.item.pending_checkpoint}<span class="sb-meta sb-block sb-nowrap">one pending</span>{/if}{/snippet}

<PageHeading eyebrow="SuperBench" title="Benches" lede="Every bench your watch grants cover. Read-only: looking is free, writing takes the lease." />

{#if failed && failed !== 'no_access' && failed !== 'reauth'}
  <Notice tone="error" title="Benches are not available right now">benchd did not answer ({failed}). This page tries again every 10 seconds.</Notice>
{/if}

{#if needing.length}
  <Notice tone="needs" title={needing.length === 1 ? '1 bench needs a person' : `${needing.length} benches need a person`}>
    <ul class="sb-needlist">
      {#each needing as { host: h, item: i } (`${h}\u0000${i.key}`)}
        <li><a class="vk-link" href={benchHrefOn(h, i.key, 'changes')} title={isGenerated(i.key) ? i.key : undefined}>{benchName(i.key, i.member_names).title}</a>{#if several}{' '}<span class="sb-meta">on {h}</span>{/if}:
          {(i.needs_person ?? []).map((n) => NEED_WORDS[n.reason] ?? n.reason).join(' · ')}</li>
      {/each}
    </ul>
  </Notice>
{/if}

{#if shownTotals.length}
  <section class="sb-section" aria-label="Hosts">
    <SectionHeader n={1} title="Hosts" count={shownTotals.length} level={2} meta="totals from each host you have a grant on" />
    <div class="sb-hosts">
      {#each shownTotals as { host: name, totals: host } (name)}
        <section class="sb-tiles" aria-label={`Host ${host.host.label}`}>
          <FigureRow label={host.host.label} size="sm" items={[
            { value: bytes(host.disk.used), label: `Disk used, of ${bytes(host.disk.total)}` },
            { value: host.benches, label: `Benches on ${hostInSentence(host.host.label)}` },
            { value: host.benches_held, label: 'Held now' },
          ]} />
        </section>
      {/each}
    </div>
  </section>
{/if}

<section class="sb-section" aria-label="Benches">
  <SectionHeader n={shownTotals.length ? 2 : undefined} title="Benches" count={rows ? onHost.length : undefined} level={2} />
  <div class="sb-toolbar">
    <Segmented label="Show" bind:value={filter} size="sm" options={[
      { value: 'all', label: `All ${count('all')}` }, { value: 'held', label: `Held ${count('held')}` },
      { value: 'ready', label: `Ready ${count('ready')}` }, { value: 'setup', label: `Setting up ${count('setup')}` },
      { value: 'archived', label: `Archived ${count('archived')}` },
    ]} />
    {#if several && session.hosts}
      <Segmented label="Host" size="sm" bind:value={() => picked, pick}
        options={[{ value: ALL, label: 'All hosts' }, ...session.hosts.map((h) => ({ value: hostValue(h), label: h }))]} />
    {/if}
    <label class="sb-filter"><span class="vk-visually-hidden">Filter benches by key</span>
      <input class="sb-search" type="search" placeholder="filter by key" bind:value={text} /></label>
  </div>
  {#if rows === null}
    <p class="sb-meta">{failed ? '' : 'Reading benches…'}</p>
  {:else if !rows.length && !unreachable.length}
    <EmptyState title="No benches you can see" body="Your grants on this host cover no bench yet. The host's operator gives grants." />
  {:else}
    <div class="sb-tablebox">
      <DataTable label="Benches you can watch" {columns} rows={shown} {rowKey} {needs} {rowHref} titleKey="bench" />
    </div>
    {#each downHosts as h (h)}
      <p class="sb-quiet">{h} is unreachable right now. Its benches come back on their own.</p>
    {/each}
  {/if}
  {#if observedAt}<p class="sb-meta">Observed {ago(observedAt)}</p>{/if}
</section>
