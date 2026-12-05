<script lang="ts">
  // The sign-in pages are bench-web's own; this only points there.
  import { Button } from '@superjackfruitlabs/vibekit-ui';
  import PageHeading from '../shell/PageHeading.svelte';
  let { to = '/signin' }: { to?: string } = $props();
</script>

<div class="sb-narrow">
  <PageHeading eyebrow="SuperBench" title="Sign in to SuperBench" lede="Your session has ended or has not started." />
  <div class="sb-actions"><Button href={to}>Sign in</Button></div>
</div>
