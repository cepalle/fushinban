// SPDX-License-Identifier: AGPL-3.0-or-later

import type { QueryKey } from '@tanstack/react-query';
import type { HostStatus, ObjectType, PaginatedResponse, ServiceStatus } from '../../api/types';
import type { FilterValues } from '../../hooks/useFilterValues';
import type { UrlFilterSchema } from '../../hooks/useUrlSyncedFilters';
import type { Message } from '../../i18n/i18n';
import { LIST_SORTS, type ListSort } from '../../utils/listSort';
import type { TableColumn } from '../DataTable';

/** What a command of the API acts on. */
export interface CommandTarget {
  readonly object_type: ObjectType;
  readonly host_name: string;
  readonly service_desc?: string;
}

/** What the list asks the API, `group` and `flag` standing for the filters of the object type. */
export interface ObjectListQuery {
  readonly q?: string;
  readonly state?: string;
  readonly realm?: string;
  readonly group?: string;
  readonly flag?: boolean;
  readonly sort: ListSort;
  readonly limit: number;
  readonly cursor?: string;
}

/** Filters of a list. The two that depend on the object type keep their own name in the address. */
export function objectListFilters(groupParam: string, flagParam: string) {
  return {
    q: { kind: 'string' },
    state: { kind: 'string' },
    realm: { kind: 'string' },
    group: { kind: 'string', param: groupParam },
    flag: { kind: 'boolean', param: flagParam },
    sort: { kind: 'enum', values: LIST_SORTS, defaultValue: 'impact' },
  } as const satisfies UrlFilterSchema;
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
  readonly flag: Message;
  readonly bulkActions: Message;
  readonly selectAll: Message;
  readonly nameColumn: Message;
  readonly flagsColumn: Message;
}

/** All that sets the list of hosts and the list of services apart. */
export interface ObjectListDefinition<T extends HostStatus | ServiceStatus> {
  readonly page: 'hosts' | 'services';
  readonly queryKey: QueryKey;
  readonly fetchPage: (query: ObjectListQuery) => Promise<PaginatedResponse<T>>;
  readonly filters: ReturnType<typeof objectListFilters>;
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
