// The viewer's vibe, kept in this browser's localStorage (never a cookie:
// bench-web sets only its own). Console is the default; SuperBench wears its
// product accent unless the viewer picks another.
import { defaultTimeStrength, htmlAttributes, parseAppearance, phaseAt, serializeAppearance, type Appearance } from '@superjackfruitlabs/vibekit-ui/appearance';

export const PRODUCT = 'superbench' as const;
const KEY = 'superbench.appearance';

export const CONSOLE: Appearance = { vibe: 'console', theme: 'dark', timeStrength: defaultTimeStrength('console'), useLocation: false, accents: {} };

function storage(): Storage | null {
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

export function loadAppearance(): Appearance {
  try {
    const raw = storage()?.getItem(KEY);
    return raw ? parseAppearance(raw) : CONSOLE;
  } catch {
    return CONSOLE;
  }
}

export function saveAppearance(a: Appearance) {
  try {
    storage()?.setItem(KEY, serializeAppearance(a));
  } catch {
    // Not kept: private windows and blocked storage still show the choice.
  }
}

export function attributes(a: Appearance) {
  const dark = typeof matchMedia === 'function' && matchMedia('(prefers-color-scheme: dark)').matches;
  return htmlAttributes(a, phaseAt(new Date()), PRODUCT, dark);
}

export function applyAppearance(a: Appearance, root: HTMLElement = document.documentElement) {
  for (const [name, value] of Object.entries(attributes(a))) root.setAttribute(name, value);
}
