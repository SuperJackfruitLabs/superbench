<script lang="ts">
  import { VibeRoot } from '@superjackfruitlabs/vibekit-ui';
  import { onMount } from 'svelte';
  import { whoami } from './lib/api';
  import { accent, applyAppearance, attributes, loadAppearance, phaseNow, PRODUCT, saveAppearance } from './lib/appearance';
  import { copyShown, keyHandler } from './lib/keys';
  import { benchHref, navigate, parseRoute, TABS } from './lib/route';
  import { session } from './lib/state.svelte';
  import Bench from './routes/Bench.svelte';
  import Benches from './routes/Benches.svelte';
  import NoAccess from './routes/NoAccess.svelte';
  import SignIn from './routes/SignIn.svelte';
  import AppearanceDialog from './shell/AppearanceDialog.svelte';
  import ShellView from './shell/ShellView.svelte';

  let path = $state(location.pathname);
  const route = $derived(parseRoute(path));
  let appearance = $state(loadAppearance());
  let picking = $state(false);
  const phase = phaseNow();
  const theme = $derived(attributes(appearance, phase)['data-theme']);

  const section = $derived(session.signIn ? 'Sign in' : route.name === 'benches' ? 'Benches' : 'Bench');
  const title = $derived(session.signIn ? 'Sign in' : route.name === 'bench' ? route.key : route.name === 'benches' ? 'Benches' : 'Bench');

  function moved() {
    path = location.pathname;
    session.noAccess = false;
  }

  // Same-origin page links move without a reload; sign-in pages are the server's.
  function click(e: MouseEvent) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const a = (e.target as Element | null)?.closest?.('a');
    const href = a?.getAttribute('href');
    if (!a || !href || a.target || !(href === '/' || href.startsWith('/k/') || href.startsWith('/h/'))) return;
    e.preventDefault();
    navigate(href);
  }

  const keys = keyHandler({
    tab: (n) => {
      if (route.name === 'bench' && !session.noAccess) navigate(benchHref(route.key, TABS[n - 1]!));
    },
    benches: () => navigate('/'),
    copy: () => void copyShown(),
  });

  onMount(() => {
    addEventListener('popstate', moved);
    document.addEventListener('click', click);
    document.addEventListener('keydown', keys);
    whoami().then((p) => (session.principal = p || session.principal)).catch(() => undefined);
    return () => {
      removeEventListener('popstate', moved);
      document.removeEventListener('click', click);
      document.removeEventListener('keydown', keys);
    };
  });

  function choose(next: typeof appearance) {
    appearance = next;
    saveAppearance(next);
    applyAppearance(next);
  }
  // Light or Dark, explicitly: the opposite of what is showing now.
  const toggleTheme = () => choose({ ...appearance, theme: theme === 'dark' ? 'light' : 'dark' });
</script>

<VibeRoot vibe={appearance.vibe} {theme} accent={accent(appearance)} product={PRODUCT}>
  <ShellView {section} {title} here={route.name === 'benches' || route.name === 'bench' ? 'benches' : ''} principal={session.principal} {phase}
    dark={theme === 'dark'} ontoggletheme={toggleTheme} onappearance={() => (picking = true)}>
    {#if route.name === 'bench'}
      <nav class="sb-crumbs" aria-label="Breadcrumb"><a href="/">Benches</a><span aria-hidden="true">/</span>{#if route.host}<span>{route.host}</span><span aria-hidden="true">/</span>{/if}<span>{route.key}</span></nav>
    {:else if session.hosts && route.name === 'benches'}
      <label class="sb-hostpick"><span class="vk-visually-hidden">Host</span>
        <select class="sb-search" bind:value={session.picked}>
          <option value="">All hosts</option>
          {#each session.hosts as h (h)}<option value={h}>{h}</option>{/each}
        </select></label>
    {/if}
    {#if session.signIn}
      <SignIn to={session.signIn} />
    {:else if session.noAccess}
      <NoAccess principal={session.principal} key={route.name === 'bench' ? route.key : ''} />
    {:else if route.name === 'benches'}
      <Benches />
    {:else if route.name === 'bench'}
      {#key route.key}
        <Bench key={route.key} tab={route.tab} rest={route.rest} />
      {/key}
    {:else}
      <NoAccess principal={session.principal} key="" />
    {/if}
  </ShellView>

  <AppearanceDialog bind:open={picking} value={appearance} {phase} onchange={choose} />
</VibeRoot>
