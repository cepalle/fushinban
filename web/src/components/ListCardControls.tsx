// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { LIST_SORTS, type ListSort } from '../utils/listSort';

const SORT_LABELS: Readonly<Record<ListSort, string>> = {
  impact: 'Business impact',
  state: 'State',
  name: 'Name',
};

/**
 * What the header row of a host or service table offers, for a narrow screen: there the rows are
 * cards (`card-table` in index.css) and the header row is gone.
 */
export const ListCardControls: React.FC<{
  current: ListSort;
  onSort: (sort: ListSort) => void;
  allSelected: boolean;
  /** Not given when the user may not act on objects. */
  onToggleAll?: () => void;
}> = ({ current, onSort, allSelected, onToggleAll }) => (
  <div className="flex items-center justify-between gap-3 px-1 text-xs md:hidden">
    <label className="inline-flex items-center gap-2">
      <span className="text-slate-600 dark:text-slate-400">Sort by</span>
      <select
        value={current}
        onChange={(e) => {
          const next = LIST_SORTS.find((sort) => sort === e.target.value);
          if (next) onSort(next);
        }}
        className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1.5"
      >
        {LIST_SORTS.map((sort) => (
          <option key={sort} value={sort}>
            {SORT_LABELS[sort]}
          </option>
        ))}
      </select>
    </label>
    {onToggleAll && (
      <label className="inline-flex min-h-9 items-center gap-2">
        <input type="checkbox" checked={allSelected} onChange={onToggleAll} />
        Select all
      </label>
    )}
  </div>
);
