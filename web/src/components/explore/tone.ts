// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ExploreNode } from '../../api/explore';
import { type Message, msg } from '../../i18n/i18n';

/** How an element is doing, whatever its level: what a colour, a sign and a word say together. */
export type Tone = 'critical' | 'warning' | 'unknown' | 'impacted' | 'handled' | 'pending' | 'ok';

export const TONES = ['critical', 'warning', 'unknown', 'impacted', 'handled', 'pending', 'ok'] as const satisfies readonly Tone[];

interface ToneStyle {
  readonly label: Message;
  /** Tells tones apart without their colour. */
  readonly sign: string;
  readonly fill: string;
  readonly border: string;
  readonly text: string;
}

export const TONE_STYLES: Readonly<Record<Tone, ToneStyle>> = {
  critical: {
    label: msg('Critical'),
    sign: '✕',
    fill: 'bg-rose-600 text-white',
    border: 'border-rose-500/50',
    text: 'text-rose-800 dark:text-rose-400',
  },
  warning: {
    label: msg('Warning'),
    sign: '!',
    fill: 'bg-amber-400 text-amber-950',
    border: 'border-amber-500/50',
    text: 'text-amber-800 dark:text-amber-400',
  },
  unknown: {
    label: msg('Unknown'),
    sign: '?',
    fill: 'bg-violet-500 text-white',
    border: 'border-violet-500/50',
    text: 'text-violet-700 dark:text-violet-400',
  },
  impacted: {
    label: msg('Suffers from another problem'),
    sign: '↓',
    fill: 'bg-rose-200 text-rose-900 dark:bg-rose-950 dark:text-rose-300',
    border: 'border-rose-500/30',
    text: 'text-rose-800 dark:text-rose-400',
  },
  handled: {
    label: msg('Handled'),
    sign: '–',
    fill: 'bg-sky-600 text-white',
    border: 'border-sky-500/50',
    text: 'text-sky-700 dark:text-sky-400',
  },
  pending: {
    label: msg('Pending'),
    sign: '…',
    fill: 'bg-slate-400 text-slate-950',
    border: 'border-slate-400/50',
    text: 'text-slate-600 dark:text-slate-400',
  },
  ok: {
    label: msg('All well'),
    sign: '',
    fill: 'bg-emerald-600/80 text-white dark:bg-emerald-700/80',
    border: 'border-slate-200 dark:border-slate-800',
    text: 'text-emerald-800 dark:text-emerald-400',
  },
};

/**
 * The tone of a group, by the worst thing nobody handles in it. One that only suffers from what
 * failed elsewhere is told apart: there is nothing to repair in it.
 */
export function nodeTone(node: ExploreNode): Tone {
  if (node.unhandled === 0 && node.impacts > 0) return 'impacted';
  if (node.unhandled_critical > 0) return 'critical';
  if (node.unhandled_warning > 0) return 'warning';
  if (node.weather === 'pending') return 'pending';
  if (node.handled_problems > 0) return 'handled';
  return node.services_unknown > 0 ? 'unknown' : 'ok';
}

/** The tone of one host or service. */
export function stateTone(state: string, handled = false): Tone {
  switch (state.toUpperCase()) {
    case 'UP':
    case 'OK':
      return 'ok';
    case 'PENDING':
      return 'pending';
    case 'WARNING':
      return handled ? 'handled' : 'warning';
    case 'UNKNOWN':
      return handled ? 'handled' : 'unknown';
    default:
      return handled ? 'handled' : 'critical';
  }
}

export interface ToneCount {
  readonly tone: Tone;
  readonly count: number;
}

/** The parts of the bar of a group, the worst first. What is well closes it. */
export function toneCounts(node: ExploreNode): readonly ToneCount[] {
  const counts: Record<Tone, number> = {
    critical: node.hosts_down + node.services_critical,
    warning: node.services_warning,
    unknown: node.services_unknown,
    impacted: 0,
    handled: 0,
    pending: node.hosts_pending + node.services_pending,
    ok: node.hosts_up + node.services_ok,
  };
  return TONES.flatMap((tone) => (counts[tone] > 0 ? [{ tone, count: counts[tone] }] : []));
}

/**
 * The widths of the parts of a bar, in percent. One problem among a hundred thousand services
 * still shows: a part is never thinner than `least`, and the widest pays for the others.
 */
export function barWidths(parts: readonly ToneCount[], least = 2): readonly number[] {
  const total = parts.reduce((sum, part) => sum + part.count, 0);
  if (total === 0) return [];
  const widths = parts.map((part) => Math.max((part.count / total) * 100, least));
  const excess = widths.reduce((sum, width) => sum + width, 0) - 100;
  const widest = widths.indexOf(Math.max(...widths));
  return widths.map((width, i) => (i === widest ? width - excess : width));
}
