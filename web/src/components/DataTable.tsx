// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { VirtualRows } from '../hooks/useVirtualList';
import type { ListSort } from '../utils/listSort';
import { SortableHeader } from './SortableHeader';

export interface TableColumn<T> {
  /** Stable React key when columns reorder dynamically; defaults to column slot index. */
  readonly id?: string;
  /** Header of the column, and name of the value on a card. */
  readonly label: string;
  /** What the header shows when the label alone does not do: an abbreviation, a checkbox. */
  readonly header?: React.ReactNode;
  /** Makes the header sort the list, for a table given its `sorting`. */
  readonly sort?: ListSort;
  readonly width?: string;
  /** Place on a card, for a cell that is not a named value. */
  readonly card?: 'title' | 'select' | 'actions';
  /** Instead of the padding of the other cells. */
  readonly padding?: string;
  readonly align?: 'right';
  readonly className?: string;
  readonly cell: (item: T, index: number) => React.ReactNode;
}

export interface Sorting {
  readonly current: ListSort;
  readonly onSort: (sort: ListSort) => void;
}

export interface DataTableRowAttributes {
  readonly 'aria-current'?: 'true';
  readonly 'data-triage-active'?: 'true';
  readonly 'data-urgency'?: string;
}

interface Props<T> {
  readonly items: readonly T[];
  /** `false` stands for a column this user does not get. */
  readonly columns: readonly (TableColumn<T> | false)[];
  readonly rowKey: (item: T, index: number) => React.Key;
  /** Said in the place of the rows when there are none. */
  readonly empty?: React.ReactNode;
  readonly sorting?: Sorting;
  /** Renders only the rows on screen, in the element that holds `scrollRef`. */
  readonly rows?: VirtualRows;
  readonly className?: string;
  readonly cellPadding?: string;
  readonly rowClassName?: string | ((item: T, index: number) => string);
  readonly rowProps?: (item: T, index: number) => DataTableRowAttributes | undefined;
}

const Spacer: React.FC<{ height: number; span: number }> = ({ height, span }) =>
  height > 0 && (
    <tr aria-hidden="true">
      <td colSpan={span} style={{ height: `${height}px`, padding: 0 }} />
    </tr>
  );

/**
 * A table whose rows become cards on a narrow screen (`card-table` in index.css). Each column is
 * described once: its header, and the same label in front of its value on a card.
 */
export function DataTable<T>({
  items,
  columns: allColumns,
  rowKey,
  empty,
  sorting,
  rows,
  className = 'text-xs',
  cellPadding = 'px-4 py-2.5',
  rowClassName = '',
  rowProps,
}: Props<T>) {
  const columns: Array<{ readonly key: string; readonly column: TableColumn<T> }> = [];
  allColumns.forEach((column, idx) => {
    if (column !== false) {
      columns.push({ key: column.id ?? String(idx), column });
    }
  });
  const cellClass = ({ padding, align }: TableColumn<T>, rest = '') =>
    `${padding ?? cellPadding} ${align === 'right' ? 'text-right' : ''} ${rest}`;

  const row = (index: number) => {
    const item = items[index];
    if (item === undefined) return null;
    const extra = typeof rowClassName === 'string' ? rowClassName : rowClassName(item, index);
    const attrs = rowProps ? rowProps(item, index) : undefined;
    return (
      <tr
        key={rowKey(item, index)}
        ref={rows?.virtualizer.measureElement}
        data-index={rows && index}
        aria-current={attrs?.['aria-current']}
        data-triage-active={attrs?.['data-triage-active']}
        data-urgency={attrs?.['data-urgency']}
        className={`border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40 ${extra}`}
      >
        {columns.map(({ key, column }) => (
          <td
            key={key}
            data-card={column.card}
            data-label={column.card ? undefined : column.label}
            className={cellClass(column, column.className)}
          >
            {column.card ? (
              column.cell(item, index)
            ) : (
              <div className="card-cell-value">{column.cell(item, index)}</div>
            )}
          </td>
        ))}
      </tr>
    );
  };

  return (
    <table className={`card-table w-full text-left ${className}`}>
      {columns.some(({ column }) => column.width) && (
        <colgroup>
          {columns.map(({ key, column }) => (
            <col key={key} className={column.width} />
          ))}
        </colgroup>
      )}
      <thead
        className={`border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400 ${
          rows ? 'sticky top-0 z-10 bg-white dark:bg-slate-900' : ''
        }`}
      >
        <tr>
          {columns.map(({ key, column }) =>
            column.sort && sorting ? (
              <SortableHeader
                key={key}
                column={column.sort}
                className={cellClass(column)}
                {...sorting}
              >
                {column.header ?? column.label}
              </SortableHeader>
            ) : (
              <th key={key} className={cellClass(column)}>
                {column.header ?? column.label}
              </th>
            ),
          )}
        </tr>
      </thead>
      <tbody>
        {items.length === 0 && empty !== undefined ? (
          <tr>
            <td
              colSpan={columns.length}
              className="px-4 py-8 text-center font-sans text-slate-600 dark:text-slate-400"
            >
              {empty}
            </td>
          </tr>
        ) : rows ? (
          <>
            <Spacer height={rows.paddingTop} span={columns.length} />
            {rows.virtualItems.map(({ index }) => row(index))}
            <Spacer height={rows.paddingBottom} span={columns.length} />
          </>
        ) : (
          items.map((_, index) => row(index))
        )}
      </tbody>
    </table>
  );
}
