// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useVirtualList } from '../../hooks/useVirtualList';

export interface VirtualConfigTableProps<T> {
  items: T[];
  colWidths: string[];
  emptyText: string;
  headers: React.ReactNode;
  estimateSize?: number;
  maxHeightClass?: string;
  renderRow: (item: T, index: number) => React.ReactNode;
}

export function VirtualConfigTable<T>({
  items,
  colWidths,
  emptyText,
  headers,
  estimateSize = 48,
  maxHeightClass = 'max-h-[520px]',
  renderRow,
}: VirtualConfigTableProps<T>) {
  const colCount = colWidths.length;
  const { scrollRef, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: items.length,
    estimateSize,
    overscan: 8,
  });

  return (
    <div ref={scrollRef} className={`${maxHeightClass} overflow-auto`}>
      <table className="w-full table-fixed text-left text-xs">
        <colgroup>
          {colWidths.map((w, idx) => (
            <col key={idx} className={w} />
          ))}
        </colgroup>
        <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
          {headers}
        </thead>
        <tbody>
          {items.length === 0 ? (
            <tr>
              <td colSpan={colCount} className="px-4 py-8 text-center text-slate-600 dark:text-slate-400">
                {emptyText}
              </td>
            </tr>
          ) : (
            <>
              {paddingTop > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colCount} style={{ height: `${paddingTop}px`, padding: 0 }} />
                </tr>
              )}
              {virtualItems.map((vItem) => {
                const item = items[vItem.index];
                if (item === undefined) return null;
                return renderRow(item, vItem.index);
              })}
              {paddingBottom > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colCount} style={{ height: `${paddingBottom}px`, padding: 0 }} />
                </tr>
              )}
            </>
          )}
        </tbody>
      </table>
    </div>
  );
}
