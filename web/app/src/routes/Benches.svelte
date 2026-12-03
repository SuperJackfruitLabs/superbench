<script lang="ts">
  // The bench list (artboard 1): benches needing a person first, host totals
  // only for a viewer whose grants include the host, then every bench the
  // viewer's grants cover. Polled every 10 s while the tab is visible.
  import { EmptyState, Notice, Segmented } from '@superjackfruitlabs/vibekit-ui';
  import { onMount } from 'svelte';
  import { inventory, merged, observe, Refused, type HostTotals, type InventoryItem } from '../lib/api';
  import { ago, bytes, NEED_WORDS, PHASE_WORDS, short, since } from '../lib/format';
  import { poll } from '../lib/poll';
  import { benchHrefOn } from '../lib/route';
  import { session } from '../lib/state.svelte';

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
  const onHost = $derived((rows ?? []).filter((r) => !session.picked || r.host === session.picked));
  const count = (f: Filter) => onHost.filter((r) => f === 'all' || group(r.item) === f).length;
  const needing = $derived(onHost.filter((r) => r.item.needs_person?.length));
  const shown = $derived(
    onHost.filter((r) => (filter === 'all' || group(r.item) === filter) && (!text || r.item.key.toLowerCase().includes(text.toLowerCase()))),
  );
  const downHosts = $derived(unreachable.filter((h) => !session.picked || h === session.picked));
  const shownTotals = $derived(totals.filter((t) => !session.picked || t.host === session.picked));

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

  onMount(() => poll(load));
</script>

{#if failed && failed !== 'no_access' && failed !== 'reauth'}
  <Notice tone="error" title="Benches are not available right now">benchd did not answer ({failed}). This page tries again every 10 seconds.</Notice>
{/if}

{#each shownTotals as { host: name, totals: host } (name)}
  <section class="sb-tiles" aria-label={`Host ${host.host.label}`}>
    {#if workspace}<h2 class="sb-meta">{host.host.label}</h2>{/if}
    <div><div class="sb-meta">Disk used</div><div class="sb-figure">{bytes(host.disk.used)}</div><div class="sb-meta">of {bytes(host.disk.total)}</div></div>
    <div><div class="sb-meta">Benches</div><div class="sb-figure">{host.benches}</div><div class="sb-meta">on {host.host.label}</div></div>
    <div><div class="sb-meta">Held now</div><div class="sb-figure">{host.benches_held}</div></div>
  </section>
{/each}

{#if needing.length}
  <section class="sb-section" aria-labelledby="needs">
    <h2 id="needs">Needs you</h2>
    <ul class="sb-events">
      {#each needing as { host: h, item: i } (`${h}/${i.key}`)}
        <li class="sb-needs">
          <span class="sb-tag sb-tag--needs">{PHASE_WORDS[i.phase] ?? i.phase}</span>
          <a href={benchHrefOn(h, i.key, 'changes')}>{i.key}</a>{#if workspace}<span class="sb-meta">on {h}</span>{/if}
          <span>{(i.needs_person ?? []).map((n) => NEED_WORDS[n.reason] ?? n.reason).join(' · ')}</span>
        </li>
      {/each}
    </ul>
  </section>
{/if}

<section class="sb-section" aria-labelledby="all">
  <div class="sb-row">
    <h2 id="all">Benches</h2>
    <div class="sb-push">
      <Segmented label="Show" bind:value={filter} size="sm" options={[
        { value: 'all', label: `All ${count('all')}` }, { value: 'held', label: `Held ${count('held')}` },
        { value: 'ready', label: `Ready ${count('ready')}` }, { value: 'setup', label: `Setting up ${count('setup')}` },
        { value: 'archived', label: `Archived ${count('archived')}` },
      ]} />
    </div>
    <label><span class="vk-visually-hidden">Filter benches by key</span>
      <input class="sb-search" type="search" placeholder="filter by key" bind:value={text} /></label>
  </div>
  {#if rows === null}
    <p class="sb-meta">{failed ? '' : 'Reading benches…'}</p>
  {:else if !rows.length && !unreachable.length}
    <EmptyState title="No benches you can see" body="Your grants on this host cover no bench yet. The host's operator gives grants." />
  {:else}
    <table class="sb-table">
      <thead><tr><th>Bench</th>{#if workspace}<th>Host</th>{/if}<th>Phase</th><th>Holder</th><th>Held for</th><th>Size</th><th>Last checkpoint</th></tr></thead>
      <tbody>
        {#each shown as { host: h, item: i } (`${h}/${i.key}`)}
          <tr>
            <td><a href={benchHrefOn(h, i.key, 'changes')}>{i.key}</a><div class="sb-meta">{i.member_names.join(', ')}</div></td>
            {#if workspace}<td>{h}</td>{/if}
            <td><span class={['sb-tag', i.availability === 'held' && 'sb-tag--held']}>{i.availability === 'held' ? 'held' : (PHASE_WORDS[i.phase] ?? i.phase)}</span></td>
            <td>{i.holder ? i.holder.display : '—'}{#if i.holder}<div class="sb-meta">{i.holder.source}</div>{/if}</td>
            <td>{i.holder ? since(i.held_since) : '—'}</td>
            <td>{bytes(i.storage.used)}{#if i.storage.quota.status === 'available'}<div class="sb-meta">of {bytes(i.storage.quota)}</div>{/if}</td>
            <td>{i.checkpoint ? short(i.checkpoint.id) : 'none yet'}{#if i.pending_checkpoint}<div class="sb-meta">one pending</div>{/if}</td>
          </tr>
        {/each}
        {#each downHosts as h (h)}
          <tr class="sb-quiet"><td colspan="7">{h} is unreachable right now. Its benches come back on their own.</td></tr>
        {/each}
      </tbody>
    </table>
  {/if}
  {#if observedAt}<p class="sb-meta">Observed {ago(observedAt)}</p>{/if}
</section>
