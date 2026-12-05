<script lang="ts">
  /**
   * The one shell, in every vibe, composed as SuperPipeline's ShellView: vibekit's AppShell with
   * AppNav (the SuperBench mark, Benches, Appearance in the foot and the account menu), Masthead
   * and StatusLine (the keys). Below PHONE_QUERY the same component hands AppShell its phone
   * slots: PhoneHeader and PhoneTabBar (with You, the account menu). Daylight draws the sky of the
   * hour behind the masthead; the other vibes draw no signature.
   */
  import {
    AppNav, AppShell, IconButton, Masthead, PhoneHeader, PhoneTabBar, Sky, StatusLine, useVibe,
    type MenuItem, type NavItem, type Phase, type PhoneTabItem,
  } from '@superjackfruitlabs/vibekit-ui';
  import type { Snippet } from 'svelte';
  import BrandMark from './BrandMark.svelte';
  import './shell.css';

  /** Below this width the shell is the phone's (SuperPipeline's shell width). */
  const PHONE_QUERY = '(max-width: 899.98px)';

  let {
    section, title, here = 'benches', principal, phase, dark, ontoggletheme, onappearance, signedOut = false, children,
  }: {
    /** The masthead's eyebrow after "SuperBench · ". */
    section: string;
    title: string;
    /** The rail item the page is under. */
    here?: 'benches' | '';
    principal: string;
    phase: Phase;
    dark: boolean;
    ontoggletheme: () => void;
    onappearance: () => void;
    /** The signed-out frame: no destinations, the account "not signed in", a link to sign in. */
    signedOut?: boolean;
    children: Snippet;
  } = $props();

  const vibe = useVibe();
  let signout = $state<HTMLFormElement>();

  const initials = $derived.by(() => {
    const parts = principal.split(/[^\p{L}\p{N}]+/u).filter(Boolean);
    if (!parts.length) return '?';
    return (parts.length > 1 ? parts[0]![0]! + parts[1]![0]! : parts[0]!.slice(0, 2)).toUpperCase();
  });
  const items = $derived<NavItem[]>(signedOut ? [] : [{ id: 'benches', label: 'Benches', href: '/', icon: benchesIcon, current: here === 'benches', kbd: 'G B' }]);
  const accountItems = $derived<MenuItem[]>([
    ...(principal ? [{ heading: principal }] : []),
    { label: 'Dark theme', checked: dark, oncheckedchange: () => ontoggletheme() },
    { label: 'Appearance…', onselect: () => onappearance() },
    { separator: true },
    { label: 'Sign out', onselect: () => signout?.submit() },
  ]);
  const name = $derived(principal || 'Account');
  const tabs = $derived<PhoneTabItem[]>(signedOut ? [{ id: 'signin', label: 'Sign in', href: '/signin', icon: youIcon }] : [
    ...items.map(({ kbd: _kbd, ...item }) => item),
    { id: 'you', label: 'You', href: '#you', icon: youIcon, menu: { label: 'You', name, items: accountItems } },
  ]);
  const account = $derived(signedOut ? { initials: '?', name: 'not signed in', href: '/signin' } : { initials, name, items: accountItems, menuLabel: 'Account' });
</script>

{#snippet benchesIcon()}<svg class="vk-icon" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M3 10h18"></path><path d="M5 10v8"></path><path d="M19 10v8"></path><path d="M4 6h16v4H4z"></path></svg>{/snippet}
{#snippet sunIcon()}<svg class="vk-icon" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><circle cx="12" cy="12" r="4"></circle><path d="M12 2v2"></path><path d="M12 20v2"></path><path d="m4.93 4.93 1.41 1.41"></path><path d="m17.66 17.66 1.41 1.41"></path><path d="M2 12h2"></path><path d="M20 12h2"></path><path d="m6.34 17.66-1.41 1.41"></path><path d="m19.07 4.93-1.41 1.41"></path></svg>{/snippet}
{#snippet youIcon()}<span class="ph-you" aria-hidden="true">{signedOut ? '?' : initials}</span>{/snippet}
{#snippet markIcon()}<BrandMark class="sh-mark" />{/snippet}

{#snippet foot()}
  <IconButton icon={sunIcon} label="Appearance" aria-haspopup="dialog" title="Appearance" onclick={onappearance} />
{/snippet}
{#snippet nav()}
  <AppNav label="SuperBench" {items} {account} mark={{ label: 'SuperBench', letter: 'B', href: '/', logo: markIcon }} appearance={signedOut ? undefined : foot} />
{/snippet}
{#snippet masthead()}
  <div class="sh-top">
    <Masthead heading={false} eyebrow="SuperBench · {section}" {title} />
    {#if vibe.current === 'daylight'}<div class="sh-signature" data-signature><div class="sig-sky" aria-hidden="true"><Sky {phase} /></div></div>{/if}
  </div>
{/snippet}
{#snippet status()}
  {#if signedOut}
    <StatusLine items={[{ text: 'read-only' }]} />
  {:else}
    <StatusLine items={[{ text: '1–5 tabs' }, { text: 'g b benches' }, { text: 'y copy command' }]} end={[{ text: 'read-only · writing takes the lease' }]} />
  {/if}
{/snippet}
{#snippet header()}<PhoneHeader {title} eyebrow="SuperBench · {section}" {phase} />{/snippet}
{#snippet tabbar()}<PhoneTabBar label="SuperBench" items={tabs} />{/snippet}

<div class="sh-root">
  <AppShell product="superbench" {nav} {masthead} {status} phone={{ header, tabbar }} phoneQuery={PHONE_QUERY}>
    <div class="page sb-page">{@render children()}</div>
  </AppShell>
  <!-- Sign out is bench-web's own POST form; the account menu submits it. -->
  <form method="post" action="/signout" hidden bind:this={signout}></form>
</div>
