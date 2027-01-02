// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ExploreLevel, ExploreNode } from '../api/explore';
import { TONES, nodeTone, type Tone } from '../components/explore/tone';
import { explorePath, problemsPath, type Selection } from './selection';

export interface ExplorerKeyInput {
  readonly key: string;
  readonly ctrlKey: boolean;
  readonly metaKey: boolean;
  readonly altKey: boolean;
  readonly shiftKey: boolean;
  readonly repeat?: boolean;
  readonly editableTarget: boolean;
  readonly interactiveTarget: boolean;
  readonly modalOpen: boolean;
  readonly itemCount: number;
  readonly activeIndex: number;
}

export type ExplorerKeyCommand =
  | { readonly type: 'move'; readonly nextIndex: number }
  | { readonly type: 'open'; readonly index: number }
  | { readonly type: 'inspect'; readonly index: number };

/**
 * Pure keyboard dispatcher for Explorer triage (`j`/`k` move, `Enter` open, `i` inspect).
 * Ignores editable inputs, open modals, modifier chords, and interactive elements on `Enter`.
 */
export function resolveExplorerKey(input: ExplorerKeyInput): ExplorerKeyCommand | null {
  if (
    input.ctrlKey ||
    input.metaKey ||
    input.altKey ||
    input.shiftKey ||
    input.editableTarget ||
    input.modalOpen ||
    input.itemCount <= 0
  ) {
    return null;
  }

  switch (input.key) {
    case 'j': {
      const nextIndex =
        input.activeIndex < 0 ? 0 : Math.min(input.itemCount - 1, input.activeIndex + 1);
      return { type: 'move', nextIndex };
    }
    case 'k': {
      const nextIndex =
        input.activeIndex < 0 ? 0 : Math.max(0, input.activeIndex - 1);
      return { type: 'move', nextIndex };
    }
    case 'Enter': {
      if (input.interactiveTarget || input.activeIndex < 0 || input.activeIndex >= input.itemCount) {
        return null;
      }
      return { type: 'open', index: input.activeIndex };
    }
    case 'i': {
      if (input.repeat || input.activeIndex < 0 || input.activeIndex >= input.itemCount) {
        return null;
      }
      return { type: 'inspect', index: input.activeIndex };
    }
    default:
      return null;
  }
}

/** Filters Explorer nodes by an optional selected tone. */
export function filterNodesByTone(
  nodes: readonly ExploreNode[],
  activeTone: Tone | null,
): readonly ExploreNode[] {
  if (activeTone === null) return nodes;
  return nodes.filter((node) => nodeTone(node) === activeTone);
}

/** Returns distinct tones present in `nodes`, ordered by canonical severity (`TONES`). */
export function availableNodeTones(nodes: readonly ExploreNode[]): readonly Tone[] {
  const present = new Set<Tone>();
  for (const node of nodes) {
    present.add(nodeTone(node));
  }
  return TONES.filter((tone) => present.has(tone));
}

/** Counts Explorer nodes per tone for interactive legend pills. */
export function countNodesByTone(
  nodes: readonly ExploreNode[],
): Readonly<Partial<Record<Tone, number>>> {
  const counts: Partial<Record<Tone, number>> = {};
  for (const node of nodes) {
    const tone = nodeTone(node);
    counts[tone] = (counts[tone] ?? 0) + 1;
  }
  return counts;
}

export interface ExplorerKpiTargets {
  readonly toHandle: string;
  readonly handled: string;
  readonly impacts: string;
  readonly hostsDown: string;
  readonly servicesInTrouble: string;
}

/**
 * Pure drill-down destinations for the Explorer summary KPI figures, matching
 * `StatusWidget`'s semantics while preserving the active scope selection.
 */
export function explorerKpiLinks(
  selection: Selection,
  level: ExploreLevel,
): ExplorerKpiTargets {
  return {
    toHandle: explorePath(selection, { level, show: 'unhandled' }),
    handled: problemsPath(selection, { handled: true }),
    impacts: explorePath(selection, { level: 'host', show: 'problems' }),
    hostsDown: explorePath(selection, { level: 'host', state: 'DOWN' }),
    servicesInTrouble: explorePath(selection, { level: 'service', show: 'problems' }),
  };
}
