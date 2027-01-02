// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ExploreLevel, ExploreShow, ExploreSort } from '../api/explore';
import { type Message, msg } from '../i18n/i18n';
import { deepestField, levelBelow, levelsWithin, type Selection } from './selection';

/** How finely the explorer draws: small squares, cards, or lines with every figure. */
export const EXPLORE_VIEWS = ['mosaic', 'tiles', 'table'] as const;
export type ExploreView = (typeof EXPLORE_VIEWS)[number];

/** How many elements one page holds, by how much room each of them takes. */
export const PAGE_SIZES: Readonly<Record<ExploreView, number>> = { mosaic: 500, tiles: 60, table: 100 };

export const EXPLORE_SHOWS = ['all', 'problems', 'unhandled'] as const satisfies readonly ExploreShow[];
export const SHOW_LABELS: Readonly<Record<ExploreShow, Message>> = {
  all: msg('Everything'),
  problems: msg('With problems'),
  unhandled: msg('To handle'),
};

export const EXPLORE_SORTS = ['severity', 'problems', 'size', 'name'] as const satisfies readonly ExploreSort[];
export const SORT_LABELS: Readonly<Record<ExploreSort, Message>> = {
  severity: msg('Worst first'),
  problems: msg('Most problems first'),
  size: msg('Largest first'),
  name: msg('By name'),
};

const LEVELS: readonly ExploreLevel[] = levelsWithin({});

export function isExploreView(value: string): value is ExploreView {
  return EXPLORE_VIEWS.some((view) => view === value);
}

/** The level the address asks for, or the one worth a look in this selection. */
export function resolveLevel(asked: string, selection: Selection, severalRealms: boolean): ExploreLevel {
  const level = LEVELS.find((known) => known === asked);
  if (level) return level;
  const deepest = deepestField(selection);
  if (deepest) return levelBelow(deepest, selection);
  // One realm is the whole installation: nothing to choose from.
  return severalRealms ? 'realm' : 'hostgroup';
}

/** Hundreds of hosts read best as squares, services as lines, groups as cards. */
export function resolveView(asked: string, level: ExploreLevel): ExploreView {
  if (isExploreView(asked)) return asked;
  if (level === 'host') return 'mosaic';
  return level === 'service' ? 'table' : 'tiles';
}

/** Whether an element of a level holds others, and can be entered. */
export function isGroupLevel(level: ExploreLevel): boolean {
  return level !== 'host' && level !== 'service';
}
