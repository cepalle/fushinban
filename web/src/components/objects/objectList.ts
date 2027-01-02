// SPDX-License-Identifier: AGPL-3.0-or-later

import type { QueryKey } from '@tanstack/react-query';
import type { HostStatus, ObjectType, PaginatedResponse, ServiceStatus } from '../../api/types';
import type { FilterValues } from '../../hooks/useFilterValues';
import type { UrlFilterSchema, UrlFilterValues } from '../../hooks/useUrlSyncedFilters';
import type { Message } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { LIST_SORTS, type ListSort } from '../../utils/listSort';
import type { TableColumn } from '../DataTable';

export const INVENTORY_DENSITY_STORAGE_KEY = 'fushinban_inventory_density';
export const MAX_CSV_EXPORT_ROWS = 5000;
const EXPORT_PAGE_SIZE = 500;

export type InventoryDensity = 'compact' | 'comfortable';

export function parseInventoryDensity(raw: string | null | undefined): InventoryDensity {
  return raw === 'compact' ? 'compact' : 'comfortable';
}

export type InventoryRowTone = 'ok' | 'handled' | 'critical' | 'warning' | 'unknown';

/** Classifies an inventory row's visual severity accent for the 3px left border. */
export function classifyInventoryRowTone(
  stateName: string,
  isProblem: boolean,
  handled: boolean,
): InventoryRowTone {
  if (!isProblem) return 'ok';
  if (handled) return 'handled';
  const upper = stateName.toUpperCase();
  if (upper === 'CRITICAL' || upper === 'DOWN') return 'critical';
  if (upper === 'WARNING') return 'warning';
  return 'unknown';
}

export function inventoryRowAccentClass(tone: InventoryRowTone): string {
  switch (tone) {
    case 'ok':
      return '';
    case 'handled':
      return 'border-l-[3px] border-l-slate-400/70 dark:border-l-slate-600/80';
    case 'critical':
      return 'border-l-[3px] border-l-rose-600 dark:border-l-rose-500';
    case 'warning':
      return 'border-l-[3px] border-l-amber-500 dark:border-l-amber-400';
    case 'unknown':
      return 'border-l-[3px] border-l-violet-500 dark:border-l-violet-400';
    default:
      return assertNever(tone, 'InventoryRowTone');
  }
}

/** What a command of the API acts on. */
export interface CommandTarget {
  readonly object_type: ObjectType;
  readonly host_name: string;
  readonly service_desc?: string;
}

/** What the list asks the API, `group` standing for hostgroup or servicegroup. */
export interface ObjectListQuery {
  readonly q?: string;
  readonly state?: string;
  readonly realm?: string;
  readonly group?: string;
  readonly problem?: boolean;
  readonly unhandled?: boolean;
  readonly bpOnly?: boolean;
  readonly sort: ListSort;
  readonly limit: number;
  readonly cursor?: string;
}

/** URL filters of a host or service list. */
export function objectListFilters(groupParam: string) {
  return {
    q: { kind: 'string' },
    state: { kind: 'string' },
    realm: { kind: 'string' },
    group: { kind: 'string', param: groupParam },
    problem: { kind: 'boolean' },
    unhandled: { kind: 'boolean' },
    bp: { kind: 'boolean' },
    sort: { kind: 'enum', values: LIST_SORTS, defaultValue: 'impact' },
  } as const satisfies UrlFilterSchema;
}

export type ObjectListFiltersSchema = ReturnType<typeof objectListFilters>;
export type ObjectListFilterValues = UrlFilterValues<ObjectListFiltersSchema>;

/** Reports whether any narrowing filter (excluding sort order) is active. */
export function hasActiveObjectListFilters(
  filters: ObjectListFilterValues,
  hasBpFilter: boolean,
): boolean {
  return (
    filters.q.trim() !== '' ||
    filters.state !== '' ||
    filters.realm.trim() !== '' ||
    filters.group.trim() !== '' ||
    filters.problem ||
    filters.unhandled ||
    (hasBpFilter && filters.bp)
  );
}

function createExportAbortError(): Error {
  const err = new Error('Export aborted');
  err.name = 'AbortError';
  return err;
}

/** Reports whether an error came from an aborted `AbortController`. */
export function isAbortError(err: unknown): boolean {
  return err instanceof Error && err.name === 'AbortError';
}

function raceAbort<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return promise;
  if (signal.aborted) return Promise.reject(createExportAbortError());
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(createExportAbortError());
    signal.addEventListener('abort', onAbort, { once: true });
    promise.then(
      (value) => {
        signal.removeEventListener('abort', onAbort);
        resolve(value);
      },
      (err: unknown) => {
        signal.removeEventListener('abort', onAbort);
        reject(err instanceof Error ? err : new Error(String(err)));
      },
    );
  });
}

/**
 * Fetches all matching cursor-paginated pages up to `maxRows` for accurate CSV export.
 * Deduplicates by `getKey`, honors `AbortSignal` cancellation, and stops cleanly on
 * empty/repeating cursors.
 */
export async function collectExportPages<T>(
  fetchPage: (
    query: ObjectListQuery,
    options?: { readonly signal?: AbortSignal },
  ) => Promise<PaginatedResponse<T>>,
  baseQuery: Omit<ObjectListQuery, 'limit' | 'cursor'>,
  getKey: (item: T) => string,
  maxRows = MAX_CSV_EXPORT_ROWS,
  signal?: AbortSignal,
): Promise<{ readonly items: readonly T[]; readonly capped: boolean }> {
  const collected: T[] = [];
  const seenKeys = new Set<string>();
  const seenCursors = new Set<string>();
  let cursor: string | undefined;
  let capped = false;

  while (collected.length < maxRows) {
    if (signal?.aborted) throw createExportAbortError();
    const remaining = maxRows - collected.length;
    const limit = Math.min(EXPORT_PAGE_SIZE, remaining);
    const page = await raceAbort(
      fetchPage({ ...baseQuery, limit, cursor }, signal ? { signal } : undefined),
      signal,
    );
    if (signal?.aborted) throw createExportAbortError();
    for (const item of page.items) {
      const key = getKey(item);
      if (seenKeys.has(key)) continue;
      seenKeys.add(key);
      collected.push(item);
      if (collected.length >= maxRows) {
        break;
      }
    }
    const nextCursor = page.next_cursor;
    if (!nextCursor || page.items.length === 0 || seenCursors.has(nextCursor)) {
      break;
    }
    if (collected.length >= maxRows) {
      capped = true;
      break;
    }
    seenCursors.add(nextCursor);
    cursor = nextCursor;
  }

  return { items: collected, capped };
}

interface ObjectListText {
  readonly title: Message;
  readonly subtitle: Message;
  readonly loading: Message;
  readonly loadFailed: Message;
  readonly loadMoreFailed: Message;
  readonly empty: Message;
  /** The objects in a sentence: "12 hosts", then "12 host(s)" in commands. */
  readonly plural: Message;
  readonly counted: Message;
  readonly search: Message;
  readonly searchPlaceholder: Message;
  readonly filterState: Message;
  readonly filterRealm: Message;
  readonly filterGroup: Message;
  readonly groupPlaceholder: Message;
  readonly bulkActions: Message;
  readonly selectAll: Message;
  readonly nameColumn: Message;
  readonly flagsColumn: Message;
}

/** All that sets the list of hosts and the list of services apart. */
export interface ObjectListDefinition<T extends HostStatus | ServiceStatus> {
  readonly page: 'hosts' | 'services';
  readonly queryKey: QueryKey;
  readonly fetchPage: (
    query: ObjectListQuery,
    options?: { readonly signal?: AbortSignal },
  ) => Promise<PaginatedResponse<T>>;
  readonly filters: ObjectListFiltersSchema;
  readonly hasBpFilter?: boolean;
  readonly groupNames: (values: FilterValues) => readonly string[];
  /** States to filter by, besides PENDING. */
  readonly states: readonly string[];
  readonly text: ObjectListText;
  readonly toCsv: (items: readonly T[]) => string;

  readonly getKey: (item: T) => string;
  readonly target: (item: T) => CommandTarget;
  readonly stateName: (item: T) => string;
  readonly isProblem: (item: T) => boolean;
  readonly isBusinessRule?: (item: T) => boolean;
  /** Name of the item, and the line under it. */
  readonly name: (item: T) => string;
  readonly detail: (item: T) => string;
  readonly selectLabel: (item: T) => string;

  /** Columns of this list alone, after the state. */
  readonly columns?: () => readonly TableColumn<T>[];
  readonly widths: { readonly name: string; readonly flags: string; readonly output: string };
}
