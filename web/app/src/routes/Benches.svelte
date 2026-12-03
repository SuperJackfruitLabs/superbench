<script lang="ts">
  // The bench list (artboard 1): benches needing a person first, host totals
  // only for a viewer whose grants include the host, then every bench the
  // viewer's grants cover. Polled every 10 s while the tab is visible.
  import { EmptyState, Notice, Segmented } from '@superjackfruitlabs/vibekit-ui';
  import { onMount } from 'svelte';
  import { inventory, observe, Refused, type HostTotals, type InventoryItem } from '../lib/api';
  import { ago, bytes, NEED_WORDS, PHASE_WORDS, short, since } from '../lib/format';
  import { poll } from '../lib/poll';
  import { benchHref } from '../lib/route';

  type Filter = 'all' | 'held' | 'ready' | 'setup' | 'archived';
  let items = $state<InventoryItem[] | null>(null);
  let host = $state<HostTotals | null>(null);
  let observedAt = $state('');
  let failed = $state('');
  let filter = $state<Filter>('all');
  let text = $state('');

  const group = (i: InventoryItem): Filter =>
    i.availability === 'held' ? 'held' : PHASE_WORDS[i.phase] === 'ready' ? 'ready' : PHASE_WORDS[i.phase] === 'archived' ? 'archived' : 'setup';
  const count = (f: Filter) => (items ?? []).filter((i) => f === 'all' || group(i) === f).length;
  const needing = $derived((items ?? []).filter((i) => i.needs_person?.length));
  const shown = $derived(
    (items ?? []).filter((i) => (filter === 'all' || group(i) === filter) && (!text || i.key.toLowerCase().includes(text.toLowerCase()))),
  );

  async function load() {
    try {
      const list = await inventory();
      items = list.items;
      observedAt = list.observedAt;
      failed = '';
    } catch (e) {
      failed = e instanceof Refused ? e.code : 'unavailable';
      return;
    }
    try {
      host = (await observe<HostTotals>('host', { operation: 'host' }, {}, false)).result;
    } catch {
      host = null; // no host grant: no totals
    }
  }

  onMount(() => poll(load));
</script>

{#if failed && failed !== 'no_access' && failed !== 'reauth'}
  <Notice tone="error" title="Benches are not available right now">benchd did not answer ({failed}). This page tries again every 10 seconds.</Notice>
{/if}

{#if host}
  <section class="sb-tiles" aria-label="Host">
    <div><div class="sb-meta">Disk used</div><div class="sb-figure">{bytes(host.disk.used)}</div><div class="sb-meta">of {bytes(host.disk.total)}</div></div>
    <div><div class="sb-meta">Benches</div><div class="sb-figure">{host.benches}</div><div class="sb-meta">on {host.host.label}</div></div>
    <div><div class="sb-meta">Held now</div><div class="sb-figure">{host.benches_held}</div></div>
  </section>
{/if}

{#if needing.length}
  <section class="sb-section" aria-labelledby="needs">
    <h2 id="needs">Needs you</h2>
    <ul class="sb-events">
      {#each needing as i (i.key)}
        <li class="sb-needs">
          <span class="sb-tag sb-tag--needs">{PHASE_WORDS[i.phase] ?? i.phase}</span>
          <a href={benchHref(i.key, 'changes')}>{i.key}</a>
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
  {#if items === null}
    <p class="sb-meta">{failed ? '' : 'Reading benches…'}</p>
  {:else if !items.length}
    <EmptyState title="No benches you can see" body="Your grants on this host cover no bench yet. The host's operator gives grants." />
  {:else}
    <table class="sb-table">
      <thead><tr><th>Bench</th><th>Phase</th><th>Holder</th><th>Held for</th><th>Size</th><th>Last checkpoint</th></tr></thead>
      <tbody>
        {#each shown as i (i.key)}
          <tr>
            <td><a href={benchHref(i.key, 'changes')}>{i.key}</a><div class="sb-meta">{i.member_names.join(', ')}</div></td>
            <td><span class={['sb-tag', i.availability === 'held' && 'sb-tag--held']}>{i.availability === 'held' ? 'held' : (PHASE_WORDS[i.phase] ?? i.phase)}</span></td>
            <td>{i.holder ? i.holder.display : '—'}{#if i.holder}<div class="sb-meta">{i.holder.source}</div>{/if}</td>
            <td>{i.holder ? since(i.held_since) : '—'}</td>
            <td>{bytes(i.storage.used)}{#if i.storage.quota.status === 'available'}<div class="sb-meta">of {bytes(i.storage.quota)}</div>{/if}</td>
            <td>{i.checkpoint ? short(i.checkpoint.id) : 'none yet'}{#if i.pending_checkpoint}<div class="sb-meta">one pending</div>{/if}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
  {#if observedAt}<p class="sb-meta">Observed {ago(observedAt)}</p>{/if}
</section>
