<script lang="ts">
  // Files (artboard 4): a member's checkout, read-only. Hidden names show
  // with a marker and nothing to open; an ignored directory is one row and
  // is not walked. The URL is /files/<member>/<path>.
  import { Button } from '@superjackfruitlabs/vibekit-ui';
  import { untrack } from 'svelte';
  import { observe, Refused, type FileChunk, type TreeEntry } from '../lib/api';
  import { base64, pieces, size } from '../lib/format';
  import { benchHref } from '../lib/route';

  let { key, snapshot, members, rest }: { key: string; snapshot: string; members: string[]; rest: string[] } = $props();
  const MAX_SHOWN = 1 << 20;
  const k = $derived(encodeURIComponent(key));
  const member = $derived(rest[0] ?? members[0] ?? '');
  const target = $derived(rest.slice(1).join('/'));

  let dirs = $state<Record<string, TreeEntry[]>>({});
  let more = $state<Record<string, boolean>>({});
  let open = $state<Record<string, boolean>>({});
  let failed = $state('');
  let file = $state('');
  let body = $state<string | null>(null);
  let read = $state(0);
  let total = $state(0);
  let note = $state('');
  let stopped = $state(false);
  let stream = pieces();

  async function list(path: string) {
    if (dirs[path]) return dirs[path];
    const entries: TreeEntry[] = [];
    let cursor: string | undefined;
    for (let page = 0; page < 10; page++) {
      const r = await observe<{ entries: TreeEntry[]; next_cursor?: string }>(`k/${k}/tree`,
        { operation: 'tree', key, snapshot, member, path, cursor }, { member, path, cursor, snapshot });
      entries.push(...r.result.entries);
      cursor = r.result.next_cursor;
      if (!cursor) break;
    }
    more[path] = !!cursor;
    dirs[path] = entries;
    return entries;
  }

  // Reads one 64 KiB piece; the pieces decode as one stream. A NUL ends
  // the text: a first piece with one is a binary file, a later one keeps
  // what is shown and stops there.
  async function readFile(path: string, offset = 0) {
    if (!offset) {
      stream = pieces();
      stopped = false;
    }
    try {
      const r = await observe<FileChunk>(`k/${k}/file`, { operation: 'file', key, snapshot, member, path, offset, length: 65536 },
        { member, path, offset: offset || undefined, snapshot });
      if (path !== file) return; // another file was opened meanwhile
      const raw = base64(r.result.data_base64);
      total = r.result.total_bytes;
      read = offset + raw.length;
      const t = stream.push(raw, read >= total);
      if (stream.binary && !offset && !t) {
        body = null;
        note = `Binary file, ${size(total)}: its contents are not shown.`;
        return;
      }
      body = (offset ? (body ?? '') : '') + t;
      if (stream.binary) {
        stopped = true;
        note = 'Binary content from here on: the rest is not shown.';
      }
    } catch (e) {
      body = null;
      note = e instanceof Refused && e.code === 'content_unavailable' ? 'Contents not available.' : 'This file is not available right now.';
    }
  }

  // Opens the URL's path: every directory above it, then the file itself.
  async function reveal(m: string, path: string) {
    failed = '';
    file = '';
    body = null;
    note = '';
    if (!m) return;
    try {
      await list('');
      const parts = path ? path.split('/') : [];
      for (let i = 0; i < parts.length; i++) {
        const dir = parts.slice(0, i).join('/');
        const entry = (await list(dir)).find((e) => e.name === parts[i]);
        if (!entry || entry.hidden || entry.ignored) break;
        const here = parts.slice(0, i + 1).join('/');
        if (entry.kind === 'directory') {
          open[here] = true;
          await list(here);
        } else if (i === parts.length - 1 && entry.kind === 'file' && entry.readable) {
          file = here;
          await readFile(here);
        }
      }
    } catch (e) {
      failed = e instanceof Refused ? e.code : 'unavailable';
    }
  }

  let shownMember = '';
  $effect(() => {
    const m = member, path = target;
    untrack(() => {
      if (m !== shownMember) {
        shownMember = m;
        dirs = {};
        open = {};
      }
      reveal(m, path);
    });
  });

  async function toggle(path: string) {
    open[path] = !open[path];
    if (open[path]) await list(path).catch(() => (open[path] = false));
  }
  const href = (path: string) => benchHref(key, 'files', member, ...path.split('/'));
</script>

{#snippet tree(path: string)}
  <ul>
    {#each dirs[path] ?? [] as e (e.name)}
      {@const p = path ? `${path}/${e.name}` : e.name}
      <li>
        {#if e.hidden}
          <span class="sb-item"><span>{e.name}</span><span class="sb-tag">hidden</span></span>
        {:else if e.ignored}
          <span class="sb-item"><span>▸ {e.name}</span><span class="sb-tag">ignored · not listed</span></span>
        {:else if e.kind === 'directory'}
          <button type="button" class="sb-item" aria-expanded={!!open[p]} onclick={() => toggle(p)}><span>{open[p] ? '▾' : '▸'} {e.name}</span></button>
          {#if open[p]}{@render tree(p)}{/if}
        {:else if e.kind === 'file' && e.readable}
          <a class="sb-item" href={href(p)} aria-current={file === p ? 'page' : undefined}><span>{e.name}</span><span class="sb-meta">{e.size !== undefined ? size(e.size) : ''}</span></a>
        {:else}
          <span class="sb-item"><span>{e.name}</span><span class="sb-meta">{e.kind === 'symlink' ? 'link' : 'unavailable'}</span></span>
        {/if}
      </li>
    {/each}
    {#if more[path]}<li class="sb-note">More entries are not listed.</li>{/if}
  </ul>
{/snippet}

{#if members.length > 1}
  <nav class="sb-row" aria-label="Repositories">
    {#each members as m (m)}<a class="sb-tag" class:sb-tag--held={m === member} href={benchHref(key, 'files', m)}>{m}</a>{/each}
  </nav>
{/if}

<section class="sb-split">
  <nav class="sb-tree" aria-label="Files">
    {#if !member}
      <p class="sb-note">This bench has no repositories to list.</p>
    {:else if failed && !dirs['']}
      <p class="sb-note">{failed === 'content_unavailable' ? 'Files are not available for this bench.' : 'Files are not available right now.'}</p>
    {:else if !dirs['']}
      <p class="sb-note">Reading files…</p>
    {:else}
      <div class="sb-group">{member}</div>
      {@render tree('')}
      <p class="sb-note sb-meta">Secret files and ignored directories are not shown.</p>
    {/if}
  </nav>
  <div class="sb-view">
    {#if file}
      <div class="sb-viewhead"><span>{member}/{file}</span><span class="sb-meta">{size(total)} · read-only</span></div>
      {#if note}<p class="sb-note">{note}</p>{/if}
      {#if body !== null}
        <div class="sb-lines">{#each body.split('\n') as line, i (i)}<div><span class="sb-n">{i + 1}</span>{line}</div>{/each}</div>
        {#if read < total && !stopped}
          {#if read < MAX_SHOWN}
            <div class="sb-note"><Button variant="secondary" size="sm" onclick={() => readFile(file, read)}>Show more</Button></div>
          {:else}
            <p class="sb-note">Only the first 1 MB is shown.</p>
          {/if}
        {/if}
      {/if}
    {:else if dirs['']}
      <p class="sb-note">Choose a file to read it.</p>
    {/if}
  </div>
</section>
