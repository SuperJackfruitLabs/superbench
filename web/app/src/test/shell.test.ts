import { flushSync } from 'svelte';
import { DEFAULT_APPEARANCE, serializeAppearance } from '@superjackfruitlabs/vibekit-ui/appearance';
import { expect, test, vi } from 'vitest';
import App from '../App.svelte';
import { loadAppearance } from '../lib/appearance';
import { BENCH, item, now, ok, render, serve } from './fixtures';
import { media } from './setup';

const button = (name: string) =>
  [...document.querySelectorAll('button, [role="menuitem"], [role="menuitemcheckbox"]')].find(
    (b) => b.textContent?.trim() === name || b.getAttribute('aria-label') === name,
  ) as HTMLElement | undefined;

async function app() {
  serve({ me: () => [200, { principal: 'ada' }], benches: () => ok('inventory', { items: [item('b1')], complete: true }) });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.querySelector('.vk-appshell')).not.toBeNull());
  return page;
}

test('TestShellRailHasBenchesOnly', async () => {
  const page = await app();
  const nav = page.querySelector('.vk-appshell__nav')!;
  const links = [...nav.querySelectorAll('a')].map((a) => a.textContent?.trim() ?? '');
  expect(links.some((t) => t.includes('Benches'))).toBe(true);
  expect(nav.textContent).not.toContain('Hosts');
  expect(nav.querySelector('.brandmark')).not.toBeNull();
  // The keys sit in the shell's status line.
  expect(page.querySelector('.vk-appshell__status')?.textContent).toContain('g b benches');
});

test('TestAccountMenu', async () => {
  await app();
  await vi.waitFor(() => expect(document.querySelector('.vk-appnav')?.textContent).toContain('AD'));
  const trigger = [...document.querySelectorAll('.vk-appshell__nav button')].find((b) => b.getAttribute('aria-haspopup') === 'menu') as HTMLElement;
  expect(trigger).toBeTruthy();
  // bits-ui opens a menu on pointerdown (a mouse) or Enter.
  trigger.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, cancelable: true, button: 0, pointerType: 'mouse' }));
  flushSync();
  if (!document.querySelector('[role="menu"]')) {
    trigger.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();
  }
  await vi.waitFor(() => expect(document.querySelector('[role="menu"]')).not.toBeNull());
  const menu = document.querySelector('[role="menu"]')!;
  expect(menu.textContent).toContain('ada');
  expect(menu.textContent).toContain('Dark theme');
  expect(menu.textContent).toContain('Appearance…');
  expect(menu.textContent).toContain('Sign out');
  // Sign out is bench-web's POST form; the menu submits it.
  const form = document.querySelector<HTMLFormElement>('form[action="/signout"]')!;
  expect(form.getAttribute('method')).toBe('post');
  const submit = vi.spyOn(HTMLFormElement.prototype, 'submit').mockImplementation(() => undefined);
  button('Sign out')!.click();
  flushSync();
  expect(submit).toHaveBeenCalledTimes(1);
  submit.mockRestore();
});

test('TestAppearanceOpensThePicker', async () => {
  await app();
  const open = await vi.waitFor(() => {
    const b = button('Appearance');
    if (!b) throw new Error('no Appearance button yet');
    return b;
  });
  open.click();
  flushSync();
  const dialog = await vi.waitFor(() => {
    const d = document.querySelector<HTMLElement>('[role="dialog"]');
    if (!d) throw new Error('no dialog yet');
    return d;
  });
  expect(dialog.querySelector('.vk-appearancepicker')).not.toBeNull();
  expect(dialog.classList.contains('vk-dialog--sectioned')).toBe(true);
  expect(dialog.textContent).toContain('saved in this browser');
  const done = [...dialog.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Done')!;
  expect(done).toBeTruthy();
  done.click();
  flushSync();
  await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')).toBeNull());
});

test('TestDefaultAppearanceIsDaylight', () => {
  localStorage.removeItem('superbench.appearance');
  expect(loadAppearance()).toEqual(DEFAULT_APPEARANCE);
  // A viewer who chose Console keeps Console.
  localStorage.setItem('superbench.appearance', serializeAppearance({ vibe: 'console', theme: 'dark', timeStrength: 'off', useLocation: false, accents: {} }));
  expect(loadAppearance().vibe).toBe('console');
  expect(loadAppearance().theme).toBe('dark');
  localStorage.removeItem('superbench.appearance');
});

// Signed out (a 401 on a read): the signed-out frame, with no destinations
// and the account "not signed in", pointing at bench-web's sign-in page.
test('TestSignedOutFrame', async () => {
  serve({ me: () => [401, { reauth: '/signin?return=%2F' }], benches: () => [401, { reauth: '/signin?return=%2F' }] });
  history.replaceState(null, '', '/');
  const page = render(App, {});
  await vi.waitFor(() => expect(page.querySelector('.vk-appnav__account')?.getAttribute('aria-label')).toBe('Account: not signed in'));
  expect(page.querySelector('.vk-appnav__account')?.getAttribute('href')).toBe('/signin');
  expect(page.querySelectorAll('.vk-appnav__item')).toHaveLength(0);
  expect(page.querySelector('h1')?.textContent).toBe('Sign in to SuperBench');
  expect([...page.querySelectorAll('a')].some((a) => a.getAttribute('href') === '/signin?return=%2F')).toBe(true);
});

// Phone width: the rail becomes vibekit's PhoneHeader and PhoneTabBar (with
// You, the account menu), and the bench list becomes cards.
test('TestPhoneWidthUsesThePhoneFrame', async () => {
  media.phone = true;
  try {
    const page = await app();
    await vi.waitFor(() => expect(page.querySelector('.vk-datatable__cards')).not.toBeNull());
    expect(page.querySelector('.vk-appshell--phone')).not.toBeNull();
    expect(page.querySelector('.vk-appnav')).toBeNull();
    expect(page.querySelector('.vk-phonetabbar')?.textContent).toContain('Benches');
    expect(page.querySelector('.vk-phonetabbar')?.textContent).toContain('You');
    expect(page.querySelector('.vk-datatable__table')).toBeNull();
    // One h1: the phone header's, naming the page.
    expect([...document.querySelectorAll('h1')].map((h) => h.textContent?.trim())).toEqual(['Benches']);
  } finally {
    media.phone = false;
  }
});

// Every page has one h1 at phone width: a bench (its key) and the no-access page.
test('TestPhoneWidthHasOneHeading', async () => {
  media.phone = true;
  try {
    serve({
      me: () => [200, { principal: 'ada' }],
      benches: () => ok('inventory', { items: [item('b1')], complete: true }),
      'k/b1/now': () => ok('now', now('b1')),
      'k/b1/changes': () => ok('diff', { key: 'b1', bench_id: BENCH, compare: 'worktree_base', complete: true, files: [] }),
    });
    history.replaceState(null, '', '/k/b1/changes');
    const page = render(App, {});
    await vi.waitFor(() => expect(page.querySelector('.vk-factlist')).not.toBeNull());
    expect([...document.querySelectorAll('h1')].map((h) => h.textContent?.trim())).toEqual(['b1']);

    history.replaceState(null, '', '/k/gone/changes');
    dispatchEvent(new PopStateEvent('popstate'));
    await vi.waitFor(() => expect(page.querySelector('[data-command]')).not.toBeNull());
    expect([...document.querySelectorAll('h1')].map((h) => h.textContent?.trim())).toEqual(["You can't see this bench"]);
  } finally {
    media.phone = false;
  }
});
