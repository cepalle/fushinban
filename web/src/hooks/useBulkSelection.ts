// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useMemo, useState } from 'react';

export interface BulkSelectionState<T> {
  readonly selectedMap: ReadonlyMap<string, T>;
  readonly selectedItems: readonly T[];
  readonly selectedCount: number;
  readonly allVisibleSelected: boolean;
  readonly isSelected: (key: string) => boolean;
  readonly toggleOne: (item: T) => void;
  readonly toggleAll: () => void;
  readonly clear: () => void;
}

/**
 * Manages row-level multi-selection keyed by `getKey`, automatically clearing
 * selections whenever active list filters (`resetKey`) change.
 */
export function useBulkSelection<T>(
  visibleItems: readonly T[],
  getKey: (item: T) => string,
  resetKey: string,
): BulkSelectionState<T> {
  const [selectedMap, setSelectedMap] = useState<Map<string, T>>(() => new Map());

  useEffect(() => {
    setSelectedMap(new Map());
  }, [resetKey]);

  const allVisibleSelected = useMemo(
    () => visibleItems.length > 0 && visibleItems.every((item) => selectedMap.has(getKey(item))),
    [visibleItems, selectedMap, getKey],
  );

  // The list keeps refreshing: a selected item counts as it is now, not as it was when ticked.
  const selectedItems = useMemo(() => {
    if (selectedMap.size === 0) return [];
    const current = new Map(visibleItems.map((item) => [getKey(item), item]));
    return Array.from(selectedMap, ([key, item]) => current.get(key) ?? item);
  }, [selectedMap, visibleItems, getKey]);

  const isSelected = useCallback((key: string) => selectedMap.has(key), [selectedMap]);

  const toggleOne = useCallback(
    (item: T) => {
      const key = getKey(item);
      setSelectedMap((prev) => {
        const next = new Map(prev);
        if (next.has(key)) next.delete(key);
        else next.set(key, item);
        return next;
      });
    },
    [getKey],
  );

  const toggleAll = useCallback(() => {
    if (allVisibleSelected) {
      setSelectedMap(new Map());
    } else {
      const next = new Map<string, T>();
      for (const item of visibleItems) {
        next.set(getKey(item), item);
      }
      setSelectedMap(next);
    }
  }, [allVisibleSelected, visibleItems, getKey]);

  const clear = useCallback(() => {
    setSelectedMap(new Map());
  }, []);

  return {
    selectedMap,
    selectedItems,
    selectedCount: selectedMap.size,
    allVisibleSelected,
    isSelected,
    toggleOne,
    toggleAll,
    clear,
  };
}
