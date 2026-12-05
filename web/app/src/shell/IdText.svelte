<script lang="ts">
  /**
   * An id as a person reads it. A generated id shows shortened in the middle (lib/names.ts); its full
   * text is the mouse's tooltip and, visually hidden, what a screen reader reads. Any other text
   * shows as it is.
   */
  import { isGenerated, shortId } from '../lib/names';

  let { id, class: klass = '' }: { id: string; class?: string } = $props();
</script>

{#if isGenerated(id)}<span class={['sb-mono', klass]} title={id}><span aria-hidden="true">{shortId(id)}</span><span class="vk-visually-hidden">{id}</span></span>{:else}<span class={klass || undefined}>{id}</span>{/if}
