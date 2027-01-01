// SPDX-License-Identifier: AGPL-3.0-or-later

import { StrictMode } from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { Link, MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { describe, expect, it } from 'vitest';
import {
  getDefaultUrlFilters,
  parseUrlFilters,
  serializeUrlFilters,
  useUrlSyncedFilters,
  type UrlFilterSchema,
} from './useUrlSyncedFilters';

const TEST_SCHEMA = {
  q: { kind: 'string', aliases: ['realm'] },
  state: { kind: 'string' },
  unhandled: { kind: 'boolean' },
  groupBy: {
    kind: 'enum',
    param: 'group_by',
    values: ['realm', 'hostgroup', 'servicegroup'] as const,
    defaultValue: 'realm',
  },
  radius: {
    kind: 'number',
    defaultValue: 2,
    min: 1,
    max: 5,
  },
} as const satisfies UrlFilterSchema;

function FilterHarness({ replace = false }: { replace?: boolean }) {
  const { filters, setFilter, setFilters, resetFilters } = useUrlSyncedFilters(TEST_SCHEMA, {
    replace,
  });
  const location = useLocation();
  const navigate = useNavigate();

  return (
    <div>
      <output data-testid="url">{location.pathname + location.search}</output>
      <output data-testid="filters">{JSON.stringify(filters)}</output>

      <input
        aria-label="Search"
        value={filters.q}
        onChange={(e) => setFilter('q', e.target.value)}
      />
      <button type="button" onClick={() => setFilter('state', 'DOWN')}>
        Set DOWN
      </button>
      <button
        type="button"
        onClick={() => {
          setFilter('state', 'CRITICAL');
          setFilter('unhandled', true);
        }}
      >
        Set Both Sequential
      </button>
      <button
        type="button"
        onClick={() => setFilters({ groupBy: 'hostgroup', radius: 4 })}
      >
        Batch Patch
      </button>
      <button type="button" onClick={() => resetFilters()}>
        Reset
      </button>
      <Link to="/items?state=UP&unhandled=true&group_by=servicegroup&radius=5">
        Link Target
      </Link>
      <button type="button" onClick={() => void navigate(-1)}>
        Go Back
      </button>
      <button type="button" onClick={() => void navigate(1)}>
        Go Forward
      </button>
    </div>
  );
}

describe('parseUrlFilters & serializeUrlFilters pure URL codec', () => {
  it('decodes typed string, alias, boolean, enum, and clamped number values cleanly', () => {
    expect(getDefaultUrlFilters(TEST_SCHEMA)).toEqual({
      q: '',
      state: '',
      unhandled: false,
      groupBy: 'realm',
      radius: 2,
    });

    const parsed = parseUrlFilters(
      new URLSearchParams('realm=eu-west&state=DOWN&unhandled=1&group_by=hostgroup&radius=99'),
      TEST_SCHEMA,
    );
    expect(parsed).toEqual({
      q: 'eu-west',
      state: 'DOWN',
      unhandled: true,
      groupBy: 'hostgroup',
      radius: 5, // clamped to max
    });

    // Primary param wins over alias; invalid enum/number fall back to defaults
    const fallback = parseUrlFilters(
      new URLSearchParams('q=web&realm=eu&unhandled=0&group_by=invalid&radius=notanumber'),
      TEST_SCHEMA,
    );
    expect(fallback).toEqual({
      q: 'web',
      state: '',
      unhandled: false,
      groupBy: 'realm',
      radius: 2,
    });
  });

  it('serializes only non-default values, removes consumed aliases, and preserves unmanaged params', () => {
    const base = new URLSearchParams('extra=keep&realm=old-alias&state=UP');
    const serialized = serializeUrlFilters(
      {
        q: '  web-01  ',
        state: '',
        unhandled: true,
        groupBy: 'realm', // default -> omitted
        radius: 3,
      },
      TEST_SCHEMA,
      base,
    );
    expect(serialized.get('extra')).toBe('keep');
    expect(serialized.get('realm')).toBeNull();
    expect(serialized.get('q')).toBe('web-01');
    expect(serialized.get('state')).toBeNull();
    expect(serialized.get('unhandled')).toBe('true');
    expect(serialized.get('group_by')).toBeNull();
    expect(serialized.get('radius')).toBe('3');
  });
});

describe('useUrlSyncedFilters React hook', () => {
  it('never overwrites the URL on mount (preserving unmanaged and alias params) under StrictMode', () => {
    render(
      <StrictMode>
        <MemoryRouter initialEntries={['/items?realm=eu-west&extra=1']}>
          <Routes>
            <Route path="/items" element={<FilterHarness />} />
          </Routes>
        </MemoryRouter>
      </StrictMode>,
    );

    expect(screen.getByTestId('url')).toHaveTextContent('/items?realm=eu-west&extra=1');
    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toEqual({
      q: 'eu-west',
      state: '',
      unhandled: false,
      groupBy: 'realm',
      radius: 2,
    });
  });

  it('supports true two-way sync across <Link> navigation and browser Back/Forward without overwriting URL', () => {
    render(
      <StrictMode>
        <MemoryRouter initialEntries={['/items?state=DOWN&extra=keep']}>
          <Routes>
            <Route path="/items" element={<FilterHarness replace={false} />} />
          </Routes>
        </MemoryRouter>
      </StrictMode>,
    );

    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toMatchObject({
      state: 'DOWN',
      unhandled: false,
      groupBy: 'realm',
      radius: 2,
    });

    // Navigate via <Link>: filters update immediately and URL is NOT overwritten back to state=DOWN
    fireEvent.click(screen.getByRole('link', { name: 'Link Target' }));
    expect(screen.getByTestId('url')).toHaveTextContent(
      '/items?state=UP&unhandled=true&group_by=servicegroup&radius=5',
    );
    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toEqual({
      q: '',
      state: 'UP',
      unhandled: true,
      groupBy: 'servicegroup',
      radius: 5,
    });

    // Browser Back restores previous URL and filter state cleanly
    fireEvent.click(screen.getByRole('button', { name: 'Go Back' }));
    expect(screen.getByTestId('url')).toHaveTextContent('/items?state=DOWN&extra=keep');
    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toEqual({
      q: '',
      state: 'DOWN',
      unhandled: false,
      groupBy: 'realm',
      radius: 2,
    });

    // Browser Forward restores linked URL and filter state cleanly
    fireEvent.click(screen.getByRole('button', { name: 'Go Forward' }));
    expect(screen.getByTestId('url')).toHaveTextContent(
      '/items?state=UP&unhandled=true&group_by=servicegroup&radius=5',
    );
    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toEqual({
      q: '',
      state: 'UP',
      unhandled: true,
      groupBy: 'servicegroup',
      radius: 5,
    });
  });

  it('updates URL on explicit setters, composes sequential calls, preserves typing spaces, and resets cleanly', () => {
    render(
      <StrictMode>
        <MemoryRouter initialEntries={['/items?extra=stay']}>
          <Routes>
            <Route path="/items" element={<FilterHarness />} />
          </Routes>
        </MemoryRouter>
      </StrictMode>,
    );

    // Typing a value with trailing space preserves raw input while serializing trimmed URL
    const input = screen.getByLabelText('Search');
    fireEvent.change(input, { target: { value: 'web ' } });
    expect(input).toHaveValue('web ');
    expect(screen.getByTestId('url')).toHaveTextContent('/items?extra=stay&q=web');

    // Sequential setFilter calls in the same handler both take effect
    fireEvent.click(screen.getByRole('button', { name: 'Set Both Sequential' }));
    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toMatchObject({
      q: 'web ',
      state: 'CRITICAL',
      unhandled: true,
    });
    const urlAfterSeq = screen.getByTestId('url').textContent;
    expect(urlAfterSeq).toContain('extra=stay');
    expect(urlAfterSeq).toContain('q=web');
    expect(urlAfterSeq).toContain('state=CRITICAL');
    expect(urlAfterSeq).toContain('unhandled=true');

    // Batch setFilters updates multiple keys at once
    fireEvent.click(screen.getByRole('button', { name: 'Batch Patch' }));
    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toMatchObject({
      groupBy: 'hostgroup',
      radius: 4,
    });

    // resetFilters restores defaults and removes managed params while keeping unmanaged `extra=stay`
    fireEvent.click(screen.getByRole('button', { name: 'Reset' }));
    expect(screen.getByTestId('url')).toHaveTextContent('/items?extra=stay');
    expect(JSON.parse(screen.getByTestId('filters').textContent || '{}')).toEqual({
      q: '',
      state: '',
      unhandled: false,
      groupBy: 'realm',
      radius: 2,
    });
  });
});
