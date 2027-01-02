// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import type { AuthUser, OverviewStats } from '../api/types';
import { docsUrl } from '../utils/docsUrl';
import { HelpLink } from './HelpLink';
import { Layout } from './Layout';
import { SIDEBAR_COLLAPSED_STORAGE_KEY, parseSidebarCollapsed } from './navigation';
import { ShortcutsModal } from './ShortcutsModal';
import { ToastBanner } from './ToastBanner';
import { WallModeButton } from './WallModeButton';

const admin: AuthUser = { id: 1, username: 'admin', role: 'admin', display_name: 'Admin' };

const overview: OverviewStats = {
  total_hosts: 1,
  total_services: 1,
  hosts_by_state: { UP: 1 },
  services_by_state: { OK: 1 },
  root_problems: 0,
  impacted_nodes: 0,
  unhandled_problems: 0,
  bp_rule_services: 0,
  daemons_healthy: 6,
  daemons_total: 6,
  top_impacts: [],
  storage_backend: 'PostgreSQL 16',
};

function renderShell(child: React.ReactNode = <input aria-label="Filter box" />) {
  vi.spyOn(api, 'overview').mockResolvedValue(overview);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/']}>
        <Routes>
          <Route element={<Layout user={admin} onLogout={vi.fn()} streamStatus="live" />}>
            <Route index element={child} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  document.documentElement.classList.remove('fushinban-wall-mode');
});

describe('docsUrl & HelpLink', () => {
  it('builds EN and FR doc URLs with localized anchors', () => {
    expect(docsUrl('en')).toBe('https://cepalle.github.io/fushinban/docs/');
    expect(docsUrl('fr')).toBe('https://cepalle.github.io/fushinban/fr/docs/');
    expect(
      docsUrl('en', 'configuration', { en: 'business-services', fr: 'services-métier' }),
    ).toBe('https://cepalle.github.io/fushinban/docs/configuration/#business-services');
    expect(
      docsUrl('fr', 'configuration', { en: 'business-services', fr: 'services-métier' }),
    ).toBe('https://cepalle.github.io/fushinban/fr/docs/configuration/#services-métier');
  });

  it('renders an external documentation link with accessible name', () => {
    render(<HelpLink page="integrations" anchor={{ en: 'livestatus', fr: 'livestatus' }} topic="Livestatus" />);
    const link = screen.getByRole('link', { name: 'Documentation: Livestatus' });
    expect(link).toHaveAttribute('href', 'https://cepalle.github.io/fushinban/docs/integrations/#livestatus');
    expect(link).toHaveAttribute('target', '_blank');
  });
});

describe('ShortcutsModal & Layout shell polish', () => {
  it('renders keyboard shortcut categories and closes cleanly', () => {
    const onClose = vi.fn();
    render(<ShortcutsModal open onClose={onClose} />);
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText('Keyboard Shortcuts')).toBeInTheDocument();
    expect(within(dialog).getByText('Global Navigation')).toBeInTheDocument();
    expect(within(dialog).getByText('Details Panel')).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('opens ShortcutsModal on ? outside inputs, ignores ? while typing, and supports sidebar rail + preferences popover + Wall Mode HUD', () => {
    expect(parseSidebarCollapsed(null)).toBe(false);
    expect(parseSidebarCollapsed('1')).toBe(true);

    renderShell(
      <div>
        <input aria-label="Filter box" />
        <WallModeButton />
      </div>,
    );

    // Typing `?` inside an input must not open ShortcutsModal
    const input = screen.getByLabelText('Filter box');
    fireEvent.keyDown(input, { key: '?' });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();

    // Pressing `?` outside inputs opens ShortcutsModal
    fireEvent.keyDown(window, { key: '?' });
    expect(screen.getByRole('dialog')).toHaveTextContent('Keyboard Shortcuts');
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();

    // Sidebar collapse-to-rail toggle persists in localStorage
    const toggle = screen.getByTestId('sidebar-collapse-toggle');
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY)).toBe('1');

    // Consolidated Preferences popover exposes Date format, Theme, Language, Shortcuts & Docs
    fireEvent.click(screen.getByRole('button', { name: /User preferences and menu/i }));
    const popover = screen.getByTestId('preferences-popover');
    expect(within(popover).getByLabelText('Date format')).toBeInTheDocument();
    expect(within(popover).getByRole('link', { name: 'Documentation' })).toHaveAttribute(
      'href',
      'https://cepalle.github.io/fushinban/docs/',
    );
    fireEvent.click(within(popover).getByRole('button', { name: /Keyboard Shortcuts/i }));
    expect(screen.getByRole('dialog')).toHaveTextContent('Keyboard Shortcuts');
    fireEvent.keyDown(document, { key: 'Escape' });

    // Wall Mode HUD appears when Wall Mode activates and exits cleanly
    expect(screen.queryByTestId('wall-mode-hud')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Wall Mode' }));
    const hud = screen.getByTestId('wall-mode-hud');
    expect(within(hud).getByTestId('wall-mode-stream-pill')).toHaveTextContent('LIVE SSE');
    fireEvent.click(within(hud).getByRole('button', { name: 'Exit Wall Mode' }));
    expect(screen.queryByTestId('wall-mode-hud')).not.toBeInTheDocument();
  });

  it('wraps long ToastBanner messages without single-line truncation and exposes full title', () => {
    const longMsg = 'Validation failed on line 42: unknown directive foo_bar_baz_qux in host template web-default';
    render(<ToastBanner notice={{ kind: 'error', message: longMsg }} onDismiss={vi.fn()} />);
    const textEl = screen.getByText(longMsg);
    expect(textEl).toHaveAttribute('title', longMsg);
    expect(textEl).toHaveClass('break-words');
    expect(textEl).toHaveClass('line-clamp-2');
    expect(textEl).not.toHaveClass('truncate');
  });
});
