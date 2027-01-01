// SPDX-License-Identifier: AGPL-3.0-or-later

import { useRef } from 'react';
import {
  observeElementRect,
  useVirtualizer,
  type Rect,
  type VirtualItem,
  type Virtualizer,
} from '@tanstack/react-virtual';

const DEFAULT_FALLBACK_RECT: Rect = { width: 1000, height: 600 };

function observeElementRectWithFallback<T extends Element>(
  instance: Virtualizer<T, Element>,
  cb: (rect: Rect) => void,
): (() => void) | undefined {
  return observeElementRect(instance, (rect) => {
    if (rect.height <= 0) {
      cb({
        width: rect.width > 0 ? rect.width : DEFAULT_FALLBACK_RECT.width,
        height: DEFAULT_FALLBACK_RECT.height,
      });
      return;
    }
    cb(rect);
  });
}

export interface UseVirtualListOptions {
  count: number;
  estimateSize: number;
  overscan?: number;
}

/** The rows on screen, and the room the others would take, for a table to render. */
export interface VirtualRows {
  readonly virtualizer: { readonly measureElement: (row: Element | null) => void };
  readonly virtualItems: readonly VirtualItem[];
  readonly paddingTop: number;
  readonly paddingBottom: number;
}

/**
 * Wraps @tanstack/react-virtual with a zero-height fallback so virtualized lists
 * render deterministically in both real browsers (10,000+ rows) and headless JSDOM tests.
 */
export function useVirtualList<TScroll extends HTMLElement = HTMLDivElement>({
  count,
  estimateSize,
  overscan = 8,
}: UseVirtualListOptions) {
  const scrollRef = useRef<TScroll | null>(null);

  const virtualizer = useVirtualizer<TScroll, Element>({
    count,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => estimateSize,
    measureElement: (element) => {
      const height = element.getBoundingClientRect().height;
      return height > 0 ? height : estimateSize;
    },
    overscan,
    initialRect: DEFAULT_FALLBACK_RECT,
    observeElementRect: observeElementRectWithFallback,
  });

  const virtualItems = virtualizer.getVirtualItems();
  const totalSize = virtualizer.getTotalSize();
  const firstItem = virtualItems[0];
  const lastItem = virtualItems[virtualItems.length - 1];
  const paddingTop = firstItem ? firstItem.start : 0;
  const paddingBottom = lastItem ? Math.max(0, totalSize - lastItem.end) : 0;

  return {
    scrollRef,
    virtualizer,
    virtualItems,
    totalSize,
    paddingTop,
    paddingBottom,
  };
}
