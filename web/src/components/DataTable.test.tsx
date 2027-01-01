// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { DataTable, type TableColumn } from './DataTable';

interface Row {
  name: string;
  state: string;
}

const columns: readonly (TableColumn<Row> | false)[] = [
  false,
  { label: 'Host', sort: 'name', card: 'title', cell: (r) => r.name },
  { label: 'State', cell: (r) => r.state },
];
const rows: Row[] = [
  { name: 'web-01', state: 'UP' },
  { name: 'web-02', state: 'DOWN' },
];

describe('DataTable', () => {
  it('names each value after its header, and leaves out the columns a user does not get', () => {
    render(<DataTable items={rows} columns={columns} rowKey={(r) => r.name} empty="Nothing" />);
    expect(screen.getAllByRole('columnheader').map((th) => th.textContent)).toEqual(['Host', 'State']);
    const state = screen.getByRole('cell', { name: 'DOWN' });
    expect(state).toHaveAttribute('data-label', 'State');
    const title = screen.getByRole('cell', { name: 'web-02' });
    expect(title).toHaveAttribute('data-card', 'title');
    expect(title).not.toHaveAttribute('data-label');
    expect(screen.queryByText('Nothing')).not.toBeInTheDocument();
  });

  it('says that there is no row', () => {
    render(<DataTable items={[]} columns={columns} rowKey={(r) => r.name} empty="Nothing" />);
    expect(screen.getByRole('cell', { name: 'Nothing' })).toHaveAttribute('colspan', '2');
  });

  it('sorts by the columns that can, when the table sorts', () => {
    const onSort = vi.fn();
    render(
      <DataTable
        items={rows}
        columns={columns}
        rowKey={(r) => r.name}
        sorting={{ current: 'name', onSort }}
      />,
    );
    const host = screen.getByRole('columnheader', { name: 'Host' });
    expect(host).toHaveAttribute('aria-sort', 'ascending');
    fireEvent.click(within(host).getByRole('button'));
    expect(onSort).toHaveBeenCalledWith('name');
    expect(within(screen.getByRole('columnheader', { name: 'State' })).queryByRole('button')).toBeNull();
  });

  it('renders only the rows on screen, and room for the others', () => {
    render(
      <DataTable
        items={rows}
        columns={columns}
        rowKey={(r) => r.name}
        rows={{
          virtualizer: { measureElement: vi.fn() },
          virtualItems: [{ index: 1, key: 1, start: 40, end: 80, size: 40, lane: 0 }],
          paddingTop: 40,
          paddingBottom: 0,
        }}
      />,
    );
    expect(screen.queryByText('web-01')).not.toBeInTheDocument();
    expect(screen.getByText('web-02').closest('tr')).toHaveAttribute('data-index', '1');
    expect(document.querySelectorAll('tr[aria-hidden]')).toHaveLength(1);
  });

  it('keeps column DOM nodes mounted when translated labels change', () => {
    const { rerender } = render(
      <DataTable items={rows} columns={columns} rowKey={(r) => r.name} />,
    );
    const firstHeader = screen.getByRole('columnheader', { name: 'Host' });
    const firstStateCell = screen.getByRole('cell', { name: 'DOWN' });

    const translatedColumns: readonly (TableColumn<Row> | false)[] = [
      false,
      { label: 'Hôte', sort: 'name', card: 'title', cell: (r) => r.name },
      { label: 'État', cell: (r) => r.state },
    ];
    rerender(<DataTable items={rows} columns={translatedColumns} rowKey={(r) => r.name} />);

    expect(screen.getByRole('columnheader', { name: 'Hôte' })).toBe(firstHeader);
    expect(screen.getByRole('cell', { name: 'DOWN' })).toBe(firstStateCell);
    expect(firstStateCell).toHaveAttribute('data-label', 'État');
  });
});
