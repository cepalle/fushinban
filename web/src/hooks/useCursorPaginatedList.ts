// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useMemo, useReducer, useRef } from 'react';
import { getErrorMessage } from '../api/client';
import { assertNever } from '../utils/assertNever';

export interface CursorPage<T> {
  readonly items: readonly T[];
  readonly total?: number;
  readonly next_cursor?: string;
}

export interface PaginationState {
  readonly resetKey: string;
  readonly pageIndex: number;
  readonly expandedView: boolean;
}

export type PaginationAction =
  | { readonly type: 'reset'; readonly resetKey: string; readonly defaultExpanded: boolean }
  | { readonly type: 'set_page'; readonly resetKey: string; readonly pageIndex: number; readonly defaultExpanded: boolean }
  | { readonly type: 'prev_page'; readonly resetKey: string; readonly defaultExpanded: boolean }
  | { readonly type: 'expand'; readonly resetKey: string; readonly defaultExpanded: boolean }
  | { readonly type: 'collapse'; readonly resetKey: string; readonly defaultExpanded: boolean };

export function createInitialPaginationState(
  resetKey: string,
  defaultExpanded = false,
): PaginationState {
  return {
    resetKey,
    pageIndex: 0,
    expandedView: defaultExpanded,
  };
}

export function paginationReducer(
  state: PaginationState,
  action: PaginationAction,
): PaginationState {
  const effective =
    state.resetKey === action.resetKey
      ? state
      : createInitialPaginationState(action.resetKey, action.defaultExpanded);

  switch (action.type) {
    case 'reset':
      if (
        state.resetKey === action.resetKey &&
        state.pageIndex === 0 &&
        state.expandedView === action.defaultExpanded
      ) {
        return state;
      }
      return createInitialPaginationState(action.resetKey, action.defaultExpanded);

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
  pages: readonly CursorPage<T>[];
  getKey: (item: T) => string;
  /**
   * Stable string key representing active query filters (pass debounced values,
   * not raw input text, so paging does not reset before debounce settles).
   */
  resetKey?: string;
  /**
   * When true, starts in accumulated (load-more) view rather than single-page mode.
   */
  defaultExpanded?: boolean;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  isFetchNextPageError: boolean;
  error: unknown;
  fallbackErrorMessage: string;
  fetchNextPage: () => Promise<{ isError: boolean; data?: { pages: readonly unknown[] } }>;
}

export function useCursorPaginatedList<T>({
  pages,
  getKey,
  resetKey = '',
  defaultExpanded = false,
  hasNextPage,
  isFetchingNextPage,
  isFetchNextPageError,
  error,
  fallbackErrorMessage,
  fetchNextPage,
}: UseCursorPaginatedListOptions<T>) {
  const [state, dispatch] = useReducer(
    paginationReducer,
    { resetKey, defaultExpanded },
    (init) => createInitialPaginationState(init.resetKey, init.defaultExpanded),
  );
  const activeResetKeyRef = useRef(resetKey);

  // Derive active pagination values purely from resetKey so filter changes immediately
  // render page 0 without calling setState during render.
  const pageIndex = state.resetKey === resetKey ? state.pageIndex : 0;
  const expandedView = state.resetKey === resetKey ? state.expandedView : defaultExpanded;

  useEffect(() => {
    activeResetKeyRef.current = resetKey;
    if (state.resetKey !== resetKey) {
      dispatch({ type: 'reset', resetKey, defaultExpanded });
    }
  }, [resetKey, defaultExpanded, state.resetKey]);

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
    return [...(pages[pageIndex]?.items ?? pages[0]?.items ?? [])];
  }, [pages, pageIndex, expandedView, getKey]);

  const total = pages[0]?.total ?? 0;
  const hasNext = expandedView ? hasNextPage : pageIndex < pages.length - 1 || hasNextPage;
  const loadMoreError = isFetchNextPageError
    ? getErrorMessage(error, fallbackErrorMessage)
    : '';

  const handleNext = async () => {
    if (!hasNext || isFetchingNextPage) return;
    const capturedResetKey = resetKey;
    const nextIndex = pageIndex + 1;
    dispatch({ type: 'collapse', resetKey: capturedResetKey, defaultExpanded });
    if (nextIndex < pages.length) {
      dispatch({ type: 'set_page', resetKey: capturedResetKey, pageIndex: nextIndex, defaultExpanded });
      return;
    }
    const res = await fetchNextPage();
    if (
      activeResetKeyRef.current === capturedResetKey &&
      !res.isError &&
      res.data &&
      nextIndex < res.data.pages.length
    ) {
      dispatch({ type: 'set_page', resetKey: capturedResetKey, pageIndex: nextIndex, defaultExpanded });
    }
  };

  const handlePrev = () => {
    if (pageIndex <= 0) return;
    dispatch({ type: 'prev_page', resetKey, defaultExpanded });
  };

  const handleLoadMore = () => {
    if (!hasNextPage || isFetchingNextPage) return;
    dispatch({ type: 'expand', resetKey, defaultExpanded });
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
