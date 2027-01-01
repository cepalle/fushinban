// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useVirtualList } from '../../hooks/useVirtualList';
import { DataTable } from '../DataTable';

type Props<T> = Omit<React.ComponentProps<typeof DataTable<T>>, 'rows' | 'className'> & {
  readonly estimateSize?: number;
  readonly maxHeightClass?: string;
};

/** A table of compiled objects, of any length: only the rows on screen are rendered. */
export function VirtualConfigTable<T>({
  estimateSize = 48,
  maxHeightClass = 'max-h-[520px]',
  ...table
}: Props<T>) {
  const { scrollRef, ...rows } = useVirtualList({
    count: table.items.length,
    estimateSize,
    overscan: 8,
  });

  return (
    <div ref={scrollRef} className={`${maxHeightClass} overflow-auto`}>
      <DataTable {...table} rows={rows} className="table-fixed text-xs" />
    </div>
  );
}
