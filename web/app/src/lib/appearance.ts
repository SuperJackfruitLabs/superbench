// The viewer's vibe, kept in this browser's localStorage (never a cookie:
// bench-web sets only its own). Daylight is the default, as in every suite
// app (vibekit's DEFAULT_APPEARANCE); a stored choice, Console included, is
// kept. SuperBench wears its cyan product accent unless the viewer picks
// another.
import { accentFor, DEFAULT_APPEARANCE, htmlAttributes, parseAppearance, phaseAt, serializeAppearance, type Appearance, type Phase } from '@superjackfruitlabs/vibekit-ui/appearance';

export const PRODUCT = 'superbench' as const;
const KEY = 'superbench.appearance';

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
    return raw ? parseAppearance(raw) : { ...DEFAULT_APPEARANCE, accents: {} };
  } catch {
    return { ...DEFAULT_APPEARANCE, accents: {} };
  }
}

export function saveAppearance(a: Appearance) {
  try {
    storage()?.setItem(KEY, serializeAppearance(a));
  } catch {
    // Not kept: private windows and blocked storage still show the choice.
  }
}

/** SuperBench's accent: the viewer's pick, else its product colour, cyan. */
export const accent = (a: Appearance) => {
  const choice = accentFor(a, PRODUCT);
  return choice === 'product' ? 'cyan' : choice;
};

export const phaseNow = (): Phase => phaseAt(new Date());

export function attributes(a: Appearance, phase: Phase = phaseNow()) {
  const dark = typeof matchMedia === 'function' && matchMedia('(prefers-color-scheme: dark)').matches;
  return { ...htmlAttributes(a, phase, PRODUCT, dark), 'data-accent': accent(a) };
}

export function applyAppearance(a: Appearance, root: HTMLElement = document.documentElement) {
  for (const [name, value] of Object.entries(attributes(a))) root.setAttribute(name, value);
}
