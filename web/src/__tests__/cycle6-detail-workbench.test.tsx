// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import type { AuthUser, HostDetailResponse, PerfdataPoint, ServiceDetailResponse, ServiceStatus } from '../api/types';
import { ObjectAnnotationsSection } from '../components/ObjectAnnotationsSection';
import { PerfdataChart } from '../components/PerfdataChart';
import { LongOutputPanel } from '../components/detail/LongOutputPanel';
import { ObjectCommandBar } from '../components/detail/ObjectCommandBar';
import { PerfdataPanel } from '../components/detail/PerfdataPanel';
import {
  buildBPSimulatorPath,
  countHostServices,
  filterHostServices,
  filterLongOutputLines,
  severityBorderClass,
} from '../components/detail/detailWorkbenchPure';
import { BusinessIndicatorsPage } from '../pages/BusinessIndicatorsPage';
import { HostDetailPage } from '../pages/HostDetailPage';
import { ServiceDetailPage } from '../pages/ServiceDetailPage';
import { buildMultiMetricPerfdataCsv } from '../utils/bulkActions';
import { computeChartStateMarkers } from '../utils/chartGeometry';

const operatorUser: AuthUser = { id: 2, username: 'ops', role: 'operator', display_name: 'Ops' };
const adminUser: AuthUser = { id: 1, username: 'admin', role: 'admin', display_name: 'Admin' };
const viewerUser: AuthUser = { id: 3, username: 'viewer', role: 'viewer', display_name: 'Viewer' };

const Where: React.FC = () => {
  const loc = useLocation();
  return <div data-testid="where">{`${loc.pathname}${loc.search}`}</div>;
};

function renderAt(ui: React.ReactElement, initialEntries: string[] = ['/']) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={initialEntries}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

function makeService(overrides: Partial<ServiceStatus> = {}): ServiceStatus {
  return {
    host_name: 'web-01',
    description: 'HTTP',
    display_name: 'HTTP',
    realm: 'EU',
    state: 0,
    state_type: 1,
    attempt: 1,
    max_attempts: 3,
    output: 'HTTP OK - 200',
    latency_ms: 0.4,
    execution_time_ms: 5.0,
    flapping: false,
    percent_state_change: 0,
    acknowledged: false,
    in_downtime: false,
    active_checks_enabled: true,
    passive_checks_enabled: true,
    notifications_enabled: true,
    business_impact: 3,
    effective_business_impact: 3,
    is_problem: false,
    is_impact: false,
    updated_at: '2027-01-02T11:00:00Z',
    ...overrides,
  };
}

function makeHostDetail(overrides: Partial<HostDetailResponse> = {}): HostDetailResponse {
  return {
    host: {
      name: 'web-01',
      alias: 'Web Node 1',
      address: '10.0.1.10',
      realm: 'EU',
      state: 1,
      state_type: 1,
      attempt: 3,
      max_attempts: 3,
      last_state_change: new Date(Date.now() - 4 * 60_000).toISOString(),
      output: 'CRITICAL - Host unreachable',
      latency_ms: 1.0,
      execution_time_ms: 10.0,
      flapping: false,
      percent_state_change: 0,
      acknowledged: false,
      in_downtime: false,
      active_checks_enabled: true,
      passive_checks_enabled: true,
      notifications_enabled: true,
      business_impact: 4,
      effective_business_impact: 4,
      is_problem: true,
      is_impact: false,
      updated_at: new Date().toISOString(),
    },
    services: [],
    acknowledgements: [],
    downtimes: [],
    comments: [],
    history: [],
    host_history: [],
    metrics: ['rta', 'cpu_pct'],
    ...overrides,
  };
}

function makeServiceDetail(overrides: Partial<ServiceDetailResponse> = {}): ServiceDetailResponse {
  return {
    service: makeService({
      state: 2,
      is_problem: true,
      last_state_change: new Date(Date.now() - 3 * 60_000).toISOString(),
      output: 'CRITICAL - HTTP 503',
    }),
    acknowledgements: [],
    downtimes: [],
    comments: [],
    history: [],
    metrics: ['rta', 'ttfb'],
    ...overrides,
  };
}

const SAMPLE_POINTS: PerfdataPoint[] = [
  { time: '2027-01-01T10:00:00Z', host_name: 'web-01', metric: 'rta', value: 12, uom: 'ms' },
  { time: '2027-01-01T10:30:00Z', host_name: 'web-01', metric: 'rta', value: 88, uom: 'ms' },
  { time: '2027-01-01T11:00:00Z', host_name: 'web-01', metric: 'rta', value: 19, uom: 'ms' },
];

afterEach(() => {
  vi.restoreAllMocks();
});

describe('Cycle 6B Detail Workbench pure helpers', () => {
  it('maps host and service states to crisp border-l-4 severity accent classes', () => {
    expect(severityBorderClass('DOWN')).toContain('border-l-4');
    expect(severityBorderClass('DOWN')).toContain('border-l-rose-');
    expect(severityBorderClass('CRITICAL')).toContain('border-l-rose-');
    expect(severityBorderClass('WARNING')).toContain('border-l-amber-');
    expect(severityBorderClass('UNREACHABLE')).toContain('border-l-violet-');
    expect(severityBorderClass('UNKNOWN')).toContain('border-l-violet-');
    expect(severityBorderClass('UP')).toContain('border-l-emerald-');
    expect(severityBorderClass('OK')).toContain('border-l-emerald-');
    expect(severityBorderClass('PENDING')).toContain('border-l-slate-');
  });

  it('positions in-window state markers chronologically and excludes out-of-range markers', () => {
    const minTs = Date.parse('2027-01-01T10:00:00Z');
    const maxTs = Date.parse('2027-01-01T11:00:00Z');
    const markers = computeChartStateMarkers(
      [
        { at: '2027-01-01T09:55:00Z', state: 'OK', stateType: 'HARD' },
        { at: '2027-01-01T10:45:00Z', state: 'OK', stateType: 'HARD', output: 'Recovered' },
        { at: '2027-01-01T10:15:00Z', state: 'CRITICAL', stateType: 'SOFT', output: 'Spike' },
        { at: 'invalid-date', state: 'WARNING' },
        { at: '2027-01-01T11:05:00Z', state: 'WARNING' },
      ],
      minTs,
      maxTs,
      54,
      682,
    );

    expect(markers).toHaveLength(2);
    expect(markers[0]?.state).toBe('CRITICAL');
    expect(markers[0]?.stateType).toBe('SOFT');
    expect(markers[0]?.x).toBeCloseTo(54 + 682 * 0.25, 2);
    expect(markers[1]?.state).toBe('OK');
    expect(markers[1]?.x).toBeCloseTo(54 + 682 * 0.75, 2);
  });

  it('merges multi-metric timestamps chronologically and neutralizes spreadsheet formulas in CSV', () => {
    const csv = buildMultiMetricPerfdataCsv([
      {
        host: 'web-01',
        metric: 'rta',
        label: '=CMD("rta")',
        points: [
          { time: '2027-01-01T10:00:00Z', host_name: 'web-01', metric: 'rta', value: 10 },
          { time: '2027-01-01T10:30:00Z', host_name: 'web-01', metric: 'rta', value: 20 },
        ],
      },
      {
        host: 'web-01',
        metric: 'ttfb',
        label: '+ttfb',
        points: [
          { time: '2027-01-01T10:00:00.000Z', host_name: 'web-01', metric: 'ttfb', value: 4 },
          { time: '2027-01-01T10:15:00Z', host_name: 'web-01', metric: 'ttfb', value: 6 },
        ],
      },
    ]);

    const lines = csv.split('\r\n');
    expect(lines[0]).toBe('time,"\'=CMD(""rta"")",\'+ttfb');
    expect(lines[1]).toBe('2027-01-01T10:00:00Z,10,4');
    expect(lines[2]).toBe('2027-01-01T10:15:00Z,,6');
    expect(lines[3]).toBe('2027-01-01T10:30:00Z,20,');
  });

  it('counts and filters host services worst-first and builds encoded BP simulator paths', () => {
    const list = [
      makeService({ description: 'PING', state: 0, output: 'PING OK' }),
      makeService({ description: 'Disk /var', state: 2, output: 'CRITICAL - 98% full' }),
      makeService({ description: 'Memory', state: 1, output: 'WARNING - 85% used' }),
    ];
    expect(countHostServices(list)).toEqual({ all: 3, problems: 2, ok: 1 });
    expect(filterHostServices(list, 'problems', '').map((s) => s.description)).toEqual([
      'Disk /var',
      'Memory',
    ]);
    expect(filterHostServices(list, 'ok', '').map((s) => s.description)).toEqual(['PING']);
    expect(filterHostServices(list, 'all', '98%').map((s) => s.description)).toEqual(['Disk /var']);
    expect(buildBPSimulatorPath('business-services', 'E-Commerce Storefront')).toBe(
      '/business-indicators?host=business-services&service=E-Commerce+Storefront',
    );
    expect(filterLongOutputLines('line 1\nERROR boom\nline 3', 'error')).toEqual({
      lines: ['ERROR boom'],
      totalLines: 3,
      matchedLines: 1,
      text: 'ERROR boom',
    });
  });
});

describe('Detail header severity hierarchy & URL-synced metric/range', () => {
  it('applies severity border-l-4, StateAge problem heat pill, and syncs ?metric=&range= while preserving ?inspect=', async () => {
    vi.spyOn(api, 'hostDetail').mockResolvedValue(
      makeHostDetail({
        host_history: [
          {
            id: 99,
            object_type: 'host',
            host_name: 'web-01',
            state: 'DOWN',
            state_type: 1,
            attempt: 3,
            output: 'Packet loss 100%',
            occurred_at: '2027-01-01T10:30:00Z',
          },
        ],
      }),
    );
    const perfSpy = vi.spyOn(api, 'perfdata').mockResolvedValue({
      metric: 'cpu_pct',
      metrics: ['rta', 'cpu_pct'],
      points: SAMPLE_POINTS,
    });

    renderAt(
      <>
        <Where />
        <Routes>
          <Route path="/hosts/:name" element={<HostDetailPage user={operatorUser} />} />
        </Routes>
      </>,
      ['/hosts/web-01?metric=cpu_pct&range=24h&inspect=object%3Fhost%3Dweb-01'],
    );

    const header = await screen.findByTestId('detail-header-card');
    expect(header).toHaveAttribute('data-state', 'DOWN');
    expect(header.className).toContain('border-l-4');
    expect(header.className).toContain('border-l-rose-600');

    // Fresh problem StateAge pill gets rose problem heat styling
    const ageEl = header.querySelector('time[data-age-heat="fresh"]');
    expect(ageEl).not.toBeNull();
    expect(ageEl?.className).toContain('text-rose-700');

    // Initial deep-link query params fetch cpu_pct @ 24h
    await waitFor(() => {
      expect(perfSpy).toHaveBeenCalledWith('web-01', '', 'cpu_pct', '24h');
    });

    // State transition marker from host_history rendered on PerfdataChart
    const marker = await screen.findByTestId('perfdata-state-marker');
    expect(marker).toHaveAttribute('data-state', 'DOWN');

    // Clicking metric & range updates URL search params while preserving inspect=
    fireEvent.click(screen.getByRole('button', { name: 'rta' }));
    fireEvent.click(screen.getByRole('button', { name: '7d' }));

    await waitFor(() => {
      const url = screen.getByTestId('where').textContent;
      expect(url).toContain('metric=rta');
      expect(url).toContain('range=7d');
      expect(url).toContain('inspect=object%3Fhost%3Dweb-01');
      expect(perfSpy).toHaveBeenCalledWith('web-01', '', 'rta', '7d');
    });
  });

  it('applies emerald severity border on healthy ServiceDetailPage and syncs ?metric=&range= to URL', async () => {
    vi.spyOn(api, 'serviceDetail').mockResolvedValue(
      makeServiceDetail({
        service: makeService({
          state: 0,
          is_problem: false,
          last_state_change: new Date(Date.now() - 2 * 60_000).toISOString(),
        }),
      }),
    );
    const perfSpy = vi.spyOn(api, 'perfdata').mockResolvedValue({
      metric: 'rta',
      metrics: ['rta', 'ttfb'],
      points: SAMPLE_POINTS,
    });

    renderAt(
      <>
        <Where />
        <Routes>
          <Route path="/services/:host/:service" element={<ServiceDetailPage user={operatorUser} />} />
        </Routes>
      </>,
      ['/services/web-01/HTTP?inspect=object%3Fhost%3Dweb-01%26service%3DHTTP'],
    );

    const header = await screen.findByTestId('detail-header-card');
    expect(header).toHaveAttribute('data-state', 'OK');
    expect(header.className).toContain('border-l-4');
    expect(header.className).toContain('border-l-emerald-500');

    // Non-problem fresh StateAge uses amber (not rose problem accent)
    const ageEl = header.querySelector('time[data-age-heat="fresh"]');
    expect(ageEl).not.toBeNull();
    expect(ageEl?.className).toContain('text-amber-800');

    fireEvent.click(screen.getByRole('button', { name: 'ttfb' }));
    fireEvent.click(screen.getByRole('button', { name: '6h' }));
    await waitFor(() => {
      const url = screen.getByTestId('where').textContent;
      expect(url).toContain('metric=ttfb');
      expect(url).toContain('range=6h');
      expect(url).toContain('inspect=');
      expect(perfSpy).toHaveBeenCalledWith('web-01', 'HTTP', 'ttfb', '6h');
    });
  });
});

describe('PerfdataChart stateMarkers & PerfdataPanel multi-metric CSV + AddToDashboard', () => {
  it('renders vertical dashed stateMarkers with title tooltip, interactive hover popover, and toggle', () => {
    render(
      <PerfdataChart
        metric="rta"
        points={SAMPLE_POINTS}
        stateMarkers={[
          {
            at: '2027-01-01T10:30:00Z',
            state: 'CRITICAL',
            stateType: 'HARD',
            output: 'RTA 88ms > 50ms',
          },
          {
            at: '2027-01-01T08:00:00Z',
            state: 'OK',
            stateType: 'HARD',
            output: 'Outside window',
          },
        ]}
      />,
    );

    const markers = screen.getAllByTestId('perfdata-state-marker');
    expect(markers).toHaveLength(1);
    const marker = markers[0];
    if (!marker) throw new Error('expected marker');
    expect(marker).toHaveAttribute('data-state', 'CRITICAL');
    expect(marker).toHaveAttribute('data-state-type', 'HARD');
    expect(marker.querySelector('title')?.textContent).toContain('CRITICAL (HARD)');
    expect(marker.querySelector('title')?.textContent).toContain('RTA 88ms > 50ms');
    expect(marker.querySelector('line')).toHaveAttribute('stroke-dasharray', '3 3');

    // Hovering marker cap renders floating marker tooltip
    const cap = marker.querySelector('circle');
    if (!cap) throw new Error('expected marker cap');
    fireEvent.mouseEnter(cap);
    const tooltip = screen.getByTestId('perfdata-marker-tooltip');
    expect(tooltip).toHaveTextContent('CRITICAL');
    expect(tooltip).toHaveTextContent('(HARD)');
    expect(tooltip).toHaveTextContent('RTA 88ms > 50ms');

    // Toggle button hides and re-shows markers cleanly
    const toggle = screen.getByTestId('perfdata-state-markers-toggle');
    expect(toggle).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-pressed', 'false');
    expect(screen.queryAllByTestId('perfdata-state-marker')).toHaveLength(0);
  });

  it('enables multi-metric CSV export with merged timestamps and wires AddToDashboard targeting active metrics', async () => {
    vi.spyOn(enterpriseApi, 'perfdataBatch').mockResolvedValue({
      from: '2027-01-01T10:00:00Z',
      to: '2027-01-01T11:00:00Z',
      series: [
        { host: 'web-01', service: 'HTTP', metric: 'rta', label: 'rta', points: SAMPLE_POINTS },
        {
          host: 'web-01',
          service: 'HTTP',
          metric: 'ttfb',
          label: 'ttfb',
          points: [
            { time: '2027-01-01T10:00:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'ttfb', value: 4, uom: 'ms' },
            { time: '2027-01-01T10:45:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'ttfb', value: 9, uom: 'ms' },
          ],
        },
      ],
    });
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([]);
    const createViewSpy = vi.spyOn(enterpriseApi, 'createView').mockResolvedValue({
      id: 'dash-1',
      name: 'Latency Board',
      kind: 'portal',
      owner: 'admin',
      shared: false,
      filters: {},
      layout: { version: 2, widgets: [] },
      created_at: '2027-01-01T00:00:00Z',
      updated_at: '2027-01-01T00:00:00Z',
    });

    const exportedBlobs: Blob[] = [];
    const origCreateObjectURL = Reflect.get(URL, 'createObjectURL') as unknown;
    const origRevokeObjectURL = Reflect.get(URL, 'revokeObjectURL') as unknown;
    Object.defineProperty(URL, 'createObjectURL', {
      value: vi.fn((blob: Blob) => {
        exportedBlobs.push(blob);
        return 'blob:multi-csv';
      }),
      configurable: true,
      writable: true,
    });
    Object.defineProperty(URL, 'revokeObjectURL', {
      value: vi.fn(),
      configurable: true,
      writable: true,
    });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);

    try {
      renderAt(
        <PerfdataPanel
          host="web-01"
          service="HTTP"
          user={adminUser}
          metrics={['rta', 'ttfb']}
          selectedMetric="rta"
          onSelectMetric={vi.fn()}
          range="1h"
          onSelectRange={vi.fn()}
          points={SAMPLE_POINTS}
          isError={false}
          error={null}
          onRetry={vi.fn()}
        />,
      );

      // Enable overlay for ttfb
      fireEvent.click(screen.getByLabelText('Overlay ttfb'));
      await screen.findByTestId('perfdata-multi-overlay');

      // Export CSV button stays enabled in multi-metric mode and exports merged CSV
      const exportBtn = screen.getByRole('button', { name: /Export CSV of perfdata/i });
      await waitFor(() => expect(exportBtn).toBeEnabled());
      fireEvent.click(exportBtn);

      expect(clickSpy).toHaveBeenCalledTimes(1);
      expect(exportedBlobs).toHaveLength(1);
      const csvText = await new Promise<string>((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => resolve(typeof reader.result === 'string' ? reader.result : '');
        reader.onerror = () => reject(new Error('FileReader failed'));
        reader.readAsText(exportedBlobs[0] as Blob);
      });
      expect(csvText.split('\r\n')).toEqual([
        'time,rta,ttfb',
        '2027-01-01T10:00:00Z,12,4',
        '2027-01-01T10:30:00Z,88,',
        '2027-01-01T10:45:00Z,,9',
        '2027-01-01T11:00:00Z,19,',
      ]);

      // AddToDashboard targets both currently overlaid metrics
      fireEvent.click(screen.getByRole('button', { name: /Add to a dashboard/i }));
      const dialog = await screen.findByRole('dialog');
      fireEvent.change(within(dialog).getByLabelText('Name of a new dashboard'), {
        target: { value: 'Latency Board' },
      });
      fireEvent.click(within(dialog).getByRole('button', { name: 'Create' }));

      await waitFor(() => expect(createViewSpy).toHaveBeenCalledTimes(1));
      const payload = createViewSpy.mock.calls[0]?.[0];
      expect(payload?.name).toBe('Latency Board');
      expect(JSON.stringify(payload?.layout)).toContain('"metric":"rta"');
      expect(JSON.stringify(payload?.layout)).toContain('"metric":"ttfb"');
    } finally {
      Object.defineProperty(URL, 'createObjectURL', {
        value: origCreateObjectURL,
        configurable: true,
        writable: true,
      });
      Object.defineProperty(URL, 'revokeObjectURL', {
        value: origRevokeObjectURL,
        configurable: true,
        writable: true,
      });
    }
  });
});

describe('ObjectCommandBar SnoozeMenu, Remove Ack, and hover feedback', () => {
  it('exposes SnoozeMenu (30m/2h/8h), conditional Remove Ack, and hover:bg-* classes on all actions', async () => {
    const ackSpy = vi.spyOn(api, 'acknowledge').mockResolvedValue({ ok: true });
    const onRemoveAck = vi.fn();
    const onSnoozeSuccess = vi.fn();

    const { rerender } = renderAt(
      <ObjectCommandBar
        objectType="service"
        hostName="web-01"
        serviceDesc="HTTP"
        hasProblem
        acknowledged={false}
        isForceCheckPending={false}
        onForceCheck={vi.fn()}
        onRemoveAck={onRemoveAck}
        onOpenModal={vi.fn()}
        onSnoozeSuccess={onSnoozeSuccess}
      />,
    );

    expect(screen.queryByRole('button', { name: /Remove Ack/i })).not.toBeInTheDocument();

    // Check hover:bg-* visual feedback on Ack, Downtime, Custom Notify, Passive
    expect(screen.getByRole('button', { name: /^Ack$/i }).className).toContain('hover:bg-sky-500/20');
    expect(screen.getByRole('button', { name: /Downtime/i }).className).toContain('hover:bg-amber-500/20');
    expect(screen.getByRole('button', { name: /Custom Notify/i }).className).toContain('hover:bg-violet-500/20');
    expect(screen.getByRole('button', { name: /Passive/i }).className).toContain('hover:bg-indigo-500/20');

    // Open SnoozeMenu and choose 2h preset
    fireEvent.click(screen.getByRole('button', { name: /Quick snooze web-01 \/ HTTP/i }));
    expect(screen.getByRole('menuitem', { name: /30m/i })).toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: /8h/i })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('menuitem', { name: /2h/i }));

    await waitFor(() => {
      expect(ackSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          object_type: 'service',
          host_name: 'web-01',
          service_desc: 'HTTP',
          sticky: true,
        }),
      );
      expect(onSnoozeSuccess).toHaveBeenCalledWith(expect.objectContaining({ id: '2h' }));
    });

    // When acknowledged === true, Remove Ack appears and invokes onRemoveAck
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    rerender(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ObjectCommandBar
            objectType="service"
            hostName="web-01"
            serviceDesc="HTTP"
            hasProblem
            acknowledged
            isForceCheckPending={false}
            onForceCheck={vi.fn()}
            onRemoveAck={onRemoveAck}
            onOpenModal={vi.fn()}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const removeBtn = screen.getByRole('button', { name: /Remove Ack/i });
    expect(removeBtn.className).toContain('hover:bg-rose-500/20');
    fireEvent.click(removeBtn);
    expect(onRemoveAck).toHaveBeenCalledTimes(1);
  });
});

describe('Searchable & inspectable Host Services Panel on HostDetailPage', () => {
  it('filters by search and state pills, renders ObjectFlagPills, quick-inspects via URL, and supports operator Recheck/Ack', async () => {
    vi.spyOn(api, 'hostDetail').mockResolvedValue(
      makeHostDetail({
        services: [
          makeService({
            description: 'HTTP',
            state: 2,
            output: 'CRITICAL - 503',
            acknowledged: true,
            in_downtime: true,
            flapping: true,
            active_checks_enabled: false,
            notifications_enabled: false,
          }),
          makeService({ description: 'SSH', state: 0, output: 'SSH OK - OpenSSH 9.6' }),
          makeService({ description: 'Disk /var', state: 1, output: 'WARNING - 86% full' }),
        ],
        metrics: [],
      }),
    );
    const forceCheckSpy = vi.spyOn(api, 'forceCheck').mockResolvedValue({ ok: true });

    renderAt(
      <>
        <Where />
        <Routes>
          <Route path="/hosts/:name" element={<HostDetailPage user={operatorUser} />} />
        </Routes>
      </>,
      ['/hosts/web-01?range=6h'],
    );

    const panel = await screen.findByTestId('host-services-panel');

    // All 5 ObjectFlagPills shown on HTTP service
    expect(within(panel).getByText('ACK')).toBeInTheDocument();
    expect(within(panel).getByText('DT')).toBeInTheDocument();
    expect(within(panel).getByText('FLAP')).toBeInTheDocument();
    expect(within(panel).getByText('CHK OFF')).toBeInTheDocument();
    expect(within(panel).getByText('MUTED')).toBeInTheDocument();

    // State filter pills: Problems (2) and OK (1)
    fireEvent.click(within(panel).getByRole('button', { name: /Problems/i }));
    expect(within(panel).getByRole('link', { name: 'HTTP' })).toBeInTheDocument();
    expect(within(panel).getByRole('link', { name: 'Disk /var' })).toBeInTheDocument();
    expect(within(panel).queryByRole('link', { name: 'SSH' })).not.toBeInTheDocument();

    fireEvent.click(within(panel).getByRole('button', { name: /^OK/i }));
    expect(within(panel).getByRole('link', { name: 'SSH' })).toBeInTheDocument();
    expect(within(panel).queryByRole('link', { name: 'HTTP' })).not.toBeInTheDocument();

    fireEvent.click(within(panel).getByRole('button', { name: /All/i }));
    fireEvent.change(within(panel).getByLabelText('Filter host services'), {
      target: { value: '86%' },
    });
    expect(within(panel).getByRole('link', { name: 'Disk /var' })).toBeInTheDocument();
    expect(within(panel).queryByRole('link', { name: 'SSH' })).not.toBeInTheDocument();

    // Quick-inspect PanelRightOpen link opens Inspector URL param without leaving host page
    fireEvent.click(within(panel).getByRole('link', { name: 'Inspect Disk /var' }));
    await waitFor(() => {
      const url = screen.getByTestId('where').textContent;
      expect(url).toContain('/hosts/web-01?');
      expect(url).toContain('range=6h');
      expect(url).toContain('inspect=');
    });

    // Operator quick Recheck & Ack actions target the specific service
    fireEvent.click(within(panel).getByRole('button', { name: 'Recheck Disk /var' }));
    await waitFor(() => {
      expect(forceCheckSpy).toHaveBeenCalledWith('service', 'web-01', 'Disk /var');
    });

    fireEvent.click(within(panel).getByRole('button', { name: 'Acknowledge Disk /var' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('web-01 / Disk /var');
  });
});

describe('Interactive BP Rule Logic Tree on ServiceDetailPage & BP Simulator deep link', () => {
  it('embeds BPRuleLogicTree with live preview, What-If toggles, and Open in BP Simulator link', async () => {
    const bpExpr = 'web-01,HTTP & db-01,PostgreSQL';
    vi.spyOn(api, 'serviceDetail').mockResolvedValue(
      makeServiceDetail({
        service: makeService({
          host_name: 'business-services',
          description: 'E-Commerce Storefront',
          state: 0,
          is_problem: false,
          bp_rule: bpExpr,
          bp_explanation: 'All dependencies OK',
          business_impact: 5,
          effective_business_impact: 5,
        }),
        metrics: [],
      }),
    );
    const previewSpy = vi.spyOn(enterpriseApi, 'previewBPRule').mockResolvedValue({
      normalized: bpExpr,
      state: 'OK',
      explanation: 'All dependencies OK',
      dependencies: [
        { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
        { host_name: 'db-01', service_desc: 'PostgreSQL', state: 'OK' },
      ],
      generated_cfg: 'define service {}',
    });

    renderAt(
      <Routes>
        <Route path="/services/:host/:service" element={<ServiceDetailPage user={operatorUser} />} />
      </Routes>,
      ['/services/business-services/E-Commerce%20Storefront'],
    );

    const bpSection = await screen.findByTestId('service-bp-rule-section');
    expect(within(bpSection).getByText('Business Process Rule')).toBeInTheDocument();
    const simLink = within(bpSection).getByRole('link', { name: /Open in BP Simulator/i });
    expect(simLink).toHaveAttribute(
      'href',
      '/business-indicators?host=business-services&service=E-Commerce+Storefront',
    );

    await waitFor(() => {
      expect(previewSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          host_name: 'business-services',
          service_description: 'E-Commerce Storefront',
          expression: bpExpr,
        }),
      );
    });

    const tree = await within(bpSection).findByTestId('bp-rule-logic-tree');
    await waitFor(() => {
      expect(within(tree).getByTestId('bp-tree-root-state')).toHaveTextContent('OK');
    });

    // Cycle What-If toggle on web-01 / HTTP -> CRITICAL, root gate flips to CRITICAL locally
    fireEvent.click(within(tree).getByRole('button', { name: /Simulate state for web-01 \/ HTTP/i }));
    expect(within(tree).getByTestId('bp-simulated-badge')).toBeInTheDocument();
    expect(within(tree).getByTestId('bp-tree-root-state')).toHaveTextContent('CRITICAL');

    // Reset simulation restores live OK state
    fireEvent.click(within(tree).getByRole('button', { name: /Reset simulation/i }));
    expect(within(tree).queryByTestId('bp-simulated-badge')).not.toBeInTheDocument();
    expect(within(tree).getByTestId('bp-tree-root-state')).toHaveTextContent('OK');
  });

  it('surfaces live BP preview failure explicitly with Retry button without rendering a fake UNKNOWN tree, and recovers on Retry', async () => {
    const bpExpr = 'web-01,HTTP & db-01,PostgreSQL';
    vi.spyOn(api, 'serviceDetail').mockResolvedValue(
      makeServiceDetail({
        service: makeService({
          host_name: 'business-services',
          description: 'Checkout',
          bp_rule: bpExpr,
        }),
        metrics: [],
      }),
    );
    const previewSpy = vi
      .spyOn(enterpriseApi, 'previewBPRule')
      .mockRejectedValueOnce(new Error('preview timeout'))
      .mockResolvedValueOnce({
        normalized: bpExpr,
        state: 'OK',
        explanation: 'All OK',
        dependencies: [
          { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
          { host_name: 'db-01', service_desc: 'PostgreSQL', state: 'OK' },
        ],
        generated_cfg: 'define service {}',
      });

    renderAt(
      <Routes>
        <Route path="/services/:host/:service" element={<ServiceDetailPage user={operatorUser} />} />
      </Routes>,
      ['/services/business-services/Checkout'],
    );

    const bpSection = await screen.findByTestId('service-bp-rule-section');
    const alert = await within(bpSection).findByRole('alert');
    expect(alert).toHaveTextContent(/preview timeout/i);
    expect(within(bpSection).getByRole('link', { name: /Open in BP Simulator/i })).toBeInTheDocument();
    // MUST NOT render a fake tree with leaves marked UNKNOWN when live preview failed!
    expect(within(bpSection).queryByTestId('bp-rule-logic-tree')).not.toBeInTheDocument();
    expect(within(bpSection).queryByText('UNKNOWN')).not.toBeInTheDocument();
    expect(previewSpy).toHaveBeenCalledTimes(1);

    // Retrying recovers cleanly and renders the real live tree
    fireEvent.click(within(alert).getByRole('button', { name: 'Retry' }));
    const tree = await within(bpSection).findByTestId('bp-rule-logic-tree');
    expect(within(tree).getByTestId('bp-tree-root-state')).toHaveTextContent('OK');
    expect(previewSpy).toHaveBeenCalledTimes(2);
  });

  it('pre-loads BP service into BusinessIndicatorsPage when opened with ?host=&service=', async () => {
    const bpExpr = 'web-01,HTTP | web-02,HTTP';
    vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [
        makeService({
          host_name: 'business-services',
          description: 'Storefront',
          bp_rule: bpExpr,
          business_impact: 5,
        }),
      ],
      total: 1,
      limit: 100,
    });
    const previewSpy = vi.spyOn(enterpriseApi, 'previewBPRule').mockResolvedValue({
      normalized: bpExpr,
      state: 'OK',
      explanation: '2/2 OK',
      dependencies: [
        { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
        { host_name: 'web-02', service_desc: 'HTTP', state: 'OK' },
      ],
      generated_cfg: 'define service {}',
    });

    renderAt(<BusinessIndicatorsPage user={adminUser} />, [
      '/business-indicators?host=business-services&service=Storefront',
    ]);

    await waitFor(() => {
      expect(previewSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          host_name: 'business-services',
          service_description: 'Storefront',
          expression: bpExpr,
        }),
      );
    });
  });
});

describe('ObjectAnnotationsSection expiry countdowns & inline create buttons + LongOutputPanel polish', () => {
  it('renders Ack expiry countdown / Expired badges and inline Schedule Downtime / Add Comment buttons for operators only', () => {
    const onScheduleDowntime = vi.fn();
    const onAddComment = vi.fn();
    const futureIso = new Date(Date.now() + 90 * 60_000).toISOString();
    const pastIso = new Date(Date.now() - 10 * 60_000).toISOString();

    const { rerender } = renderAt(
      <ObjectAnnotationsSection
        objectType="host"
        hostName="web-01"
        canOperate
        acknowledged
        acknowledgements={[
          {
            id: 'ack-active',
            author: 'ops',
            comment: 'Active snooze',
            sticky: true,
            persistent: false,
            created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
            expires_at: futureIso,
          },
          {
            id: 'ack-expired',
            author: 'ops',
            comment: 'Old ack',
            sticky: false,
            persistent: false,
            created_at: new Date(Date.now() - 120 * 60_000).toISOString(),
            expires_at: pastIso,
          },
        ]}
        downtimes={[]}
        comments={[]}
        onRefresh={vi.fn()}
        onScheduleDowntime={onScheduleDowntime}
        onAddComment={onAddComment}
      />,
    );

    const badges = screen.getAllByTestId('ack-expiry-badge');
    expect(badges).toHaveLength(2);
    expect(badges[0]).toHaveTextContent(/Expires in/i);
    expect(badges[1]).toHaveTextContent('Expired');

    fireEvent.click(screen.getByRole('button', { name: /Schedule Downtime/i }));
    fireEvent.click(screen.getByRole('button', { name: /Add Comment/i }));
    expect(onScheduleDowntime).toHaveBeenCalledTimes(1);
    expect(onAddComment).toHaveBeenCalledTimes(1);

    // Viewer sees expiry badges but NOT inline create buttons
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    rerender(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ObjectAnnotationsSection
            objectType="host"
            hostName="web-01"
            canOperate={false}
            acknowledged
            acknowledgements={[]}
            downtimes={[]}
            comments={[]}
            onRefresh={vi.fn()}
            onScheduleDowntime={onScheduleDowntime}
            onAddComment={onAddComment}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.queryByRole('button', { name: /Schedule Downtime/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Add Comment/i })).not.toBeInTheDocument();
  });

  it('supports Copy, Wrap/No-Wrap toggle, and quick line filtering on LongOutputPanel', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

    render(
      <LongOutputPanel
        resetKey="web-01/HTTP"
        longOutput={'GET /health 200 OK\nERROR upstream timeout 504\nGET /ready 200 OK'}
      />,
    );

    // Expand panel
    fireEvent.click(screen.getByRole('button', { name: /Extended Output/i }));
    const pre = screen.getByTestId('long-output-pre');
    expect(pre).toHaveAttribute('data-wrap', 'true');
    expect(pre.className).toContain('whitespace-pre-wrap');

    // Toggle Wrap -> No wrap
    fireEvent.click(screen.getByRole('button', { name: 'Wrap' }));
    expect(screen.getByRole('button', { name: 'No wrap' })).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByTestId('long-output-pre')).toHaveAttribute('data-wrap', 'false');
    expect(screen.getByTestId('long-output-pre').className).toContain('whitespace-pre');
    expect(screen.getByTestId('long-output-pre').className).not.toContain('whitespace-pre-wrap');

    // Filter lines
    const filterInput = screen.getByLabelText('Filter output lines');
    fireEvent.change(filterInput, { target: { value: 'error' } });
    expect(screen.getByTestId('long-output-match-count')).toHaveTextContent('1 / 3 lines');
    expect(screen.getByTestId('long-output-pre')).toHaveTextContent('ERROR upstream timeout 504');
    expect(screen.getByTestId('long-output-pre')).not.toHaveTextContent('GET /health 200 OK');

    // Copy filtered output
    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith('ERROR upstream timeout 504');
      expect(screen.getByRole('button', { name: 'Copied' })).toBeInTheDocument();
    });

    // Non-matching filter shows empty state and disables Copy
    fireEvent.change(filterInput, { target: { value: 'no-such-line' } });
    expect(screen.getByTestId('long-output-empty')).toHaveTextContent('No lines match "no-such-line".');
    expect(screen.getByRole('button', { name: /Copy|Copied/i })).toBeDisabled();

    // Clear filter restores all 3 lines
    fireEvent.click(screen.getByLabelText('Clear line filter'));
    expect(screen.getByTestId('long-output-pre')).toHaveTextContent('GET /ready 200 OK');
  });

  it('hides viewer-restricted inline controls on HostDetailPage', async () => {
    vi.spyOn(api, 'hostDetail').mockResolvedValue(
      makeHostDetail({
        services: [makeService({ description: 'HTTP', state: 2, output: 'CRITICAL' })],
        metrics: [],
      }),
    );

    renderAt(
      <Routes>
        <Route path="/hosts/:name" element={<HostDetailPage user={viewerUser} />} />
      </Routes>,
      ['/hosts/web-01'],
    );

    const panel = await screen.findByTestId('host-services-panel');
    expect(within(panel).getByRole('link', { name: 'Inspect HTTP' })).toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: 'Recheck HTTP' })).not.toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: 'Acknowledge HTTP' })).not.toBeInTheDocument();
  });
});
