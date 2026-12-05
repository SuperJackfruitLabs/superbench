import { expect, test, vi } from 'vitest';
import { flushSync } from 'svelte';
import App from '../App.svelte';
import { render, serve } from './fixtures';

// The appearance picker lays out five vibe cards and the accent preview side
// by side: vibekit's default 560px dialog crushed them (the distortion). It
// sits in the wide sectioned dialog, as in SuperPipeline.
test('TestAppearanceDialogIsWide', async () => {
  serve({ me: () => [200, { principal: 'ada' }] });
  history.replaceState(null, '', '/');
  render(App, {});
  const open = await vi.waitFor(() => {
    const b = [...document.querySelectorAll('button')].find((x) => x.textContent?.trim() === 'Appearance' || x.getAttribute('aria-label') === 'Appearance');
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
  expect(dialog.classList.contains('vk-dialog--sectioned')).toBe(true);
  expect(dialog.style.getPropertyValue('--_w')).toBe('1000px');
  expect(dialog.querySelector('.vk-appearancepicker')).not.toBeNull();
});
