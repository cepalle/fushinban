// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { api } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import { ReportsPage } from '../../pages/ReportsPage';
import { HistoryPage } from '../../pages/HistoryPage';
import { AvailabilityTab } from './AvailabilityTab';
import { HistogramTab } from './HistogramTab';
import { SlaComplianceTab } from './SlaComplianceTab';

const LocationProbe: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="loc">{pathname + search}</output>;
};

function renderAt(ui: React.ReactElement, initialPath = '/reports') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialPath]}>
        <LocationProbe />
        {ui}
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('SlaComplianceTab, HistogramTab & AvailabilityTab visual overhaul', () => {
  it('colors SLA bars against actual target, shows target line + instant popover (no <title>), formats error budgets, and links to Outage History', () => {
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
            from: '2027-03-01T00:00:00Z',
            to: '2027-03-31T00:00:00Z',
            summary: { total: 2, met: 1, warning: 0, breached: 1 },
            alerts: [],
            items: [
              {
                object_type: 'service',
                host_name: 'pay-01',
                service_desc: 'Checkout',
                status: 'breached',
                target_pct: 99.95,
                warning_threshold_pct: 99.98,
                actual_pct: 99.9,
                margin_pct: -0.05,
                total_seconds: 86400,
                known_seconds: 86400,
                unplanned_downtime_seconds: 86,
                error_budget_seconds: 43,
                downtime_budget_remaining_seconds: 1420,
                scheduled_downtime_seconds: 0,
                indeterminate_seconds: 0,
                transitions: 2,
                window: '30d',
                configured: true,
              },
              {
                object_type: 'host',
                host_name: 'api-01',
                status: 'met',
                target_pct: 99.95,
                warning_threshold_pct: 99.98,
                actual_pct: 100,
                margin_pct: 0.05,
                total_seconds: 86400,
                known_seconds: 86400,
                unplanned_downtime_seconds: 0,
                error_budget_seconds: 43200,
                downtime_budget_remaining_seconds: 43200,
                scheduled_downtime_seconds: 0,
                indeterminate_seconds: 0,
                transitions: 0,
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
          data: {
            from: '2027-03-01T00:00:00Z',
            to: '2027-03-31T00:00:00Z',
            window: '30d',
            points: [
              {
                day: '2027-03-29T00:00:00Z',
                object_type: 'service',
                host_name: 'pay-01',
                service_desc: 'Checkout',
                time_period: '24x7',
                total_seconds: 100_000,
                available_seconds: 99_900, // 99.90% -> breaches 99.95% target!
                unplanned_downtime_seconds: 100,
                scheduled_downtime_seconds: 0,
                indeterminate_seconds: 0,
                transitions: 1,
              },
              {
                day: '2027-03-30T00:00:00Z',
                object_type: 'service',
                host_name: 'pay-01',
                service_desc: 'Checkout',
                time_period: '24x7',
                total_seconds: 100_000,
                available_seconds: 100_000,
                unplanned_downtime_seconds: 0,
                scheduled_downtime_seconds: 0,
                indeterminate_seconds: 0,
                transitions: 0,
              },
            ],
          },
        }}
      />,
      '/reports?tab=compliance',
    );

    const svg = screen.getByTestId('sla-trend-svg');
    // No slow native <title> elements; interactive popover is used instead
    expect(svg.querySelectorAll('title')).toHaveLength(0);
    // Target reference line & label are rendered
    expect(screen.getByTestId('sla-target-line')).toBeInTheDocument();
    expect(screen.getByTestId('sla-target-label')).toHaveTextContent('99.95%');

    // First bar (99.90%) breaches 99.95% target -> rose red (#f43f5e)
    const bars = svg.querySelectorAll('rect');
    expect(bars).toHaveLength(2);
    expect(bars[0]?.getAttribute('fill')).toBe('#f43f5e');
    expect(bars[1]?.getAttribute('fill')).toBe('#10b981');

    // Hovering first bar opens instant theme-aware popover with formatted duration
    const firstBar = bars[0];
    if (!firstBar) throw new Error('expected first SLA trend bar');
    fireEvent.mouseEnter(firstBar);
    const popover = screen.getByTestId('sla-trend-tooltip');
    expect(popover).toHaveTextContent('2027-03-29');
    expect(popover).toHaveTextContent('99.90%');
    expect(popover).toHaveTextContent('1m');

    // Human-readable error budgets (1420s -> 23m, 43200s -> 12h 0m) instead of raw seconds
    expect(screen.getByText('23m')).toBeInTheDocument();
    expect(screen.getByText('12h 0m')).toBeInTheDocument();
    expect(screen.queryByText('1420s')).not.toBeInTheDocument();
    expect(screen.queryByText('43200s')).not.toBeInTheDocument();

    // Outage history drill-down link includes host, service, from, and to
    const historyLink = screen.getByRole('link', { name: 'Outage history for pay-01 / Checkout' });
    expect(historyLink).toHaveAttribute(
      'href',
      '/history?host=pay-01&service=Checkout&from=2027-03-01T00%3A00%3A00Z&to=2027-03-31T00%3A00%3A00Z',
    );
  });

  it('renders HistogramTab axes, gridlines, and instant hover/focus popover without native <title>', () => {
    renderAt(
      <HistogramTab
        bucket="hour"
        onChangeBucket={vi.fn()}
        isLoading={false}
        isError={false}
        error={null}
        onRetry={vi.fn()}
        data={{
          from: '2027-03-01T00:00:00Z',
          to: '2027-03-01T02:00:00Z',
          bucket: 'hour',
          total: 5,
          buckets: [
            {
              timestamp: '2027-03-01T00:00:00Z',
              label: '2027-03-01 00:00',
              total: 3,
              counts: { CRITICAL: 2, WARNING: 1 },
            },
            {
              timestamp: '2027-03-01T01:00:00Z',
              label: '2027-03-01 01:00',
              total: 2,
              counts: { OK: 2 },
            },
          ],
        }}
      />,
    );

    const svg = screen.getByTestId('reports-histogram-svg');
    expect(svg.querySelectorAll('title')).toHaveLength(0);
    // Focus activates keyboard roving popover
    fireEvent.focus(svg);
    const popover = screen.getByTestId('histogram-tooltip');
    expect(popover).toHaveTextContent('2027-03-01 01:00');
    fireEvent.keyDown(svg, { key: 'ArrowLeft' });
    expect(screen.getByTestId('histogram-tooltip')).toHaveTextContent('2027-03-01 00:00');
    expect(screen.getByTestId('histogram-tooltip')).toHaveTextContent('CRITICAL');
  });

  it('renders Outage History drill-down links on AvailabilityTab rows', () => {
    renderAt(
      <AvailabilityTab
        range="7d"
        includeSoft={false}
        onToggleIncludeSoft={vi.fn()}
        isLoading={false}
        isError={false}
        error={null}
        onRetry={vi.fn()}
        data={{
          from: '2027-03-01T00:00:00Z',
          to: '2027-03-08T00:00:00Z',
          include_soft: false,
          items: [
            {
              object_type: 'service',
              host_name: 'web-01',
              service_desc: 'HTTP',
              total_seconds: 604800,
              state_seconds: { OK: 600000, CRITICAL: 4800 },
              state_percent: { OK: 99.21, CRITICAL: 0.79 },
              scheduled_downtime_seconds: 0,
              scheduled_downtime_percent: 0,
              indeterminate_seconds: 0,
              indeterminate_percent: 0,
              availability_percent: 99.21,
              transitions: 3,
            },
          ],
        }}
      />,
    );

    const link = screen.getByRole('link', { name: 'Outage history for web-01 / HTTP' });
    expect(link).toHaveAttribute(
      'href',
      '/history?host=web-01&service=HTTP&from=2027-03-01T00%3A00%3A00Z&to=2027-03-08T00%3A00%3A00Z',
    );
  });

  it('syncs ReportsPage filters (tab, from, to, host, service, sla_target) with URL parameters', async () => {
    const slaSpy = vi.spyOn(enterpriseApi, 'slaCompliance').mockResolvedValue({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-15T00:00:00Z',
      summary: { total: 0, met: 0, warning: 0, breached: 0 },
      items: [],
      alerts: [],
    });
    vi.spyOn(enterpriseApi, 'slaTrend').mockResolvedValue({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-15T00:00:00Z',
      window: '30d',
      points: [],
    });
    const availSpy = vi.spyOn(api, 'availabilityReport').mockResolvedValue({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-15T00:00:00Z',
      include_soft: false,
      items: [],
    });

    renderAt(
      <ReportsPage />,
      '/reports?tab=compliance&from=2027-03-01T00:00:00Z&to=2027-03-15T00:00:00Z&host=pay-01&service=Checkout&sla_target=99.9',
    );

    await waitFor(() => {
      expect(slaSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          from: '2027-03-01T00:00:00Z',
          to: '2027-03-15T00:00:00Z',
          host: 'pay-01',
          service: 'Checkout',
          target_pct: 99.9,
        }),
      );
    });

    expect(screen.getByLabelText('Filter by host')).toHaveValue('pay-01');
    expect(screen.getByLabelText('Filter by service')).toHaveValue('Checkout');
    expect(screen.getByLabelText('Target (%)')).toHaveValue(99.9);

    // Switching back to Availability preserves host/service/from/to in URL & API call
    fireEvent.click(screen.getByRole('tab', { name: 'Availability / SLA' }));
    await waitFor(() => {
      expect(availSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          from: '2027-03-01T00:00:00Z',
          to: '2027-03-15T00:00:00Z',
          host: 'pay-01',
          service: 'Checkout',
        }),
      );
    });
    expect(screen.getByTestId('loc').textContent).toContain('host=pay-01');
    expect(screen.getByTestId('loc').textContent).toContain('service=Checkout');
  });

  it('consumes Outage History drill-down URL params (host, service, from, to) on HistoryPage', async () => {
    const historySpy = vi.spyOn(api, 'historyPage').mockResolvedValue({
      items: [],
      next_cursor: undefined,
    });

    renderAt(
      <HistoryPage user={{ id: 1, username: 'admin', role: 'admin', display_name: 'Admin' }} />,
      '/history?host=pay-01&service=Checkout&from=2027-03-01T00%3A00%3A00Z&to=2027-03-31T00%3A00%3A00Z',
    );

    await waitFor(() => {
      expect(historySpy).toHaveBeenCalledWith('state', '', 100, {
        cursor: undefined,
        offset: 0,
        host: 'pay-01',
        service: 'Checkout',
        from: '2027-03-01T00:00:00Z',
        to: '2027-03-31T00:00:00Z',
      });
    });

    expect(screen.getByText('host: pay-01')).toBeInTheDocument();
    expect(screen.getByText('Service: Checkout')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear host filter' })).toBeInTheDocument();
  });
});
