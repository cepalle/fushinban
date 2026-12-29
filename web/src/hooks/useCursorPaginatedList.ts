// SPDX-License-Identifier: AGPL-3.0-or-later

import { useMemo, useState } from 'react';
import type { InfiniteData, InfiniteQueryObserverResult } from '@tanstack/react-query';
import type { PaginatedResponse } from '../api/types';

export interface UseCursorPaginatedListOptions<T> {
  pages: PaginatedResponse<T>[];
  getKey: (item: T) => string;
  /**
   * Stable string key representing active query filters (pass debounced values,
   * not raw input text, so paging does not reset before debounce settles).
   */
  resetKey?: string;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  isFetchNextPageError: boolean;
  error: unknown;
  fallbackErrorMessage: string;
  fetchNextPage: () => Promise<InfiniteQueryObserverResult<InfiniteData<PaginatedResponse<T>>, Error>>;
}

export function useCursorPaginatedList<T>({
  pages,
  getKey,
  resetKey = '',
  hasNextPage,
  isFetchingNextPage,
  isFetchNextPageError,
  error,
  fallbackErrorMessage,
  fetchNextPage,
}: UseCursorPaginatedListOptions<T>) {
  const [pageIndex, setPageIndex] = useState(0);
  const [expandedView, setExpandedView] = useState(false);
  const [prevResetKey, setPrevResetKey] = useState(resetKey);

  if (prevResetKey !== resetKey) {
    setPrevResetKey(resetKey);
    if (pageIndex !== 0) setPageIndex(0);
    if (expandedView) setExpandedView(false);
  }

  const items = useMemo(() => {
    if (pages.length === 0) return [];
    if (expandedView) {
      const seen = new Set<string>();
      const out: T[] = [];
      for (const page of pages) {
        for (const item of page.items ?? []) {
          const key = getKey(item);
          if (seen.has(key)) continue;
          seen.add(key);
          out.push(item);
        }
      }
      return out;
    }
    return pages[pageIndex]?.items ?? pages[0]?.items ?? [];
  }, [pages, pageIndex, expandedView, getKey]);

  const total = pages[0]?.total ?? 0;
  const hasNext = expandedView
    ? Boolean(hasNextPage)
    : pageIndex < pages.length - 1 || Boolean(hasNextPage);
  const loadMoreError = isFetchNextPageError
    ? error instanceof Error
      ? error.message
      : fallbackErrorMessage
    : '';

  const handleNext = async () => {
    if (!hasNext || isFetchingNextPage) return;
    const nextIndex = pageIndex + 1;
    setExpandedView(false);
    if (nextIndex < pages.length) {
      setPageIndex(nextIndex);
      return;
    }
    const res = await fetchNextPage();
    if (!res.isError && res.data && nextIndex < res.data.pages.length) {
      setPageIndex(nextIndex);
    }
  };

  const handlePrev = () => {
    if (pageIndex <= 0) return;
    setExpandedView(false);
    setPageIndex((i) => i - 1);
  };

  const handleLoadMore = () => {
    if (!hasNextPage || isFetchingNextPage) return;
    setExpandedView(true);
    void fetchNextPage();
  };

  return {
    items,
    total,
    pageIndex,
    expandedView,
    hasPrev: pageIndex > 0,
    hasNext,
    canLoadMore: Boolean(hasNextPage) && (expandedView || pageIndex === 0),
    loadMoreError,
    handleNext,
    handlePrev,
    handleLoadMore,
  };
}
