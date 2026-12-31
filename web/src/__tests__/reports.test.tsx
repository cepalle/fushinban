// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ReportsPage } from '../pages/ReportsPage';
import { DowntimesPage } from '../pages/DowntimesPage';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { buildAvailabilityCsv, buildSLAComplianceCsv } from '../utils/bulkActions';

function renderWithClient(ui: React.ReactElement) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('ReportsPage & DowntimesPage', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('builds formula-safe availability CSV', () => {
    const csv = buildAvailabilityCsv([
      {
        object_type: 'service',
        host_name: 'web-01',
        service_desc: '=HTTP',
        total_seconds: 3600,
        state_seconds: { OK: 3000, WARNING: 0, CRITICAL: 600, UNKNOWN: 0 },
        state_percent: { OK: 83.33, WARNING: 0, CRITICAL: 16.67, UNKNOWN: 0 },
        scheduled_downtime_seconds: 0,
        scheduled_downtime_percent: 0,
        indeterminate_seconds: 0,
        indeterminate_percent: 0,
        availability_percent: 83.33,
        transitions: 2,
      },
    ]);
    expect(csv).toContain("'=HTTP");
    expect(csv).toContain('83.33');
  });

  it('renders Availability, Summary, and Histogram tabs in ReportsPage', async () => {
    vi.spyOn(api, 'availabilityReport').mockResolvedValue({
      from: '2026-04-08T12:00:00Z',
      to: '2026-04-09T12:00:00Z',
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
    });
    vi.spyOn(api, 'alertSummaryReport').mockResolvedValue({
      from: '2026-04-08T12:00:00Z',
      to: '2026-04-09T12:00:00Z',
      total: 3,
      items: [
        {
          object_type: 'service',
          host_name: 'web-01',
          service_desc: 'HTTP',
          total_alerts: 3,
          hard_alerts: 2,
          soft_alerts: 1,
          counts: { CRITICAL: 2, WARNING: 1 },
          last_alert_at: '2026-04-09T11:00:00Z',
        },
      ],
    });
    vi.spyOn(api, 'histogramReport').mockResolvedValue({
      from: '2026-04-08T12:00:00Z',
      to: '2026-04-09T12:00:00Z',
      bucket: 'hour',
      total: 3,
      buckets: [
        {
          timestamp: '2026-04-09T11:00:00Z',
          label: '2026-04-09 11:00',
          total: 3,
          counts: { CRITICAL: 2, WARNING: 1 },
        },
      ],
    });

    renderWithClient(<ReportsPage />);
    await waitFor(() => {
      expect(screen.getByText('web-01 / HTTP')).toBeInTheDocument();
      expect(screen.getAllByText('100.00%').length).toBeGreaterThanOrEqual(1);
    });

    fireEvent.click(screen.getByRole('tab', { name: 'Alert Summary' }));
    await waitFor(() => {
      expect(screen.getByText('CRITICAL: 2')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('tab', { name: 'Histogram' }));
    await waitFor(() => {
      expect(screen.getByTestId('reports-histogram-svg')).toBeInTheDocument();
    });
  });

  it('renders SLA Compliance with configured targets only by default and trend chart', async () => {
    const slaSpy = vi.spyOn(enterpriseApi, 'slaCompliance').mockResolvedValue({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-31T00:00:00Z',
      summary: { total: 1, met: 1, warning: 0, breached: 0 },
      items: [
        {
          object_type: 'service',
          host_name: 'pay-01',
          service_desc: 'Checkout',
          status: 'met',
          target_pct: 99.9,
          warning_threshold_pct: 99.95,
          actual_pct: 99.97,
          margin_pct: 0.07,
          total_seconds: 86400,
          known_seconds: 86400,
          unplanned_downtime_seconds: 26,
          error_budget_seconds: 86,
          downtime_budget_remaining_seconds: 60,
          scheduled_downtime_seconds: 0,
          indeterminate_seconds: 0,
          transitions: 1,
          window: 'month',
          period: 'workhours',
          configured: true,
        },
      ],
      alerts: [],
    });
    vi.spyOn(enterpriseApi, 'slaTrend').mockResolvedValue({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-31T00:00:00Z',
      window: '30d',
      points: [
        {
          day: '2027-03-30T00:00:00Z',
          object_type: 'service',
          host_name: 'pay-01',
          service_desc: 'Checkout',
          time_period: 'workhours',
          total_seconds: 28800,
          available_seconds: 28780,
          unplanned_downtime_seconds: 20,
          scheduled_downtime_seconds: 0,
          indeterminate_seconds: 0,
          transitions: 1,
        },
      ],
    });

    const csv = buildSLAComplianceCsv([
      {
        object_type: 'service',
        host_name: 'pay-01',
        service_desc: '=Checkout',
        status: 'met',
        actual_pct: 99.97,
        target_pct: 99.9,
        margin_pct: 0.07,
        window: 'month',
        period: 'workhours',
        downtime_budget_remaining_seconds: 60,
        unplanned_downtime_seconds: 26,
        configured: true,
      },
    ]);
    expect(csv).toContain("'=Checkout");

    renderWithClient(<ReportsPage />);
    fireEvent.click(screen.getByRole('tab', { name: 'SLA Compliance' }));
    await waitFor(() => {
      expect(screen.getByText('pay-01')).toBeInTheDocument();
      expect(screen.getByText('workhours')).toBeInTheDocument();
      expect(screen.getByTestId('sla-trend-svg')).toBeInTheDocument();
    });
    expect(slaSpy).toHaveBeenCalledWith(expect.objectContaining({ target_pct: undefined }));
  });

  it('lists global downtimes, comments, and acknowledgements in DowntimesPage', async () => {
    vi.spyOn(api, 'listDowntimes').mockResolvedValue([
      {
        id: 'dt-1',
        object_type: 'host',
        host_name: 'web-01',
        author: 'admin',
        comment: 'Planned upgrade',
        start_time: '2026-04-09T10:00:00Z',
        end_time: '2026-04-09T12:00:00Z',
        active: true,
        cancelled: false,
        created_at: '2026-04-09T09:55:00Z',
      },
    ]);
    vi.spyOn(api, 'listComments').mockResolvedValue([
      {
        id: 'c-1',
        object_type: 'host',
        host_name: 'web-01',
        author: 'admin',
        content: 'Investigating spike',
        persistent: false,
        created_at: '2026-04-09T10:05:00Z',
      },
    ]);
    vi.spyOn(api, 'listAcknowledgements').mockResolvedValue([
      {
        id: 'a-1',
        object_type: 'service',
        host_name: 'web-01',
        service_desc: 'HTTP',
        author: 'admin',
        comment: 'On it',
        sticky: true,
        persistent: false,
        notify: false,
        active: true,
        created_at: '2026-04-09T10:10:00Z',
      },
    ]);
    const cancelSpy = vi.spyOn(api, 'cancelDowntime').mockResolvedValue({ ok: true });

    renderWithClient(
      <DowntimesPage user={{ id: 1, username: 'admin', role: 'admin', display_name: 'Admin' }} />,
    );

    await waitFor(() => {
      expect(screen.getByText('Planned upgrade')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(cancelSpy).toHaveBeenCalledWith('dt-1', 'web-01');
    });

    fireEvent.click(screen.getByRole('tab', { name: 'Comments' }));
    await waitFor(() => {
      expect(screen.getByText('Investigating spike')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('tab', { name: 'Acknowledgements' }));
    await waitFor(() => {
      expect(screen.getByText('On it')).toBeInTheDocument();
    });
  });
});
