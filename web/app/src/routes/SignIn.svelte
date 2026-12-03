<script lang="ts">
  // The sign-in pages are bench-web's own; this only points there.
  let { to = '/signin' }: { to?: string } = $props();
</script>

<section class="sb-noaccess">
  <h1>Sign in to SuperBench</h1>
  <p>Your session has ended or has not started.</p>
  <p><a class="vk-link" href={to}>Sign in</a></p>
</section>
