// Timeline rows in words (spec sections 0 and 4).
import type { TimelineItem } from './api';
import { short } from './format';

export type Category = 'checkpoints' | 'handoffs' | 'setup' | 'runs' | 'bench';

export function category(i: TimelineItem): Category {
  if (i.source === 'setup' || i.kind === 'setup_completed') return 'setup';
  if (i.source === 'run') return 'runs';
  if (i.kind?.startsWith('checkpoint_')) return 'checkpoints';
  if (i.kind && ['leased', 'lease_renewed', 'released', 'stop_requested'].includes(i.kind)) return 'handoffs';
  return 'bench';
}

const REASONS: Record<string, string> = {
  unmerged: 'unmerged work', checkpoint_unconfirmed: 'the last checkpoint is not confirmed', workspace_unreadable: 'the workspace cannot be read',
  mirror_unavailable: 'the mirror is unavailable', other: 'another reason',
};

const outcome = (i: TimelineItem) => (i.outcome === 'known' && i.exit_code !== undefined ? `exit ${i.exit_code}` : 'outcome unknown');

export function describe(i: TimelineItem): string {
  const who = i.holder ?? 'Someone';
  switch (i.source === 'history' ? i.kind : i.source) {
    case 'run': return `Run · ${outcome(i)}`;
    case 'setup': return `Setup · ${outcome(i)}`;
    case 'history_started': return 'History starts here';
    case 'created': return 'Bench created';
    case 'recovered': return `Bench recovered${i.detail?.commit ? ` at ${short(i.detail.commit)}` : ''}`;
    case 'setup_completed': return 'Setup completed';
    case 'ready': return 'Ready';
    case 'archived': return 'Archived';
    case 'reclaimed': return 'Reclaimed';
    case 'reaped': return 'Reaped';
    case 'phase_changed': return `Phase ${i.detail?.from ?? '?'} → ${i.detail?.to ?? '?'}`;
    case 'leased': return `${who} took the lease`;
    case 'lease_renewed': return `${who} renewed the lease`;
    case 'released': return `${who} released the lease`;
    case 'stop_requested': return 'Stop requested';
    case 'checkpoint_recorded': return 'Checkpoint recorded';
    case 'checkpoint_confirmed': return `Checkpoint confirmed${i.detail?.commit ? ` · ${short(i.detail.commit)}` : ''}`;
    case 'archive_refused': return `Automatic archive refused: ${REASONS[i.detail?.reason ?? 'other'] ?? 'another reason'}`;
  }
  return i.kind ?? i.source;
}

export const members = (i: TimelineItem) => (i.detail?.members ?? []).map((m) => `${m.name} ${short(m.commit)}`).join(', ');
