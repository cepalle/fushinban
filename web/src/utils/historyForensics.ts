// SPDX-License-Identifier: AGPL-3.0-or-later

import type { AuditEntry } from '../api/types';

export const HISTORY_RANGE_PRESETS = ['1h', '6h', '24h', '7d', '30d', ''] as const;
export type HistoryRangePreset = (typeof HISTORY_RANGE_PRESETS)[number];

export const HISTORY_STATE_VALUES = [
  '',
  'CRITICAL',
  'WARNING',
  'DOWN',
  'UNREACHABLE',
  'UNKNOWN',
  'OK',
  'UP',
] as const;
export type HistoryStateFilter = (typeof HISTORY_STATE_VALUES)[number];

export const HISTORY_STATE_TYPE_VALUES = ['', 'HARD', 'SOFT'] as const;
export type HistoryStateTypeFilter = (typeof HISTORY_STATE_TYPE_VALUES)[number];

export function isHistoryRangePreset(value: string): value is HistoryRangePreset {
  return HISTORY_RANGE_PRESETS.some((item) => item === value);
}

export function isHistoryStateFilter(value: string): value is HistoryStateFilter {
  return HISTORY_STATE_VALUES.some((item) => item === value);
}

export function isHistoryStateTypeFilter(value: string): value is HistoryStateTypeFilter {
  return HISTORY_STATE_TYPE_VALUES.some((item) => item === value);
}

/**
 * Resolves which time-range preset is active from URL `from`/`to` params.
 * Returns `null` when a custom non-preset timestamp range is active.
 */
export function resolveActiveRangePreset(from: string, to: string): HistoryRangePreset | null {
  if (to.trim() !== '') return null;
  const trimmed = from.trim();
  if (trimmed === '') return '';
  return isHistoryRangePreset(trimmed) ? trimmed : null;
}

export interface AuditDetailField {
  readonly key: string;
  readonly value: string;
}

function stringifyDetailValue(val: unknown): string {
  if (val === null) return 'null';
  if (val === undefined) return '—';
  if (typeof val === 'string') return val;
  if (typeof val === 'number' || typeof val === 'boolean') return String(val);
  try {
    return JSON.stringify(val);
  } catch {
    return '[unserializable]';
  }
}

/**
 * Extracts structured key/value pairs from an AuditEntry `details` payload
 * for readable forensics inspection without relying on raw single-line truncation.
 */
export function extractAuditDetailFields(details: AuditEntry['details']): readonly AuditDetailField[] {
  if (details === undefined || details === null) return [];
  if (typeof details === 'string') {
    const trimmed = details.trim();
    if (!trimmed) return [];
    // Attempt to parse JSON strings embedded in legacy audit records.
    if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
      try {
        const parsed: unknown = JSON.parse(trimmed);
        if (parsed !== null && typeof parsed === 'object') {
          return extractFromObjectOrArray(parsed);
        }
      } catch {
        // Keep raw string below.
      }
    }
    return [{ key: 'value', value: trimmed }];
  }
  if (typeof details === 'number' || typeof details === 'boolean') {
    return [{ key: 'value', value: String(details) }];
  }
  return extractFromObjectOrArray(details);
}

function extractFromObjectOrArray(value: object): readonly AuditDetailField[] {
  if (Array.isArray(value)) {
    return value.map((item, idx) => ({
      key: `[${idx}]`,
      value: stringifyDetailValue(item),
    }));
  }
  const entries = Object.entries(value);
  return entries.map(([key, val]) => ({
    key,
    value: stringifyDetailValue(val),
  }));
}

/** Formats AuditEntry `details` as a compact single-line summary. */
export function formatAuditDetailsSummary(details: AuditEntry['details']): string {
  if (details === undefined || details === null) return '—';
  if (typeof details === 'string') return details.trim() || '—';
  if (typeof details === 'number' || typeof details === 'boolean') return String(details);
  if (Array.isArray(details)) return details.length > 0 ? JSON.stringify(details) : '—';
  const keys = Object.keys(details);
  return keys.length > 0 ? JSON.stringify(details) : '—';
}

/** Formats AuditEntry `details` as pretty-printed 2-space indented JSON when structured. */
export function formatAuditDetailsPretty(details: AuditEntry['details']): string {
  if (details === undefined || details === null) return '';
  if (typeof details === 'string') {
    const trimmed = details.trim();
    if (!trimmed) return '';
    if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
      try {
        return JSON.stringify(JSON.parse(trimmed), null, 2);
      } catch {
        return trimmed;
      }
    }
    return trimmed;
  }
  if (typeof details === 'number' || typeof details === 'boolean') return String(details);
  try {
    return JSON.stringify(details, null, 2);
  } catch {
    return '';
  }
}

/** Filters audit log rows by optional actor and action quick filters (case-insensitive substring). */
export function filterAuditEntries(
  entries: readonly AuditEntry[],
  actorFilter: string,
  actionFilter: string,
): readonly AuditEntry[] {
  const actorNeedle = actorFilter.trim().toLowerCase();
  const actionNeedle = actionFilter.trim().toLowerCase();
  if (!actorNeedle && !actionNeedle) return entries;
  return entries.filter((entry) => {
    if (actorNeedle && !entry.actor.toLowerCase().includes(actorNeedle)) return false;
    if (actionNeedle && !entry.action.toLowerCase().includes(actionNeedle)) return false;
    return true;
  });
}

/** Collects sorted distinct actor and action values from loaded audit rows for quick-filter pickers. */
export function collectAuditFacets(entries: readonly AuditEntry[]): {
  readonly actors: readonly string[];
  readonly actions: readonly string[];
} {
  const actors = new Set<string>();
  const actions = new Set<string>();
  for (const entry of entries) {
    if (entry.actor) actors.add(entry.actor);
    if (entry.action) actions.add(entry.action);
  }
  return {
    actors: Array.from(actors).sort((a, b) => a.localeCompare(b)),
    actions: Array.from(actions).sort((a, b) => a.localeCompare(b)),
  };
}
