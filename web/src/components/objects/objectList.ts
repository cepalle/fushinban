// SPDX-License-Identifier: AGPL-3.0-or-later

import type { QueryKey } from '@tanstack/react-query';
import type {
  CsvExportResult,
  HostStatus,
  ObjectType,
  PaginatedResponse,
  ServiceStatus,
  StateTypeFilter,
} from '../../api/types';
import type { UrlFilterSchema, UrlFilterValues } from '../../hooks/useUrlSyncedFilters';
import type { Message } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { LIST_SORTS, type ListSort } from '../../utils/listSort';
import type { TableColumn } from '../DataTable';

export const INVENTORY_DENSITY_STORAGE_KEY = 'fushinban_inventory_density';

export const STATE_TYPE_FILTERS = ['', 'hard', 'soft'] as const;
export type StateTypeFilterValue = (typeof STATE_TYPE_FILTERS)[number];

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

/** What the list asks the API, including all 6 rich inventory facets. */
export interface ObjectListQuery {
  readonly q?: string;
  readonly state?: string;
  readonly realm?: string;
  readonly hostgroup?: string;
  readonly servicegroup?: string;
  readonly problem?: boolean;
  readonly unhandled?: boolean;
  readonly bpOnly?: boolean;
  readonly flapping?: boolean;
  readonly in_downtime?: boolean;
  readonly acknowledged?: boolean;
  readonly state_type?: StateTypeFilter;
  readonly checks_disabled?: boolean;
  readonly notifications_disabled?: boolean;
  readonly sort: ListSort;
  readonly limit: number;
  readonly cursor?: string;
}

/** URL filters of a host or service list, persisted in URL search params & Saved Filters. */
export function objectListFilters() {
  return {
    q: { kind: 'string' },
    state: { kind: 'string' },
    realm: { kind: 'string' },
    hostgroup: { kind: 'string' },
    servicegroup: { kind: 'string' },
    problem: { kind: 'boolean' },
    unhandled: { kind: 'boolean' },
    bp: { kind: 'boolean' },
    flapping: { kind: 'boolean' },
    in_downtime: { kind: 'boolean' },
    acknowledged: { kind: 'boolean' },
    state_type: { kind: 'enum', values: STATE_TYPE_FILTERS, defaultValue: '' },
    checks_disabled: { kind: 'boolean' },
    notifications_disabled: { kind: 'boolean' },
    sort: { kind: 'enum', values: LIST_SORTS, defaultValue: 'impact' },
  } as const satisfies UrlFilterSchema;
}

export type ObjectListFiltersSchema = ReturnType<typeof objectListFilters>;
export type ObjectListFilterValues = UrlFilterValues<ObjectListFiltersSchema>;

/** Counts how many narrowing filters (excluding sort order) are currently active. */
export function countActiveObjectListFilters(
  filters: ObjectListFilterValues,
  options: { readonly hasBpFilter: boolean; readonly hasServiceGroupFilter: boolean },
): number {
  let count = 0;
  if (filters.q.trim() !== '') count += 1;
  if (filters.state !== '') count += 1;
  if (filters.realm.trim() !== '') count += 1;
  if (filters.hostgroup.trim() !== '') count += 1;
  if (options.hasServiceGroupFilter && filters.servicegroup.trim() !== '') count += 1;
  if (filters.problem) count += 1;
  if (filters.unhandled) count += 1;
  if (options.hasBpFilter && filters.bp) count += 1;
  if (filters.flapping) count += 1;
  if (filters.in_downtime) count += 1;
  if (filters.acknowledged) count += 1;
  if (filters.state_type !== '') count += 1;
  if (filters.checks_disabled) count += 1;
  if (filters.notifications_disabled) count += 1;
  return count;
}

/** Reports whether any narrowing filter (excluding sort order) is active. */
export function hasActiveObjectListFilters(
  filters: ObjectListFilterValues,
  options: { readonly hasBpFilter: boolean; readonly hasServiceGroupFilter: boolean },
): boolean {
  return countActiveObjectListFilters(filters, options) > 0;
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

export function raceAbort<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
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
  readonly filterHostGroup: Message;
  readonly filterServiceGroup?: Message;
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
  readonly exportCsv: (
    query: Omit<ObjectListQuery, 'limit' | 'cursor'>,
    signal?: AbortSignal,
  ) => Promise<CsvExportResult>;
  readonly filters: ObjectListFiltersSchema;
  readonly hasBpFilter?: boolean;
  readonly hasServiceGroupFilter?: boolean;
  /** States to filter by, besides PENDING. */
  readonly states: readonly string[];
  readonly text: ObjectListText;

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
