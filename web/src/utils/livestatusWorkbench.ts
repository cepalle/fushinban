// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import type { LivestatusCell } from '../api/types';
import { inspectObject, type InspectTarget } from '../components/inspector/inspectTarget';
import { csvEscapeCell } from './bulkActions';
import { assertNever } from './assertNever';

export const LQL_HISTORY_STORAGE_KEY = 'fushinban_lql_history';
export const MAX_LQL_HISTORY = 15;

export interface LqlTableSchema {
  readonly table: string;
  readonly columns: readonly string[];
  readonly snippets: readonly string[];
}

export const LQL_SCHEMA_TABLES: readonly LqlTableSchema[] = [
  {
    table: 'hosts',
    columns: [
      'name',
      'alias',
      'address',
      'state',
      'state_name',
      'state_type',
      'realm',
      'effective_business_impact',
      'is_problem',
      'is_impact',
      'acknowledged',
      'in_downtime',
      'flapping',
      'output',
      'last_check',
    ],
    snippets: [
      'Filter: is_problem = 1',
      'Filter: state != 0',
      'Filter: acknowledged = 0',
      'Filter: in_downtime = 0',
      'Filter: effective_business_impact >= 4',
      'Stats: state = 0',
      'Stats: state = 1',
      'Limit: 50',
    ],
  },
  {
    table: 'services',
    columns: [
      'host_name',
      'description',
      'state',
      'state_name',
      'state_type',
      'realm',
      'bp_rule',
      'effective_business_impact',
      'is_problem',
      'is_impact',
      'acknowledged',
      'in_downtime',
      'output',
      'last_check',
    ],
    snippets: [
      'Filter: state != 0',
      'Filter: state = 2',
      'Filter: is_problem = 1',
      'Filter: acknowledged = 0',
      'Filter: bp_rule != ',
      'Stats: state = 0',
      'Stats: state = 1',
      'Stats: state = 2',
      'Limit: 100',
    ],
  },
  {
    table: 'hostgroups',
    columns: ['name', 'alias', 'members', 'num_hosts', 'num_hosts_up', 'num_hosts_down'],
    snippets: ['Filter: num_hosts_down > 0', 'Limit: 50'],
  },
  {
    table: 'servicegroups',
    columns: [
      'name',
      'alias',
      'members',
      'num_services',
      'num_services_ok',
      'num_services_warn',
      'num_services_crit',
    ],
    snippets: ['Filter: num_services_crit > 0', 'Limit: 50'],
  },
  {
    table: 'contacts',
    columns: ['name', 'alias', 'email', 'host_notification_period', 'service_notification_period'],
    snippets: ['Filter: email != ', 'Limit: 50'],
  },
  {
    table: 'downtimes',
    columns: ['id', 'host_name', 'service_description', 'author', 'comment', 'start_time', 'end_time', 'active'],
    snippets: ['Filter: active = 1', 'Limit: 50'],
  },
  {
    table: 'comments',
    columns: ['id', 'host_name', 'service_description', 'author', 'comment', 'persistent', 'entry_time'],
    snippets: ['Filter: persistent = 1', 'Limit: 50'],
  },
  {
    table: 'status',
    columns: [
      'program_version',
      'num_hosts',
      'num_services',
      'enable_notifications',
      'execute_host_checks',
      'execute_service_checks',
    ],
    snippets: [],
  },
];

export type LqlInsertMode = 'replace_get' | 'append_column' | 'append_line';

/**
 * Pure editor helper inserting a table `GET`, column name, or `Filter:`/`Stats:` line into an LQL query.
 */
export function insertLqlSnippet(
  currentQuery: string,
  snippet: string,
  mode: LqlInsertMode,
): string {
  const normalized = currentQuery.replace(/\r\n/g, '\n');
  const lines = normalized.split('\n');

  switch (mode) {
    case 'replace_get': {
      const nextGet = `GET ${snippet}`;
      const idx = lines.findIndex((line) => /^\s*GET\s+/i.test(line));
      if (idx >= 0) {
        const updated = [...lines];
        updated[idx] = nextGet;
        return updated.join('\n');
      }
      const trimmed = normalized.trim();
      return trimmed ? `${nextGet}\n${trimmed}` : nextGet;
    }
    case 'append_column': {
      const col = snippet.trim();
      if (!col) return currentQuery;
      const idx = lines.findIndex((line) => /^\s*Columns:/i.test(line));
      if (idx >= 0) {
        const existingLine = lines[idx] ?? '';
        const existingCols = existingLine
          .replace(/^\s*Columns:\s*/i, '')
          .trim()
          .split(/\s+/)
          .filter(Boolean);
        if (existingCols.includes(col)) return currentQuery;
        const updated = [...lines];
        updated[idx] = `Columns: ${[...existingCols, col].join(' ')}`;
        return updated.join('\n');
      }
      const trimmed = normalized.trimEnd();
      return trimmed ? `${trimmed}\nColumns: ${col}` : `Columns: ${col}`;
    }
    case 'append_line': {
      const clean = snippet.trim();
      if (!clean) return currentQuery;
      const trimmed = normalized.trimEnd();
      return trimmed ? `${trimmed}\n${clean}` : clean;
    }
    default:
      return assertNever(mode, 'LqlInsertMode');
  }
}

/** Detects the active LQL table name from `GET <table>` (defaults to `hosts`). */
export function detectLqlTable(query: string): string {
  const match = query.match(/^\s*GET\s+([a-z_]+)/im);
  return match?.[1]?.toLowerCase() ?? 'hosts';
}

const LivestatusHistoryEntrySchema = z.object({
  id: z.string(),
  query: z.string(),
  ranAt: z.string(),
  count: z.number(),
  durationMs: z.number(),
});

const LivestatusHistoryListSchema = z.array(LivestatusHistoryEntrySchema);

export type LivestatusHistoryEntry = z.infer<typeof LivestatusHistoryEntrySchema>;

/** Safely parses persisted LQL query history JSON without unchecked casts. */
export function parseLqlHistoryJson(raw: string | null): LivestatusHistoryEntry[] {
  if (!raw) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    const result = LivestatusHistoryListSchema.safeParse(parsed);
    if (!result.success) return [];
    return result.data.slice(0, MAX_LQL_HISTORY);
  } catch {
    return [];
  }
}

/** Prepends a new run to query history, deduplicating identical trimmed queries and capping to 15. */
export function pushLqlHistory(
  history: readonly LivestatusHistoryEntry[],
  entry: LivestatusHistoryEntry,
): LivestatusHistoryEntry[] {
  const norm = entry.query.trim();
  if (!norm) return [...history];
  const rest = history.filter((item) => item.query.trim() !== norm);
  return [{ ...entry, query: norm }, ...rest].slice(0, MAX_LQL_HISTORY);
}

export function formatLivestatusCell(cell: LivestatusCell | undefined): string {
  if (cell === null || cell === undefined) return '—';
  if (Array.isArray(cell)) {
    return cell.length === 0 ? '[]' : cell.map((v) => (v === null ? 'null' : String(v))).join(', ');
  }
  return String(cell);
}

export interface LivestatusSortState {
  readonly columnIndex: number;
  readonly direction: 'asc' | 'desc';
}

export function toggleLivestatusSort(
  current: LivestatusSortState | null,
  columnIndex: number,
): LivestatusSortState | null {
  if (!current || current.columnIndex !== columnIndex) {
    return { columnIndex, direction: 'asc' };
  }
  if (current.direction === 'asc') {
    return { columnIndex, direction: 'desc' };
  }
  return null;
}

function compareCells(a: LivestatusCell | undefined, b: LivestatusCell | undefined): number {
  const aEmpty = a === null || a === undefined;
  const bEmpty = b === null || b === undefined;
  if (aEmpty && bEmpty) return 0;
  if (aEmpty) return 1;
  if (bEmpty) return -1;
  if (typeof a === 'number' && typeof b === 'number') {
    return a - b;
  }
  if (typeof a === 'boolean' && typeof b === 'boolean') {
    return Number(a) - Number(b);
  }
  return formatLivestatusCell(a).localeCompare(formatLivestatusCell(b), undefined, {
    numeric: true,
    sensitivity: 'base',
  });
}

/** Filters LQL result rows by case-insensitive substring across all cells and sorts by optional column. */
export function filterAndSortLivestatusRows(
  rows: readonly (readonly LivestatusCell[])[],
  filterText: string,
  sort: LivestatusSortState | null,
): readonly (readonly LivestatusCell[])[] {
  const needle = filterText.trim().toLowerCase();
  const filtered = needle
    ? rows.filter((row) =>
        row.some((cell) => formatLivestatusCell(cell).toLowerCase().includes(needle)),
      )
    : rows;

  if (!sort) return filtered;
  const dir = sort.direction === 'asc' ? 1 : -1;
  return [...filtered].sort((ra, rb) => dir * compareCells(ra[sort.columnIndex], rb[sort.columnIndex]));
}

/** Builds a formula-safe RFC-4180 CSV export from LQL columns and rows. */
export function buildLivestatusCsv(
  columns: readonly string[],
  rows: readonly (readonly LivestatusCell[])[],
): string {
  const header = columns.map((col) => csvEscapeCell(col)).join(',');
  const body = rows.map((row) =>
    columns
      .map((_, idx) => {
        const cell = row[idx];
        if (cell === null || cell === undefined) return '';
        if (Array.isArray(cell)) {
          return csvEscapeCell(cell.map((v) => (v === null ? 'null' : String(v))).join(', '));
        }
        return csvEscapeCell(cell);
      })
      .join(','),
  );
  return [header, ...body].join('\r\n');
}

/** Builds a structured JSON array export keyed by LQL column names. */
export function buildLivestatusJson(
  columns: readonly string[],
  rows: readonly (readonly LivestatusCell[])[],
): string {
  const objects = rows.map((row) => {
    const obj: Record<string, LivestatusCell | null> = {};
    columns.forEach((col, idx) => {
      const val = row[idx];
      obj[col] = val === undefined ? null : val;
    });
    return obj;
  });
  return JSON.stringify(objects, null, 2);
}

const NON_HOST_NAME_TABLES = new Set(['hostgroups', 'servicegroups', 'contacts', 'status', 'downtimes', 'comments']);

function nonEmptyStringCell(cell: LivestatusCell | undefined): string {
  return typeof cell === 'string' && cell.trim() !== '' ? cell.trim() : '';
}

/**
 * Auto-detects whether a table cell represents a monitored host or service
 * that can open the Inspector drawer via `<InspectLink>`.
 */
export function detectRowInspectTarget(
  columns: readonly string[],
  row: readonly LivestatusCell[],
  columnIndex: number,
  queryText = '',
): InspectTarget | null {
  const col = columns[columnIndex]?.toLowerCase() ?? '';
  if (!col) return null;

  const lowered = columns.map((c) => c.toLowerCase());
  const hostNameIdx = lowered.indexOf('host_name');
  const descIdx = lowered.indexOf('description');
  const svcDescIdx = descIdx >= 0 ? descIdx : lowered.indexOf('service_description');
  const nameIdx = lowered.indexOf('name');

  if (col === 'host_name') {
    const host = nonEmptyStringCell(row[columnIndex]);
    return host ? inspectObject(host) : null;
  }

  if ((col === 'description' || col === 'service_description') && hostNameIdx >= 0) {
    const host = nonEmptyStringCell(row[hostNameIdx]);
    const service = nonEmptyStringCell(row[columnIndex]);
    if (host && service) {
      return inspectObject(host, service);
    }
    return null;
  }

  if (col === 'name' && nameIdx === columnIndex) {
    const table = detectLqlTable(queryText);
    if (NON_HOST_NAME_TABLES.has(table)) return null;
    if (svcDescIdx >= 0 && hostNameIdx >= 0) return null;
    const host = nonEmptyStringCell(row[columnIndex]);
    return host ? inspectObject(host) : null;
  }

  return null;
}
