// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ObjectType } from '../api/types';

export interface TriageKeyInput {
  readonly key: string;
  readonly ctrlKey: boolean;
  readonly metaKey: boolean;
  readonly altKey: boolean;
  readonly shiftKey: boolean;
  readonly repeat?: boolean;
  readonly typingTarget: boolean;
  readonly interactiveTarget: boolean;
  readonly modalOpen: boolean;
  readonly itemCount: number;
  readonly activeIndex: number;
  readonly canOperate: boolean;
}

export type TriageCommand =
  | { readonly type: 'move'; readonly nextIndex: number }
  | { readonly type: 'inspect'; readonly index: number }
  | { readonly type: 'ack'; readonly index: number }
  | { readonly type: 'snooze'; readonly index: number }
  | { readonly type: 'downtime'; readonly index: number }
  | { readonly type: 'recheck'; readonly index: number }
  | { readonly type: 'toggle_select'; readonly index: number };

/**
 * Pure keyboard dispatcher for incident triage lists (`j`/`k`/`Enter`/`a`/`s`/`d`/`r`/`Space`).
 * Respects typing targets, open modals, interactive targets (for Enter/Space), and operator RBAC.
 */
export function resolveTriageKey(input: TriageKeyInput): TriageCommand | null {
  if (
    input.ctrlKey ||
    input.metaKey ||
    input.altKey ||
    input.typingTarget ||
    input.modalOpen ||
    input.itemCount <= 0
  ) {
    return null;
  }

  if (input.shiftKey) return null;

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
      return { type: 'inspect', index: input.activeIndex };
    }
    case ' ': {
      if (
        !input.canOperate ||
        input.interactiveTarget ||
        input.activeIndex < 0 ||
        input.activeIndex >= input.itemCount
      ) {
        return null;
      }
      return { type: 'toggle_select', index: input.activeIndex };
    }
    case 'a': {
      if (input.repeat || !input.canOperate || input.activeIndex < 0 || input.activeIndex >= input.itemCount) {
        return null;
      }
      return { type: 'ack', index: input.activeIndex };
    }
    case 's': {
      if (input.repeat || !input.canOperate || input.activeIndex < 0 || input.activeIndex >= input.itemCount) {
        return null;
      }
      return { type: 'snooze', index: input.activeIndex };
    }
    case 'd': {
      if (input.repeat || !input.canOperate || input.activeIndex < 0 || input.activeIndex >= input.itemCount) {
        return null;
      }
      return { type: 'downtime', index: input.activeIndex };
    }
    case 'r': {
      if (input.repeat || !input.canOperate || input.activeIndex < 0 || input.activeIndex >= input.itemCount) {
        return null;
      }
      return { type: 'recheck', index: input.activeIndex };
    }
    default:
      return null;
  }
}

/** Keeps an active highlight index inside `[0, itemCount - 1]`, or `-1` when inactive/empty. */
export function clampActiveIndex(activeIndex: number, itemCount: number): number {
  if (itemCount <= 0 || activeIndex < 0) return -1;
  return Math.min(activeIndex, itemCount - 1);
}

/** Resolves a stable highlighted item key back to its current position, or `-1` if gone. */
export function resolveActiveIndexByKey(
  activeKey: string | null,
  itemKeys: readonly string[],
): number {
  if (activeKey === null || itemKeys.length === 0) return -1;
  return itemKeys.indexOf(activeKey);
}

export type StateAgeHeat = 'fresh' | 'recent' | 'chronic';

const FRESH_THRESHOLD_MS = 15 * 60_000;
const CHRONIC_THRESHOLD_MS = 24 * 60 * 60_000;

/**
 * Classifies how fresh or chronic a state duration is relative to `nowMs`:
 * - `fresh`: under 15 minutes (active outbreak)
 * - `recent`: 15 minutes to under 24 hours
 * - `chronic`: 24 hours or longer
 */
export function classifyStateAgeHeat(
  since: string | number | null | undefined,
  nowMs: number,
): StateAgeHeat | null {
  if (since === null || since === undefined || since === '') return null;
  const ms = typeof since === 'number' ? since : Date.parse(since);
  if (!Number.isFinite(ms) || ms <= 0 || !Number.isFinite(nowMs)) return null;
  const elapsed = Math.max(0, nowMs - ms);
  if (elapsed < FRESH_THRESHOLD_MS) return 'fresh';
  if (elapsed >= CHRONIC_THRESHOLD_MS) return 'chronic';
  return 'recent';
}

export type ProblemUrgencyTone = 'handled' | 'critical' | 'warning' | 'unknown';

/** Classifies a problem card's urgency tier for crisp visual hierarchy. */
export function classifyProblemUrgency(problem: {
  readonly state: string;
  readonly acknowledged: boolean;
  readonly in_downtime: boolean;
}): ProblemUrgencyTone {
  if (problem.acknowledged || problem.in_downtime) return 'handled';
  const upper = problem.state.toUpperCase();
  if (upper === 'CRITICAL' || upper === 'DOWN') return 'critical';
  if (upper === 'WARNING') return 'warning';
  return 'unknown';
}

export interface ObjectTargetRef {
  readonly object_type: ObjectType;
  readonly host_name: string;
  readonly service_desc?: string;
}

/** Deduplicates bulk command targets by `(object_type, host_name, service_desc)` preserving order. */
export function dedupeObjectTargets<T extends ObjectTargetRef>(items: readonly T[]): readonly T[] {
  const seen = new Set<string>();
  const unique: T[] = [];
  for (const item of items) {
    const key = `${item.object_type}:${item.host_name}/${item.service_desc ?? ''}`;
    if (seen.has(key)) continue;
    seen.add(key);
    unique.push(item);
  }
  return unique;
}

export interface SnoozePreset {
  readonly id: '30m' | '2h' | '8h';
  readonly label: '30m' | '2h' | '8h';
  readonly durationMs: number;
}

export const SNOOZE_PRESETS: readonly SnoozePreset[] = [
  { id: '30m', label: '30m', durationMs: 30 * 60_000 },
  { id: '2h', label: '2h', durationMs: 2 * 60 * 60_000 },
  { id: '8h', label: '8h', durationMs: 8 * 60 * 60_000 },
];

export interface SnoozeTarget {
  readonly objectType: ObjectType;
  readonly hostName: string;
  readonly serviceDesc?: string;
}

/** Pure builder for typed expiring-acknowledge payloads used by 1-click Quick-Snooze. */
export function buildSnoozeAckPayload(
  target: SnoozeTarget,
  preset: SnoozePreset,
  nowMs: number,
): {
  readonly object_type: ObjectType;
  readonly host_name: string;
  readonly service_desc?: string;
  readonly comment: string;
  readonly sticky: boolean;
  readonly persistent: boolean;
  readonly notify: boolean;
  readonly expire_time: string;
} {
  return {
    object_type: target.objectType,
    host_name: target.hostName,
    ...(target.serviceDesc ? { service_desc: target.serviceDesc } : {}),
    comment: `Snoozed for ${preset.label} via quick-snooze`,
    sticky: true,
    persistent: false,
    notify: false,
    expire_time: new Date(nowMs + preset.durationMs).toISOString(),
  };
}

/** Pure builder for problem-group quick-snooze downtime commands (`30m` / `2h` / `8h`). */
export function buildSnoozeDowntimePayload(
  preset: SnoozePreset,
  nowMs: number,
): {
  readonly action: 'downtime';
  readonly comment: string;
  readonly start_time: string;
  readonly end_time: string;
} {
  return {
    action: 'downtime',
    comment: `Snoozed for ${preset.label} via quick-snooze`,
    start_time: new Date(nowMs).toISOString(),
    end_time: new Date(nowMs + preset.durationMs).toISOString(),
  };
}
