// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useMemo, useReducer, useRef } from 'react';
import type { InfiniteData, InfiniteQueryObserverResult } from '@tanstack/react-query';
import type { PaginatedResponse } from '../api/types';
import { assertNever } from '../utils/assertNever';

export interface PaginationState {
  readonly resetKey: string;
  readonly pageIndex: number;
  readonly expandedView: boolean;
}

export type PaginationAction =
  | { readonly type: 'reset'; readonly resetKey: string }
  | { readonly type: 'set_page'; readonly resetKey: string; readonly pageIndex: number }
  | { readonly type: 'prev_page'; readonly resetKey: string }
  | { readonly type: 'expand'; readonly resetKey: string }
  | { readonly type: 'collapse'; readonly resetKey: string };

export function createInitialPaginationState(resetKey: string): PaginationState {
  return {
    resetKey,
    pageIndex: 0,
    expandedView: false,
  };
}

export function paginationReducer(
  state: PaginationState,
  action: PaginationAction,
): PaginationState {
  const effective =
    state.resetKey === action.resetKey ? state : createInitialPaginationState(action.resetKey);

  switch (action.type) {
    case 'reset':
      if (state.resetKey === action.resetKey && state.pageIndex === 0 && !state.expandedView) {
        return state;
      }
      return createInitialPaginationState(action.resetKey);

    case 'set_page': {
      const nextIndex = Math.max(0, action.pageIndex);
      if (
        effective.resetKey === action.resetKey &&
        effective.pageIndex === nextIndex &&
        !effective.expandedView
      ) {
        return effective;
      }
      return {
        resetKey: action.resetKey,
        pageIndex: nextIndex,
        expandedView: false,
      };
    }

    case 'prev_page': {
      if (effective.pageIndex <= 0) {
        return effective;
      }
      return {
        resetKey: action.resetKey,
        pageIndex: effective.pageIndex - 1,
        expandedView: false,
      };
    }

    case 'expand':
      if (effective.expandedView) {
        return effective;
      }
      return {
        resetKey: action.resetKey,
        pageIndex: effective.pageIndex,
        expandedView: true,
      };

    case 'collapse':
      if (!effective.expandedView) {
        return effective;
      }
      return {
        resetKey: action.resetKey,
        pageIndex: effective.pageIndex,
        expandedView: false,
      };

    default:
      return assertNever(action, 'paginationReducer');
  }
}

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
  fetchNextPage: () => Promise<InfiniteQueryObserverResult<InfiniteData<PaginatedResponse<T>>>>;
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
  const [state, dispatch] = useReducer(paginationReducer, resetKey, createInitialPaginationState);
  const activeResetKeyRef = useRef(resetKey);

  // Derive active pagination values purely from resetKey so filter changes immediately
  // render page 0 without calling setState during render.
  const pageIndex = state.resetKey === resetKey ? state.pageIndex : 0;
  const expandedView = state.resetKey === resetKey ? state.expandedView : false;

  useEffect(() => {
    activeResetKeyRef.current = resetKey;
    if (state.resetKey !== resetKey) {
      dispatch({ type: 'reset', resetKey });
    }
  }, [resetKey, state.resetKey]);

  const items = useMemo(() => {
    if (pages.length === 0) return [];
    if (expandedView) {
      const seen = new Set<string>();
      const out: T[] = [];
      for (const page of pages) {
        for (const item of page.items) {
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
  const hasNext = expandedView ? hasNextPage : pageIndex < pages.length - 1 || hasNextPage;
  const loadMoreError = isFetchNextPageError
    ? error instanceof Error
      ? error.message
      : fallbackErrorMessage
    : '';

  const handleNext = async () => {
    if (!hasNext || isFetchingNextPage) return;
    const capturedResetKey = resetKey;
    const nextIndex = pageIndex + 1;
    dispatch({ type: 'collapse', resetKey: capturedResetKey });
    if (nextIndex < pages.length) {
      dispatch({ type: 'set_page', resetKey: capturedResetKey, pageIndex: nextIndex });
      return;
    }
    const res = await fetchNextPage();
    if (
      activeResetKeyRef.current === capturedResetKey &&
      !res.isError &&
      res.data &&
      nextIndex < res.data.pages.length
    ) {
      dispatch({ type: 'set_page', resetKey: capturedResetKey, pageIndex: nextIndex });
    }
  };

  const handlePrev = () => {
    if (pageIndex <= 0) return;
    dispatch({ type: 'prev_page', resetKey });
  };

  const handleLoadMore = () => {
    if (!hasNextPage || isFetchingNextPage) return;
    dispatch({ type: 'expand', resetKey });
    void fetchNextPage();
  };

  return {
    items,
    total,
    pageIndex,
    expandedView,
    hasPrev: pageIndex > 0,
    hasNext,
    canLoadMore: hasNextPage && (expandedView || pageIndex === 0),
    loadMoreError,
    handleNext,
    handlePrev,
    handleLoadMore,
  };
}
