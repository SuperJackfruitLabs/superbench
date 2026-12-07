<script lang="ts">
  // Changes (artboard 2): the changed files per repository, paged, with the
  // three compare modes; one file's diff beside them. A hidden path shows
  // its name only: its contents are never read.
  import { Button, Segmented } from '@superjackfruitlabs/vibekit-ui';
  import { untrack } from 'svelte';
  import { observe, Refused, type Diff, type DiffFile } from '../lib/api';
  import { base64, pieces } from '../lib/format';

  type Compare = 'worktree_base' | 'checkpoint_base' | 'worktree_checkpoint';
  let { key, snapshot, checkpoint }: { key: string; snapshot: string; checkpoint?: string } = $props();
  let compare = $state<Compare>('worktree_base');
  let files = $state<DiffFile[] | null>(null);
  let next = $state('');
  let failed = $state('');
  let open = $state<DiffFile | null>(null);
  let diff = $state('');
  const lines = $derived(diff ? diff.split('\n') : []);
  let opened = 0; // the open diff: a read for an earlier one stops
  let note = $state('');

  const base = $derived(compare === 'worktree_base' ? undefined : checkpoint);
  const k = $derived(encodeURIComponent(key));

  async function list(cursor?: string) {
    failed = '';
    try {
      const r = await observe<Diff>(`k/${k}/changes`, { operation: 'diff', key, snapshot, compare, base_checkpoint: base, cursor },
        { compare, checkpoint: base, cursor, snapshot });
      files = [...(cursor ? (files ?? []) : []), ...(r.result.files ?? [])];
      next = r.result.next_cursor ?? '';
    } catch (e) {
      failed = e instanceof Refused ? e.code : 'unavailable';
      if (!cursor) files = [];
    }
  }

  $effect(() => {
    void compare;
    untrack(() => {
      open = null;
      opened++;
      files = null;
      list();
    });
  });

  async function show(f: DiffFile) {
    const token = ++opened;
    open = f;
    diff = '';
    note = '';
    if (f.hidden) return void (note = 'Hidden: this path matches the host\'s secret patterns, so its contents are not shown.');
    if (f.binary) return void (note = 'Binary file: its contents are not shown.');
    if (f.too_large) return void (note = 'This change is too large to show here.');
    const stream = pieces();
    let cursor: string | undefined;
    try {
      do {
        const r = await observe<Diff>(`k/${k}/diff`, { operation: 'diff', key, snapshot, member: f.repository, path: f.path, compare, base_checkpoint: base, cursor },
          { member: f.repository, path: f.path, compare, checkpoint: base, cursor, snapshot });
        if (token !== opened) return;
        cursor = r.result.next_cursor;
        diff += stream.push(base64(r.result.data_base64), !cursor);
        if (stream.binary) return void (note = diff ? 'Binary content from here on: the rest is not shown.' : 'Binary file: its contents are not shown.');
        if (!cursor && r.result.truncated) note = 'This diff is over the size limit; the rest is not shown.';
      } while (cursor);
    } catch (e) {
      if (token !== opened) return;
      note = e instanceof Refused && e.code === 'content_unavailable' ? 'Contents not available.' : 'This diff is not available right now.';
    }
  }

  const groups = $derived.by(() => {
    const by = new Map<string, DiffFile[]>();
    for (const f of files ?? []) by.set(f.repository, [...(by.get(f.repository) ?? []), f]);
    return [...by];
  });
  const kind = (l: string) => (l.startsWith('@@') ? 'sb-hunk' : l.startsWith('+') && !l.startsWith('+++') ? 'sb-add' : l.startsWith('-') && !l.startsWith('---') ? 'sb-del' : '');
</script>

<div class="sb-row">
  <div class="sb-modes"><Segmented label="Compare" bind:value={compare} size="sm" options={[
    { value: 'worktree_base', label: 'Working tree vs base' },
    { value: 'checkpoint_base', label: 'Last checkpoint vs base', disabled: !checkpoint },
    { value: 'worktree_checkpoint', label: 'Since last checkpoint', disabled: !checkpoint },
  ]} /></div>
  {#if !checkpoint}<span class="sb-meta">No confirmed checkpoint yet: only the working tree compares.</span>{/if}
</div>

<section class="sb-split">
  <div class="sb-list">
    {#if files === null}
      <p class="sb-note">Reading changes…</p>
    {:else if failed && !files.length}
      <p class="sb-note">{failed === 'content_unavailable' ? 'Changes are not available for this bench.' : 'Changes are not available right now.'}</p>
    {:else if !files.length}
      <p class="sb-note">No changes.</p>
    {:else}
      {#each groups as [repo, list] (repo)}
        <div class="sb-group">{repo}</div>
        <ul>
          {#each list ?? [] as f (f.repository + '\u0000' + f.path)}
            <li>
              <button type="button" class="sb-item" aria-current={open === f} onclick={() => show(f)}>
                <span>{f.path}</span>
                <span class="sb-meta">
                  {#if f.hidden}hidden{:else if f.binary}binary{:else if f.too_large}too large{:else}
                    {#if f.additions}<span class="sb-plus">+{f.additions}</span>{/if}
                    {#if f.deletions}<span class="sb-minus"> −{f.deletions}</span>{/if}
                  {/if}
                  {f.status}
                </span>
              </button>
            </li>
          {/each}
        </ul>
      {/each}
      {#if next}<div class="sb-note"><Button variant="secondary" size="sm" onclick={() => list(next)}>More changes</Button></div>{/if}
    {/if}
  </div>
  <div class="sb-view">
    {#if open}
      <div class="sb-viewhead"><span>{open.repository}/{open.path}</span></div>
      {#if note}<p class="sb-note">{note}</p>{/if}
      <div class="sb-lines">{#each lines as line, i (i)}<div class={kind(line)}>{line}</div>{/each}</div>
    {:else if files?.length}
      <p class="sb-note">Choose a file to see its change.</p>
    {/if}
  </div>
</section>
