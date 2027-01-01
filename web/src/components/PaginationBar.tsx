// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { ChevronLeft, ChevronRight } from 'lucide-react';

interface Props {
  loadedCount: number;
  total: number;
  pageIndex: number;
  hasPrev: boolean;
  hasNext: boolean;
  isFetching?: boolean;
  onPrev: () => void;
  onNext: () => void;
  onLoadMore?: () => void;
  canLoadMore?: boolean;
  label?: string;
}

export const PaginationBar: React.FC<Props> = ({
  loadedCount,
  total,
  pageIndex,
  hasPrev,
  hasNext,
  isFetching = false,
  onPrev,
  onNext,
  onLoadMore,
  canLoadMore = false,
  label = 'items',
}) => {
  return (
    <div
      data-testid="pagination-bar"
      className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 px-4 py-2.5 text-xs"
    >
      <div className="flex items-center gap-2 font-mono text-slate-600 dark:text-slate-300 tabular-nums">
        <span className="rounded-md border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 font-semibold text-sky-700 dark:text-sky-300">
          {total.toLocaleString()} total
        </span>
        <span>
          Showing {loadedCount.toLocaleString()} {label} · page {pageIndex + 1}
        </span>
        {isFetching && <span className="text-slate-600 dark:text-slate-400">Updating…</span>}
      </div>

      <div className="flex items-center gap-2">
        {onLoadMore && canLoadMore && (
          <button
            type="button"
            disabled={isFetching}
            onClick={onLoadMore}
            className="rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1 font-medium text-sky-700 dark:text-sky-300 hover:bg-sky-500/20 disabled:opacity-50"
          >
            Load More
          </button>
        )}
        <button
          type="button"
          disabled={!hasPrev || isFetching}
          onClick={onPrev}
          aria-label="Previous page"
          className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-40"
        >
          <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" /> Previous
        </button>
        <button
          type="button"
          disabled={!hasNext || isFetching}
          onClick={onNext}
          aria-label="Next page"
          className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-40"
        >
          Next <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
      </div>
    </div>
  );
};
