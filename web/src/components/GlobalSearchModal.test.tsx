// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { exploreApi } from '../api/explore';
import { msg, setLocale } from '../i18n/i18n';
import { GlobalSearchModal, type ShellPaletteActions } from './GlobalSearchModal';
import { PALETTE_RECENT_STORAGE_KEY } from './commandPalette';

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{pathname + decodeURIComponent(search)}</output>;
};

const NAV_ITEMS = [
  { to: '/', label: msg('Overview') },
  { to: '/problems', label: msg('Root Problems') },
  { to: '/hosts', label: msg('Hosts') },
];

function renderPalette(
  props: {
    open?: boolean;
    onClose?: () => void;
    shellActions?: ShellPaletteActions;
  } = {},
  initialPath = '/problems',
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const onClose = props.onClose ?? vi.fn();
  const shellActions: ShellPaletteActions = props.shellActions ?? {
    isDark: true,
    onToggleTheme: vi.fn(),
    sidebarCollapsed: false,
    onToggleSidebar: vi.fn(),
    onOpenShortcuts: vi.fn(),
  };
  const view = render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialPath]}>
        <Where />
        <GlobalSearchModal
          open={props.open ?? true}
          onClose={onClose}
          navItems={NAV_ITEMS}
          shellActions={shellActions}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...view, qc, onClose, shellActions };
}

afterEach(async () => {
  vi.restoreAllMocks();
  localStorage.clear();
  document.documentElement.classList.remove('fushinban-wall-mode');
  await act(async () => {
    await setLocale('en');
  });
});

describe('Operator Command Palette (GlobalSearchModal)', () => {
  it('executes > Quick Actions (theme, wall mode, EN/FR switch, sidebar rail, shortcuts, refresh)', async () => {
    const { onClose, shellActions, qc } = renderPalette();
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries');
    const input = screen.getByLabelText('Search pages, hosts, and services');

    // Toggle theme
    fireEvent.change(input, { target: { value: '>theme' } });
    fireEvent.click(screen.getByRole('button', { name: /Switch to light theme/i }));
    expect(shellActions.onToggleTheme).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);

    // Toggle Wall Mode
    fireEvent.change(input, { target: { value: '>wall' } });
    fireEvent.click(screen.getByRole('button', { name: /Wall Mode/i }));
    expect(document.documentElement.classList.contains('fushinban-wall-mode')).toBe(true);

    // Toggle Sidebar Rail
    fireEvent.change(input, { target: { value: '>sidebar' } });
    fireEvent.click(screen.getByRole('button', { name: /Collapse sidebar/i }));
    expect(shellActions.onToggleSidebar).toHaveBeenCalledTimes(1);

    // Open Keyboard Shortcuts
    fireEvent.change(input, { target: { value: '>shortcuts' } });
    fireEvent.click(screen.getByRole('button', { name: /Keyboard Shortcuts/i }));
    expect(shellActions.onOpenShortcuts).toHaveBeenCalledTimes(1);

    // Refresh Data
    fireEvent.change(input, { target: { value: '>refresh' } });
    fireEvent.click(screen.getByRole('button', { name: /Refresh Data/i }));
    expect(invalidateSpy).toHaveBeenCalled();

    // Switch EN -> FR
    fireEvent.change(input, { target: { value: '>french' } });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /Switch language to French/i }));
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(document.documentElement.lang).toBe('fr');
    });
  });

  it('loads unhandled root problems on ! prefix and inspects in place via Shift+Enter or PanelRightOpen icon', async () => {
    const problemsSpy = vi.spyOn(exploreApi, 'problems').mockResolvedValue({
      items: [
        {
          object_type: 'service',
          host_name: 'payment-gw-01',
          service_desc: 'TLS Cert',
          realm: 'EU-West',
          state: 'CRITICAL',
          state_type: 1,
          output: 'Expiring soon',
          acknowledged: false,
          in_downtime: false,
          flapping: false,
          business_impact: 5,
          effective_business_impact: 5,
          impacts: [],
        },
      ],
      total: 1,
      limit: 12,
    });

    renderPalette({}, '/problems');
    const input = screen.getByLabelText('Search pages, hosts, and services');
    fireEvent.change(input, { target: { value: '!payment' } });

    await waitFor(() => {
      expect(problemsSpy).toHaveBeenCalledWith(
        expect.objectContaining({ unhandled: true, q: 'payment', limit: 12 }),
      );
    });
    const inspectBtn = await screen.findByRole('button', {
      name: 'Inspect payment-gw-01 / TLS Cert',
    });

    // Substring match is highlighted via safe <mark> span.
    const listbox = screen.getByRole('listbox', { name: 'Quick search results' });
    const mark = listbox.querySelector('mark');
    expect(mark).not.toBeNull();
    expect(mark?.textContent).toBe('payment');

    // Shift+Enter opens in InspectorPanel without leaving /problems.
    fireEvent.keyDown(input, { key: 'Enter', shiftKey: true });
    expect(screen.getByTestId('where')).toHaveTextContent(
      '/problems?inspect=object?host=payment-gw-01&service=TLS+Cert',
    );

    // Row PanelRightOpen button also inspects directly.
    fireEvent.click(inspectBtn);
    expect(screen.getByTestId('where')).toHaveTextContent(
      '/problems?inspect=object?host=payment-gw-01&service=TLS+Cert',
    );
  });

  it('filters g: groups/realms and d: dashboards, persists recent items, and guards stationary pointer hover', async () => {
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: ['EU-West'],
      host_groups: ['web-tier'],
      service_groups: ['databases'],
    });
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([
      {
        id: 'noc-1',
        name: 'NOC Executive',
        kind: 'portal',
        owner: 'alice',
        shared: true,
        filters: {},
        layout: {},
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
    ]);

    const { rerender } = renderPalette({}, '/');
    const input = screen.getByLabelText('Search pages, hosts, and services');

    // g: Groups & Realms -> quick-inspect group in place
    fireEvent.change(input, { target: { value: 'g:web' } });
    const inspectGroupBtn = await screen.findByRole('button', { name: 'Inspect web-tier' });
    fireEvent.click(inspectGroupBtn);
    expect(screen.getByTestId('where')).toHaveTextContent('/?inspect=group?hostgroup=web-tier');

    // Recent item persisted in localStorage
    expect(localStorage.getItem(PALETTE_RECENT_STORAGE_KEY)).toContain('web-tier');

    // d: Dashboards -> navigate to /portals?view=noc-1
    fireEvent.change(input, { target: { value: 'd:NOC' } });
    fireEvent.click(await screen.findByText('NOC Executive'));
    expect(screen.getByTestId('where')).toHaveTextContent('/portals?view=noc-1');

    // Reopen palette: Recent section shows recorded entries, and stationary pointer does not fight ArrowDown
    rerender(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/']}>
          <Where />
          <GlobalSearchModal open={false} onClose={vi.fn()} navItems={NAV_ITEMS} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    rerender(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/']}>
          <Where />
          <GlobalSearchModal open onClose={vi.fn()} navItems={NAV_ITEMS} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const reopenedInput = screen.getByLabelText('Search pages, hosts, and services');
    const listbox = screen.getByRole('listbox', { name: 'Quick search results' });
    expect(within(listbox).getByText('Recent')).toBeInTheDocument();

    const options = within(listbox).getAllByRole('option');
    const firstOption = options[0];
    const secondOption = options[1];
    if (!firstOption || !secondOption) {
      throw new Error('Expected at least two options in reopened palette');
    }
    expect(firstOption).toHaveAttribute('aria-selected', 'true');

    // Prime pointer position on option 0
    fireEvent.mouseMove(firstOption, { clientX: 120, clientY: 160 });
    // ArrowDown moves selection to option 1
    fireEvent.keyDown(reopenedInput, { key: 'ArrowDown' });
    expect(secondOption).toHaveAttribute('aria-selected', 'true');
    // Stationary mouseMove at same coordinates must NOT hijack selection back to option 0
    fireEvent.mouseMove(firstOption, { clientX: 120, clientY: 160 });
    expect(secondOption).toHaveAttribute('aria-selected', 'true');
    // Real pointer movement DOES update selection
    fireEvent.mouseMove(firstOption, { clientX: 125, clientY: 162 });
    expect(firstOption).toHaveAttribute('aria-selected', 'true');
  });
});
