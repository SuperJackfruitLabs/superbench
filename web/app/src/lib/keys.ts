// Keyboard (spec section 8): 1–5 pick a bench tab, g then b opens the bench
// list, y copies the command the page shows. Keys typed into a field, or
// with a modifier, are the field's.
export interface KeyActions {
  tab(n: number): void;
  benches(): void;
  copy(): void;
}

/** A dialog (Appearance) is open: its keys are its own. */
export const dialogOpen = (root: ParentNode = document) =>
  root.querySelector('[role="dialog"], [role="alertdialog"], dialog[open], [aria-modal="true"]') !== null;

export function keyHandler(actions: KeyActions, now = () => Date.now(), blocked = () => dialogOpen()) {
  let g: number | null = null;
  return (e: KeyboardEvent) => {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || blocked()) return;
    const t = e.target as HTMLElement | null;
    if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName ?? ''))) return;
    if (e.key === 'g') {
      g = now();
      return;
    }
    const after = g !== null && now() - g < 1500;
    g = null;
    if (e.key === 'b' && after) {
      e.preventDefault();
      actions.benches();
    } else if (/^[1-5]$/.test(e.key)) {
      e.preventDefault();
      actions.tab(Number(e.key));
    } else if (e.key === 'y') {
      e.preventDefault();
      actions.copy();
    }
  };
}

/** The command the page shows ([data-command]), if any. */
export function shownCommand(root: ParentNode = document): string {
  return root.querySelector('[data-command]')?.textContent?.trim() ?? '';
}

export async function copyShown(root: ParentNode = document): Promise<string> {
  const command = shownCommand(root);
  if (command) await navigator.clipboard?.writeText(command).catch(() => undefined);
  return command;
}
