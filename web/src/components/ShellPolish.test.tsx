// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import type { AuthUser } from '../api/types';
import { setLocale } from '../i18n/i18n';
import { THEME_STORAGE_KEY, setDarkTheme } from '../utils/theme';
import { GlobalSearchModal } from './GlobalSearchModal';
import { msg } from '../i18n/i18n';
import { AlertSummaryTab } from './reports/AlertSummaryTab';
import { AvailabilityTab } from './reports/AvailabilityTab';
import { SlaComplianceTab } from './reports/SlaComplianceTab';
import { BusinessIndicatorsPage } from '../pages/BusinessIndicatorsPage';
import { DowntimesPage } from '../pages/DowntimesPage';
import { EventConsolePage } from '../pages/EventConsolePage';
import { HostsPage } from '../pages/HostsPage';
import { LoginPage } from '../pages/LoginPage';
import { PacksPage } from '../pages/PacksPage';

const admin: AuthUser = { id: 1, username: 'admin', role: 'admin', display_name: 'Admin' };

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{pathname + decodeURIComponent(search)}</output>;
};

function renderAt(ui: React.ReactNode, path = '/') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <Where />
        {ui}
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(async () => {
  vi.restoreAllMocks();
  localStorage.clear();
  setDarkTheme(true);
  await setLocale('en');
});

describe('LoginPage theme toggle & light-theme parity', () => {
  it('honors and toggles light/dark theme beside LanguageSelect', () => {
    vi.spyOn(api, 'oidcConfig').mockResolvedValue({ enabled: false, provider_name: '', login_url: '' });
    setDarkTheme(false);
    renderAt(<LoginPage onLogin={vi.fn()} />, '/login');

    expect(document.documentElement.classList.contains('dark')).toBe(false);
    const toggle = screen.getByRole('button', { name: 'Switch to dark theme' });
    fireEvent.click(toggle);
    expect(document.documentElement.classList.contains('dark')).toBe(true);
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('dark');
  });
});

describe('Quick-inspect & false-link fixes', () => {
  it('opens inspector from quick-inspect button on HostsPage without leaving /hosts', async () => {
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [
        {
          name: 'web-01',
          alias: 'Web 01',
          address: '10.0.0.10',
          realm: 'All',
          state: 0,
          state_type: 1,
          attempt: 1,
          max_attempts: 3,
          output: 'OK',
          acknowledged: false,
          in_downtime: false,
          flapping: false,
          active_checks_enabled: true,
          passive_checks_enabled: true,
          notifications_enabled: true,
          business_impact: 3,
          effective_business_impact: 3,
          is_problem: false,
          is_impact: false,
          latency_ms: 1,
          execution_time_ms: 3,
          percent_state_change: 0,
          updated_at: '2027-01-01T10:00:00Z',
        },
      ],
      total: 1,
      limit: 100,
    });
    renderAt(<HostsPage user={admin} />, '/hosts');

    const inspectBtn = await screen.findByRole('button', { name: 'Inspect web-01' });
    fireEvent.click(inspectBtn);
    expect(screen.getByTestId('where')).toHaveTextContent('/hosts?inspect=object?host=web-01');
  });

  it('renders clickable InspectLink targets on DowntimesPage, AvailabilityTab, AlertSummaryTab, and BusinessIndicatorsPage', async () => {
    vi.spyOn(api, 'listDowntimes').mockResolvedValue([
      {
        id: 'dt-1',
        object_type: 'host',
        host_name: 'db-01',
        author: 'admin',
        comment: 'Patching',
        start_time: '2027-01-01T10:00:00Z',
        end_time: '2027-01-01T12:00:00Z',
        active: true,
        cancelled: false,
        created_at: '2027-01-01T09:55:00Z',
      },
    ]);
    const dtView = renderAt(<DowntimesPage user={admin} />, '/downtimes');
    expect(await screen.findByRole('link', { name: 'db-01' })).toHaveAttribute(
      'href',
      expect.stringContaining('inspect=object'),
    );
    dtView.unmount();

    const availView = renderAt(
      <AvailabilityTab
        range="24h"
        includeSoft={false}
        onToggleIncludeSoft={vi.fn()}
        isLoading={false}
        isError={false}
        error={null}
        onRetry={vi.fn()}
        data={{
          from: '2027-01-01T00:00:00Z',
          to: '2027-01-02T00:00:00Z',
          include_soft: false,
          items: [
            {
              object_type: 'service',
              host_name: 'web-01',
              service_desc: 'HTTP',
              total_seconds: 86400,
              state_seconds: { OK: 86400 },
              state_percent: { OK: 100 },
              scheduled_downtime_seconds: 0,
              scheduled_downtime_percent: 0,
              indeterminate_seconds: 0,
              indeterminate_percent: 0,
              availability_percent: 100,
              transitions: 0,
            },
          ],
        }}
      />,
      '/reports',
    );
    expect(screen.getByRole('link', { name: 'web-01 / HTTP' })).toHaveAttribute(
      'href',
      expect.stringContaining('inspect=object'),
    );
    availView.unmount();

    const summaryView = renderAt(
      <AlertSummaryTab
        isLoading={false}
        isError={false}
        error={null}
        onRetry={vi.fn()}
        data={{
          from: '2027-01-01T00:00:00Z',
          to: '2027-01-02T00:00:00Z',
          total: 1,
          items: [
            {
              object_type: 'host',
              host_name: 'gw-01',
              total_alerts: 1,
              hard_alerts: 1,
              soft_alerts: 0,
              counts: { DOWN: 1 },
              last_alert_at: '2027-01-01T10:00:00Z',
            },
          ],
        }}
      />,
      '/reports?tab=summary',
    );
    expect(screen.getByRole('link', { name: 'gw-01' })).toHaveAttribute(
      'href',
      expect.stringContaining('inspect=object'),
    );
    summaryView.unmount();

    vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [
        {
          host_name: 'biz',
          description: 'Checkout',
          display_name: 'Checkout',
          realm: 'All',
          state: 0,
          state_type: 1,
          attempt: 1,
          max_attempts: 3,
          output: 'OK',
          acknowledged: false,
          in_downtime: false,
          flapping: false,
          active_checks_enabled: true,
          passive_checks_enabled: true,
          notifications_enabled: true,
          business_impact: 5,
          effective_business_impact: 5,
          is_problem: false,
          is_impact: false,
          bp_rule: 'web-01,HTTP',
          latency_ms: 1,
          execution_time_ms: 2,
          percent_state_change: 0,
          updated_at: '2027-01-01T10:00:00Z',
        },
      ],
      total: 1,
      limit: 100,
    });
    renderAt(<BusinessIndicatorsPage user={admin} />, '/business-indicators');
    expect(await screen.findByRole('link', { name: 'biz / Checkout' })).toHaveAttribute(
      'href',
      expect.stringContaining('inspect=object'),
    );
  });
});

describe('French i18n enum translation fixes', () => {
  it('translates GlobalSearchModal kind, PacksPage all pill, EventConsolePage kind, and SlaComplianceTab status in French', async () => {
    await setLocale('fr');

    const searchView = renderAt(
      <GlobalSearchModal open onClose={vi.fn()} navItems={[{ to: '/hosts', label: msg('Hosts') }]} />,
    );
    expect(screen.getByText('page')).toBeInTheDocument();
    searchView.unmount();

    vi.spyOn(api, 'listPacks').mockResolvedValue([
      {
        name: 'http',
        version: '1.0.0',
        description: 'HTTP checks',
        category: 'web',
        tags: [],
        files: {},
        installed: false,
      },
    ]);
    const packsView = renderAt(<PacksPage user={admin} />, '/packs');
    expect(await screen.findByRole('button', { name: 'Tous' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'all' })).not.toBeInTheDocument();
    packsView.unmount();

    vi.spyOn(enterpriseApi, 'events').mockResolvedValue({
      total: 1,
      open_problems_count: 0,
      events: [
        {
          id: 'ev-1',
          kind: 'state_change',
          object_type: 'host',
          host_name: 'web-01',
          state: 'DOWN',
          message: 'timeout',
          occurred_at: '2027-01-01T10:00:00Z',
        },
      ],
    });
    const eventsView = renderAt(<EventConsolePage user={admin} />, '/events');
    await waitFor(() => {
      expect(screen.getByText('Changement d’état')).toBeInTheDocument();
    });
    eventsView.unmount();

    renderAt(
      <SlaComplianceTab
        slaWindow="30d"
        simulateDefaultTarget={false}
        onToggleSimulateDefaultTarget={vi.fn()}
        slaTargetPct={99.5}
        onChangeSlaTargetPct={vi.fn()}
        includeSoft={false}
        onToggleIncludeSoft={vi.fn()}
        selectedTrendTarget={null}
        onSelectTrendTarget={vi.fn()}
        compliance={{
          isLoading: false,
          isError: false,
          error: null,
          refetch: vi.fn().mockResolvedValue(undefined),
          data: {
            from: '2027-01-01T00:00:00Z',
            to: '2027-01-31T00:00:00Z',
            summary: { total: 1, met: 0, warning: 0, breached: 1 },
            alerts: [],
            items: [
              {
                object_type: 'host',
                host_name: 'db-01',
                status: 'breached',
                target_pct: 99.9,
                warning_threshold_pct: 99.95,
                actual_pct: 98.5,
                margin_pct: -1.4,
                total_seconds: 86400,
                known_seconds: 86400,
                unplanned_downtime_seconds: 1296,
                error_budget_seconds: 86,
                downtime_budget_remaining_seconds: 0,
                scheduled_downtime_seconds: 0,
                indeterminate_seconds: 0,
                transitions: 1,
                window: '30d',
                configured: true,
              },
            ],
          },
        }}
        trend={{
          isLoading: false,
          isError: false,
          error: null,
          refetch: vi.fn().mockResolvedValue(undefined),
          data: { from: '2027-01-01T00:00:00Z', to: '2027-01-31T00:00:00Z', window: '30d', points: [] },
        }}
      />,
      '/reports?tab=compliance',
    );
    expect(screen.getAllByText('Dépassés').length).toBeGreaterThanOrEqual(2);
    expect(screen.queryByText('breached')).not.toBeInTheDocument();
  });
});
