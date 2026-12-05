<script lang="ts">
  // Spec section 7: the same page for a bench that does not exist and one
  // outside the grants. It names the viewer and the operator's command, and
  // never says whether the bench exists.
  import { Button } from '@superjackfruitlabs/vibekit-ui';
  import PageHeading from '../shell/PageHeading.svelte';

  let { principal, key }: { principal: string; key: string } = $props();
  const you = $derived(principal || '<you>');
</script>

<div class="sb-narrow sb-noaccess">
  <PageHeading eyebrow={key || 'Bench'} title="You can't see this bench"
    lede={`You're signed in${principal ? ` as ${principal}` : ''}, but no watch grant on this host covers this bench, its card or its board. Grants are per bench, per card or per board, and the host's operator gives them.`} />
  {#if key}
    <div class="sb-hint">
      <p class="sb-meta">Ask the operator to run, on the host:</p>
      <code class="sb-code" data-command>bench workspace remote-grant --socket /run/superbench/benchd.sock add --principal {you} {key}</code>
      <p class="sb-meta">Press y to copy it.</p>
    </div>
  {/if}
  <div class="sb-actions">
    <Button variant="secondary" href="/">Benches you can see</Button>
    <Button variant="ghost" href="/signout">Sign in as someone else</Button>
  </div>
  <p class="sb-meta">This page doesn't say whether the bench exists, who holds it or what's in it.</p>
</div>
