// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { ArrowDown, ArrowUp, ChevronsUpDown } from 'lucide-react';
import { ariaSortOf, LIST_SORT_HINTS, type ListSort } from '../utils/listSort';
import { t } from '../i18n/i18n';

/** Column header that sorts the whole list, on the server, by this column. */
export const SortableHeader: React.FC<{
  column: ListSort;
  current: ListSort;
  onSort: (sort: ListSort) => void;
  className?: string;
  children: React.ReactNode;
}> = ({ column, current, onSort, className, children }) => {
  const active = column === current;
  const Icon = !active ? ChevronsUpDown : ariaSortOf(column) === 'ascending' ? ArrowUp : ArrowDown;
  return (
    <th aria-sort={active ? ariaSortOf(column) : undefined} className={className}>
      <button
        type="button"
        onClick={() => onSort(column)}
        title={t(active ? 'Sorted: {order}' : 'Sort: {order}', {
          order: t(LIST_SORT_HINTS[column]),
        })}
        className={`-mx-1 inline-flex items-center gap-1 rounded px-1 uppercase tracking-wider hover:text-slate-900 dark:hover:text-white ${
          active ? 'font-bold text-slate-900 dark:text-white' : ''
        }`}
      >
        {children}
        <Icon className={`h-3 w-3 ${active ? '' : 'opacity-60'}`} aria-hidden="true" />
      </button>
    </th>
  );
};
