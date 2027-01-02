// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import {
  enterpriseApi,
  type SLABurnRateSummary,
  type SLAComplianceItem,
  type SLAComplianceResponse,
} from '../api/enterprise';
import { SLASummaryWidget } from '../components/portal/widgets/SLASummaryWidget';
import { SlaComplianceTab } from '../components/reports/SlaComplianceTab';
import { setDateFormat } from '../utils/dateFormat';

function renderWithProviders(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

function makeItem(overrides: Partial<SLAComplianceItem> = {}): SLAComplianceItem {
  return {
    object_type: 'service',
    host_name: 'web-01',
    service_desc: 'HTTP',
    status: 'met',
    target_pct: 99.9,
    warning_threshold_pct: 99.95,
    actual_pct: 99.97,
    margin_pct: 0.07,
    total_seconds: 2_592_000,
    known_seconds: 2_592_000,
    unplanned_downtime_seconds: 778,
    error_budget_seconds: 2592,
    downtime_budget_remaining_seconds: 1814,
    scheduled_downtime_seconds: 0,
    indeterminate_seconds: 0,
    transitions: 2,
    window: '30d',
    configured: true,
    ...overrides,
  };
}

function makeBurnRate(overrides: Partial<SLABurnRateSummary> = {}): SLABurnRateSummary {
  return {
    status: 'ok',
    burn_rate_1h: 0,
    burn_rate_6h: 0,
    burn_rate_24h: 0,
    avail_1h_pct: 100,
    avail_6h_pct: 100,
    avail_24h_pct: 100,
    error_budget_total_sec: 2592,
    error_budget_remaining_sec: 2592,
    error_budget_consumed_pct: 0,
    ...overrides,
  };
}

function renderSlaTab(data: SLAComplianceResponse) {
  return renderWithProviders(
    <SlaComplianceTab
      slaWindow="30d"
      simulateDefaultTarget={false}
      onToggleSimulateDefaultTarget={vi.fn()}
      slaTargetPct={99.9}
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
        data,
      }}
      trend={{
        isLoading: false,
        isError: false,
        error: null,
        refetch: vi.fn().mockResolvedValue(undefined),
        data: {
          from: data.from,
          to: data.to,
          window: '30d',
          points: [],
        },
      }}
    />,
  );
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  setDateFormat('iso8601');
});

describe('Cycle 5 Track C — Multi-Window SLO Burn-Rate & Error-Budget Exhaustion Forecast UI', () => {
  it('renders burn badges, threshold-colored multi-window multipliers, forecasts with timestamps, worst-first order, and interactive burn filter pill', () => {
    setDateFormat('strict-iso8601');

    const okItem = makeItem({
      host_name: 'static-01',
      service_desc: 'CDN',
      status: 'met',
      actual_pct: 100,
      margin_pct: 0.1,
      burn_rate: makeBurnRate({
        status: 'ok',
        burn_rate_1h: 0,
        burn_rate_6h: 0.2,
        burn_rate_24h: 0.4,
      }),
    });
    const slowBurnItem = makeItem({
      host_name: 'auth-01',
      service_desc: 'OAuth',
      status: 'warning',
      actual_pct: 99.92,
      margin_pct: 0.02,
      burn_rate: makeBurnRate({
        status: 'slow_burn',
        burn_rate_1h: 2.4,
        burn_rate_6h: 6.8,
        burn_rate_24h: 3.2,
        avail_1h_pct: 99.76,
        avail_6h_pct: 99.32,
        avail_24h_pct: 99.68,
        error_budget_remaining_sec: 900,
        error_budget_consumed_pct: 65.3,
        hours_to_exhaustion: 54,
        estimated_exhaustion_at: '2027-04-02T06:00:00Z',
      }),
    });
    const fastBurnItem = makeItem({
      host_name: 'pay-01',
      service_desc: 'Checkout',
      status: 'met',
      actual_pct: 99.96,
      margin_pct: 0.06,
      burn_rate: makeBurnRate({
        status: 'fast_burn',
        burn_rate_1h: 18.4,
        burn_rate_6h: 14.4,
        burn_rate_24h: 6.2,
        avail_1h_pct: 98.16,
        avail_6h_pct: 98.56,
        avail_24h_pct: 99.38,
        error_budget_remaining_sec: 640,
        error_budget_consumed_pct: 75.3,
        hours_to_exhaustion: 4.2,
        estimated_exhaustion_at: '2027-03-31T04:12:00Z',
      }),
    });
    const exhaustedItem = makeItem({
      host_name: 'db-01',
      service_desc: 'Primary',
      status: 'breached',
      actual_pct: 99.72,
      margin_pct: -0.18,
      downtime_budget_remaining_seconds: -4600,
      burn_rate: makeBurnRate({
        status: 'exhausted',
        burn_rate_1h: 15.2,
        burn_rate_6h: 10.5,
        burn_rate_24h: 4.1,
        avail_1h_pct: 98.48,
        avail_6h_pct: 98.95,
        avail_24h_pct: 99.59,
        error_budget_remaining_sec: 0,
        error_budget_consumed_pct: 100,
      }),
    });

    renderSlaTab({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-31T00:00:00Z',
      summary: { total: 4, met: 2, warning: 1, breached: 1 },
      alerts: [],
      // Deliberately supply in reverse urgency order to verify worst-burn sorting floats burning targets up.
      items: [okItem, slowBurnItem, fastBurnItem, exhaustedItem],
    });

    // Burn Rate & Forecast KPI pill appears with count = 3 burning SLOs.
    const filterPill = screen.getByTestId('sla-burn-filter-pill');
    expect(filterPill).toHaveAttribute('aria-pressed', 'false');
    expect(filterPill).toHaveTextContent('Burn Rate & Forecast');
    expect(filterPill).toHaveTextContent('3');

    // Table rows are sorted worst-burn first: db-01 (exhausted) -> pay-01 (fast_burn) -> auth-01 (slow_burn) -> static-01 (ok).
    const rows = screen.getAllByRole('row').slice(1);
    expect(rows).toHaveLength(4);
    const [row0, row1, row2, row3] = rows;
    if (!row0 || !row1 || !row2 || !row3) throw new Error('expected 4 SLA compliance rows');
    expect(row0).toHaveTextContent('db-01');
    expect(row1).toHaveTextContent('pay-01');
    expect(row2).toHaveTextContent('auth-01');
    expect(row3).toHaveTextContent('static-01');

    // Badges carry exact compact labels and SRE action titles.
    const exhaustedBadge = within(row0).getByText('Exhausted');
    expect(exhaustedBadge).toHaveAttribute('data-burn-status', 'exhausted');
    expect(exhaustedBadge).toHaveAttribute('title', 'Budget Exhausted');
    expect(within(row0).queryByText('No active burn')).not.toBeInTheDocument();
    expect(within(row0).getByText('Budget exhausted')).toBeInTheDocument();

    const fastBadge = within(row1).getByText('Fast Burn');
    expect(fastBadge).toHaveAttribute('data-burn-status', 'fast_burn');
    expect(fastBadge).toHaveAttribute('title', 'Fast Burn (Page)');

    // Multi-window multipliers reflect color-coded thresholds (>=14.4x rose, >=6.0x amber, >=1.0x sky).
    const fast1h = within(row1).getByText('1h 18.4×');
    const fast6h = within(row1).getByText('6h 14.4×');
    const fast24h = within(row1).getByText('24h 6.2×');
    expect(fast1h.className).toContain('rose');
    expect(fast6h.className).toContain('rose');
    expect(fast24h.className).toContain('amber');

    const fastForecast = within(row1).getByText('Exhausts in 4.2h');
    expect(fastForecast).toHaveAttribute(
      'title',
      'Estimated exhaustion: 2027-03-31T04:12:00Z',
    );

    const slowBadge = within(row2).getByText('Slow Burn');
    expect(slowBadge).toHaveAttribute('data-burn-status', 'slow_burn');
    expect(slowBadge).toHaveAttribute('title', 'Slow Burn (Ticket)');
    expect(within(row2).getByText('1h 2.4×').className).toContain('sky');
    expect(within(row2).getByText('6h 6.8×').className).toContain('amber');
    const slowForecast = within(row2).getByText('Exhausts in 2d 6h');
    expect(slowForecast).toHaveAttribute(
      'title',
      'Estimated exhaustion: 2027-04-02T06:00:00Z',
    );

    const okBadge = within(row3).getByText('OK');
    expect(okBadge).toHaveAttribute('data-burn-status', 'ok');
    expect(okBadge).toHaveAttribute('title', 'Healthy Burn');
    expect(within(row3).getByText('1h 0.0×').className).toContain('slate');

    // Clicking the Burn Rate & Forecast KPI pill filters down to the 3 at-risk (burning/exhausted) SLOs only.
    fireEvent.click(filterPill);
    expect(filterPill).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByText('Showing 3 burning/exhausted of 4 tracked SLOs')).toBeInTheDocument();
    const filteredRows = screen.getAllByRole('row').slice(1);
    expect(filteredRows).toHaveLength(3);
    expect(screen.queryByText('static-01')).not.toBeInTheDocument();

    // Clicking again restores all rows.
    fireEvent.click(filterPill);
    expect(filterPill).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getAllByRole('row').slice(1)).toHaveLength(4);
    expect(screen.getByText('static-01')).toBeInTheDocument();
  });

  it('distinguishes exhausted SLOs at 0.0x from actively burning SLOs in label and wording', () => {
    const idleExhausted = makeItem({
      host_name: 'billing-01',
      service_desc: 'Ledger',
      status: 'breached',
      actual_pct: 99.7,
      margin_pct: -0.2,
      downtime_budget_remaining_seconds: -2400,
      burn_rate: makeBurnRate({
        status: 'exhausted',
        burn_rate_1h: 0,
        burn_rate_6h: 0,
        burn_rate_24h: 0,
        error_budget_remaining_sec: 0,
        error_budget_consumed_pct: 100,
      }),
    });
    const healthy = makeItem({
      host_name: 'edge-01',
      service_desc: 'TLS',
      status: 'met',
      burn_rate: makeBurnRate({ status: 'ok' }),
    });

    renderSlaTab({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-31T00:00:00Z',
      summary: { total: 2, met: 1, warning: 0, breached: 1 },
      alerts: [],
      items: [healthy, idleExhausted],
    });

    const filterPill = screen.getByTestId('sla-burn-filter-pill');
    expect(filterPill).toHaveTextContent('Filter burning/exhausted SLOs');

    const [row0] = screen.getAllByRole('row').slice(1);
    if (!row0) throw new Error('expected idle exhausted row');
    const badge = within(row0).getByText('Exhausted');
    expect(badge).toHaveAttribute('title', 'Budget Exhausted (no active burn)');
    expect(within(row0).getByText('No active burn')).toBeInTheDocument();
    expect(within(row0).getByText('1h 0.0×')).toBeInTheDocument();

    fireEvent.click(filterPill);
    expect(screen.getByText('Showing 1 burning/exhausted of 2 tracked SLOs')).toBeInTheDocument();
  });

  it('renders subtle dashes (never fake zero burn) and hides burn KPI pill for historical periods without burn_rate', () => {
    renderSlaTab({
      from: '2026-11-01T00:00:00Z',
      to: '2026-11-30T00:00:00Z',
      summary: { total: 1, met: 1, warning: 0, breached: 0 },
      alerts: [],
      items: [makeItem({ host_name: 'archive-01', service_desc: 'Billing', burn_rate: undefined })],
    });

    expect(screen.queryByTestId('sla-burn-filter-pill')).not.toBeInTheDocument();
    expect(screen.queryByText('0.0×')).not.toBeInTheDocument();
    expect(screen.queryByText('OK')).not.toBeInTheDocument();
    expect(screen.queryByText('Fast Burn')).not.toBeInTheDocument();

    const row = screen.getAllByRole('row')[1];
    if (!row) throw new Error('expected historical compliance row');
    expect(within(row).getByTitle('Burn rate unavailable for historical periods')).toHaveTextContent('—');
  });

  it('hides the burning filter KPI pill when every target reports healthy ok burn', () => {
    renderSlaTab({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-31T00:00:00Z',
      summary: { total: 1, met: 1, warning: 0, breached: 0 },
      alerts: [],
      items: [
        makeItem({
          host_name: 'edge-01',
          service_desc: 'TLS',
          burn_rate: makeBurnRate({ status: 'ok' }),
        }),
      ],
    });

    expect(screen.queryByTestId('sla-burn-filter-pill')).not.toBeInTheDocument();
    expect(screen.getByText('OK')).toBeInTheDocument();
    expect(screen.getByText('1h 0.0×')).toBeInTheDocument();
  });

  it('surfaces compact burn pills, forecasts, and burn-first ordering in SLASummaryWidget', async () => {
    setDateFormat('strict-iso8601');

    vi.spyOn(enterpriseApi, 'slaCompliance').mockResolvedValue({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-31T00:00:00Z',
      summary: { total: 4, met: 2, warning: 1, breached: 1 },
      alerts: [],
      items: [
        makeItem({
          host_name: 'legacy-01',
          service_desc: 'Batch',
          status: 'breached',
          actual_pct: 99.7,
          margin_pct: -0.2,
          burn_rate: makeBurnRate({ status: 'ok' }),
        }),
        makeItem({
          host_name: 'auth-01',
          service_desc: 'OAuth',
          status: 'warning',
          actual_pct: 99.92,
          margin_pct: 0.02,
          burn_rate: makeBurnRate({
            status: 'slow_burn',
            burn_rate_6h: 6.8,
            hours_to_exhaustion: 30,
            estimated_exhaustion_at: '2027-04-01T06:00:00Z',
          }),
        }),
        makeItem({
          host_name: 'pay-01',
          service_desc: 'Checkout',
          status: 'met',
          actual_pct: 99.96,
          margin_pct: 0.06,
          burn_rate: makeBurnRate({
            status: 'fast_burn',
            burn_rate_1h: 19.2,
            hours_to_exhaustion: 0.6,
            estimated_exhaustion_at: '2027-03-31T00:36:00Z',
          }),
        }),
        makeItem({
          host_name: 'db-01',
          service_desc: 'Primary',
          status: 'met',
          actual_pct: 99.91,
          margin_pct: 0.01,
          burn_rate: makeBurnRate({
            status: 'exhausted',
            error_budget_remaining_sec: 0,
            error_budget_consumed_pct: 100,
          }),
        }),
      ],
    });

    renderWithProviders(<SLASummaryWidget config={{ window: '30d', limit: 6 }} selection={{}} range="24h" />);

    await waitFor(() => {
      expect(screen.getByTestId('sla-widget-burn-banner')).toHaveTextContent('3 burning/exhausted SLOs');
    });

    const listItems = screen.getAllByRole('listitem');
    expect(listItems).toHaveLength(4);
    const [item0, item1, item2, item3] = listItems;
    if (!item0 || !item1 || !item2 || !item3) throw new Error('expected 4 SLA widget rows');
    // Burning/exhausted SLOs float above the non-burning breached item so NOC sees at-risk budgets first.
    expect(item0).toHaveTextContent('db-01 / Primary');
    const exhaustedPill = within(item0).getByText('Exhausted');
    expect(exhaustedPill).toHaveAttribute('data-burn-status', 'exhausted');
    expect(exhaustedPill).toHaveAttribute('title', 'Budget Exhausted (no active burn)');
    expect(within(item0).getByText('Budget exhausted')).toBeInTheDocument();

    expect(item1).toHaveTextContent('pay-01 / Checkout');
    expect(within(item1).getByText('Fast Burn')).toHaveAttribute('data-burn-status', 'fast_burn');
    const fastEta = within(item1).getByText('Exhausts in < 1h');
    expect(fastEta).toHaveAttribute('title', 'Estimated exhaustion: 2027-03-31T00:36:00Z');

    expect(item2).toHaveTextContent('auth-01 / OAuth');
    expect(within(item2).getByText('Slow Burn')).toHaveAttribute('data-burn-status', 'slow_burn');
    expect(within(item2).getByText('Exhausts in 1d 6h')).toBeInTheDocument();

    // Non-burning row stays clean with no burn warning pill.
    expect(item3).toHaveTextContent('legacy-01 / Batch');
    expect(within(item3).queryByText('OK')).not.toBeInTheDocument();
  });

  it('omits burn banner and burn pills in SLASummaryWidget when burn_rate is absent', async () => {
    vi.spyOn(enterpriseApi, 'slaCompliance').mockResolvedValue({
      from: '2026-11-01T00:00:00Z',
      to: '2026-11-30T00:00:00Z',
      summary: { total: 1, met: 1, warning: 0, breached: 0 },
      alerts: [],
      items: [makeItem({ host_name: 'hist-01', service_desc: 'API', burn_rate: undefined })],
    });

    renderWithProviders(<SLASummaryWidget config={{ window: '30d', limit: 6 }} selection={{}} range="24h" />);

    await waitFor(() => {
      expect(screen.getByText('hist-01 / API')).toBeInTheDocument();
    });
    expect(screen.queryByTestId('sla-widget-burn-banner')).not.toBeInTheDocument();
    expect(screen.queryByText('Fast Burn')).not.toBeInTheDocument();
    expect(screen.queryByText('Slow Burn')).not.toBeInTheDocument();
    expect(screen.queryByText('Exhausted')).not.toBeInTheDocument();
  });
});
