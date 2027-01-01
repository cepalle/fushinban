// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Link, MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { api, ApiError } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { ProblemsWidget } from '../components/portal/widgets/ProblemsWidget';
import { HostsPage } from '../pages/HostsPage';
import { PortalsPage } from '../pages/PortalsPage';
import { WeatherPage } from '../pages/WeatherPage';
import { EventConsolePage } from '../pages/EventConsolePage';

function renderAt(ui: React.ReactElement, initialEntry = '/') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

const adminUser = { id: 1, username: 'alice', role: 'admin' as const, display_name: 'Alice' };

describe('Lot 3 — Multi-Widget Portals, Weather & Event Console URL sync', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('renders live multi-widget portal with multi-object perfdata chart and edit controls', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([
      {
        id: 'view-team-1',
        name: 'Payments Team Wall',
        description: 'Live checkout widgets',
        kind: 'portal',
        owner: 'alice',
        team: 'payments',
        shared: true,
        share_scope: 'groups',
        share_groups: ['team-pay'],
        share_access: 'edit',
        default_for_team: true,
        filters: {},
        layout: {
          widgets: [
            { id: 'w1', type: 'counters', title: 'Overview KPIs', span: 2, config: {} },
            {
              id: 'w2',
              type: 'multi_perfdata',
              title: 'Web Latency',
              span: 2,
              config: { from: '1h', targets: 'web-01/HTTP/time\nweb-02/HTTP/time' },
            },
            { id: 'w3', type: 'markdown_note', title: 'Shift Handoff', span: 1, config: { text: '- Check payment gateway' } },
          ],
        },
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
    ]);
    vi.spyOn(api, 'overview').mockResolvedValue({
      hosts_by_state: { UP: 10, DOWN: 0, UNREACHABLE: 0 },
      services_by_state: { OK: 38, WARNING: 2, CRITICAL: 0, UNKNOWN: 0 },
      total_hosts: 10,
      total_services: 40,
      unhandled_problems: 0,
      root_problems: 0,
      impacted_nodes: 0,
      bp_rule_services: 0,
      daemons_total: 6,
      daemons_healthy: 6,
      storage_backend: 'PostgreSQL 16',
      top_impacts: [],
    });
    vi.spyOn(enterpriseApi, 'perfdataBatch').mockResolvedValue({
      from: '2027-01-01T00:00:00Z',
      to: '2027-01-01T01:00:00Z',
      series: [
        {
          host: 'web-01',
          service: 'HTTP',
          metric: 'time',
          label: 'web-01 / HTTP (time)',
          points: [
            { time: '2027-01-01T00:10:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'time', value: 0.1 },
            { time: '2027-01-01T00:20:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'time', value: 0.2 },
          ],
        },
      ],
    });

    renderAt(<PortalsPage user={adminUser} />, '/portals?view=view-team-1');
    await waitFor(() => {
      expect(screen.getAllByText('Payments Team Wall').length).toBeGreaterThanOrEqual(1);
      expect(screen.getByTestId('multi-perfdata-svg')).toBeInTheDocument();
      expect(screen.getByText('Check payment gateway')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'Edit Widgets' }));
    expect(screen.getByRole('button', { name: 'Save Layout' })).toBeInTheDocument();
  });

  it('syncs WeatherPage group_by from URL and renders pending + handled badges', async () => {
    const spy = vi.spyOn(enterpriseApi, 'weather').mockResolvedValue({
      group_by: 'hostgroup',
      generated_at: '2027-01-01T00:00:00Z',
      tiles: [
        {
          key: 'new-servers',
          group_by: 'hostgroup',
          weather: 'pending',
          worst_state: 'PENDING',
          health_pct: 100,
          hosts_total: 2,
          hosts_up: 0,
          hosts_down: 0,
          hosts_pending: 2,
          services_total: 0,
          services_ok: 0,
          services_warning: 0,
          services_critical: 0,
          services_unknown: 0,
          services_pending: 0,
          root_problems: 0,
          acknowledged: 0,
          in_downtime: 0,
          max_business_impact: 2,
        },
      ],
    });

    renderAt(<WeatherPage />, '/weather?group_by=hostgroup');
    await waitFor(() => {
      expect(screen.getByText('new-servers')).toBeInTheDocument();
      expect(screen.getByText('PENDING: 2')).toBeInTheDocument();
    });
    expect(spy).toHaveBeenCalledWith('hostgroup');
  });

  it('syncs EventConsolePage filters from URL and renders pinned problems + load more', async () => {
    const spy = vi.spyOn(enterpriseApi, 'events').mockResolvedValue({
      total: 1,
      open_problems_count: 1,
      has_more: true,
      next_cursor: '2027-01-01T00:00:00Z',
      events: [
        {
          id: 'prob-1',
          kind: 'problem',
          object_type: 'host',
          host_name: 'core-01',
          state: 'DOWN',
          message: 'Unreachable',
          occurred_at: '2026-12-28T00:00:00Z',
        },
      ],
    });

    renderAt(<EventConsolePage user={adminUser} />, '/events?state=DOWN&unhandled=true');
    await waitFor(() => {
      expect(screen.getByText('core-01')).toBeInTheDocument();
      expect(screen.getByText(/1 open root problem\(s\) pinned at top/)).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Load older events' })).toBeInTheDocument();
    });
    expect(spy).toHaveBeenCalledWith(expect.objectContaining({ state: 'DOWN', unhandled: true }));
  });

  it('preserves array-typed MultiPerfdataWidget targets in editor and surfaces onSaveLayout errors cleanly', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([
      {
        id: 'view-arr-1',
        name: 'Array Targets Wall',
        kind: 'portal',
        owner: 'alice',
        shared: true,
        filters: {},
        layout: {
          widgets: [
            {
              id: 'w-perf',
              type: 'multi_perfdata',
              title: 'Multi Array Chart',
              span: 2,
              config: {
                from: '1h',
                targets: [
                  { host: 'web-01', service: 'HTTP', metric: 'time' },
                  { host: 'web-02', service: 'HTTP', metric: 'time' },
                ],
              },
            },
          ],
        },
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
    ]);
    vi.spyOn(enterpriseApi, 'perfdataBatch').mockResolvedValue({
      from: '2027-01-01T00:00:00Z',
      to: '2027-01-01T01:00:00Z',
      series: [],
    });
    vi.spyOn(enterpriseApi, 'updateView').mockRejectedValue(new Error('permission denied'));

    renderAt(<PortalsPage user={adminUser} />, '/portals?view=view-arr-1');
    await waitFor(() => {
      expect(screen.getAllByText('Array Targets Wall').length).toBeGreaterThanOrEqual(1);
    });

    fireEvent.click(screen.getByRole('button', { name: 'Edit Widgets' }));
    const textarea = screen.getByPlaceholderText(/web-01\/HTTP\/time/i);
    expect(textarea).toHaveValue('web-01/HTTP/time\nweb-02/HTTP/time');

    fireEvent.click(screen.getByRole('button', { name: 'Save Layout' }));
    await waitFor(() => {
      const alerts = screen.getAllByRole('alert');
      expect(alerts.some((el) => /permission denied/i.test(el.textContent))).toBe(true);
    });
    // Still in edit mode after failure so user edits are not lost
    expect(screen.getByRole('button', { name: 'Save Layout' })).toBeInTheDocument();
  });

  it('debounces EventConsolePage search query and virtualizes large event tables', async () => {
    const manyEvents = Array.from({ length: 150 }, (_, i) => ({
      id: `ev-${i}`,
      kind: 'state_change' as const,
      object_type: 'host' as const,
      host_name: `host-${String(i).padStart(3, '0')}`,
      state: 'UP',
      message: `Event ${i}`,
      occurred_at: '2027-01-01T00:00:00Z',
    }));
    const spy = vi.spyOn(enterpriseApi, 'events').mockImplementation((params) => {
      if (params.q === 'db-primary') {
        return Promise.resolve({
          total: 1,
          open_problems_count: 0,
          events: [
            {
              id: 'ev-db',
              kind: 'problem',
              object_type: 'host',
              host_name: 'db-primary',
              state: 'DOWN',
              message: 'DB down',
              occurred_at: '2027-01-01T00:01:00Z',
            },
          ],
        });
      }
      return Promise.resolve({
        total: manyEvents.length,
        open_problems_count: 0,
        events: manyEvents,
      });
    });

    renderAt(<EventConsolePage user={adminUser} />, '/events');
    await waitFor(() => {
      expect(screen.getByTestId('event-console-virtual-scroll')).toBeInTheDocument();
    });

    // Virtualization mounts only the visible slice out of 150 events
    const rows = document.querySelectorAll('tbody tr[data-index]');
    expect(rows.length).toBeGreaterThan(5);
    expect(rows.length).toBeLessThan(60);

    // Rapid typing is debounced (250ms) into a single request
    const callsBefore = spy.mock.calls.length;
    const input = screen.getByPlaceholderText(/Filter host, service, message/i);
    fireEvent.change(input, { target: { value: 'db' } });
    fireEvent.change(input, { target: { value: 'db-pri' } });
    fireEvent.change(input, { target: { value: 'db-primary' } });
    expect(spy.mock.calls.length).toBe(callsBefore);

    await waitFor(
      () => {
        expect(screen.getByText('db-primary')).toBeInTheDocument();
      },
      { timeout: 1500 },
    );
    expect(spy.mock.calls.length).toBe(callsBefore + 1);
    expect(spy).toHaveBeenLastCalledWith(expect.objectContaining({ q: 'db-primary' }));
  });

  it('supports two-way URL filter sync across <Link> navigation and browser Back/Forward on WeatherPage, EventConsolePage, and HostsPage', async () => {
    const NavControls: React.FC<{ linkTo: string; linkLabel: string }> = ({
      linkTo,
      linkLabel,
    }) => {
      const location = useLocation();
      const navigate = useNavigate();
      return (
        <div>
          <output data-testid="current-url">{location.pathname + location.search}</output>
          <Link to={linkTo}>{linkLabel}</Link>
          <button type="button" onClick={() => void navigate(-1)}>
            History Back
          </button>
          <button type="button" onClick={() => void navigate(1)}>
            History Forward
          </button>
        </div>
      );
    };

    const weatherSpy = vi.spyOn(enterpriseApi, 'weather').mockImplementation((groupBy) =>
      Promise.resolve({
        group_by: groupBy,
        generated_at: '2027-01-01T00:00:00Z',
        tiles: [],
      }),
    );

    const weatherView = renderAt(
      <>
        <NavControls linkTo="/weather?group_by=servicegroup" linkLabel="Go Servicegroup" />
        <WeatherPage />
      </>,
      '/weather?group_by=hostgroup',
    );
    await waitFor(() => expect(weatherSpy).toHaveBeenCalledWith('hostgroup'));
    expect(screen.getByLabelText('Group weather tiles by')).toHaveValue('hostgroup');

    fireEvent.click(screen.getByRole('link', { name: 'Go Servicegroup' }));
    await waitFor(() => expect(weatherSpy).toHaveBeenCalledWith('servicegroup'));
    expect(screen.getByLabelText('Group weather tiles by')).toHaveValue('servicegroup');
    expect(screen.getByTestId('current-url')).toHaveTextContent('/weather?group_by=servicegroup');

    fireEvent.click(screen.getByRole('button', { name: 'History Back' }));
    expect(screen.getByLabelText('Group weather tiles by')).toHaveValue('hostgroup');
    expect(screen.getByTestId('current-url')).toHaveTextContent('/weather?group_by=hostgroup');

    fireEvent.click(screen.getByRole('button', { name: 'History Forward' }));
    expect(screen.getByLabelText('Group weather tiles by')).toHaveValue('servicegroup');
    weatherView.unmount();

    const eventsSpy = vi.spyOn(enterpriseApi, 'events').mockResolvedValue({
      total: 0,
      open_problems_count: 0,
      events: [],
    });

    const eventsView = renderAt(
      <>
        <NavControls
          linkTo="/events?kind=notification&state=WARNING"
          linkLabel="Go Warnings"
        />
        <EventConsolePage user={adminUser} />
      </>,
      '/events?state=DOWN&unhandled=true',
    );
    await waitFor(() =>
      expect(eventsSpy).toHaveBeenCalledWith(
        expect.objectContaining({ state: 'DOWN', unhandled: true }),
      ),
    );
    expect(screen.getByLabelText('Event state')).toHaveValue('DOWN');

    fireEvent.click(screen.getByRole('link', { name: 'Go Warnings' }));
    await waitFor(() =>
      expect(eventsSpy).toHaveBeenCalledWith(
        expect.objectContaining({ kind: 'notification', state: 'WARNING', unhandled: undefined }),
      ),
    );
    expect(screen.getByLabelText('Event kind')).toHaveValue('notification');
    expect(screen.getByLabelText('Event state')).toHaveValue('WARNING');
    expect(screen.getByTestId('current-url')).toHaveTextContent(
      '/events?kind=notification&state=WARNING',
    );

    fireEvent.click(screen.getByRole('button', { name: 'History Back' }));
    expect(screen.getByLabelText('Event kind')).toHaveValue('');
    expect(screen.getByLabelText('Event state')).toHaveValue('DOWN');
    eventsView.unmount();

    const hostsSpy = vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [],
      total: 0,
      limit: 100,
    });

    renderAt(
      <>
        <NavControls linkTo="/hosts?state=UP&unhandled=true" linkLabel="Go UP Hosts" />
        <HostsPage user={adminUser} />
      </>,
      '/hosts?state=DOWN',
    );
    await waitFor(() =>
      expect(hostsSpy).toHaveBeenCalledWith(expect.objectContaining({ state: 'DOWN' })),
    );
    expect(screen.getByLabelText('Filter hosts by state')).toHaveValue('DOWN');

    fireEvent.click(screen.getByRole('link', { name: 'Go UP Hosts' }));
    await waitFor(() =>
      expect(hostsSpy).toHaveBeenCalledWith(
        expect.objectContaining({ state: 'UP', unhandled: true }),
      ),
    );
    expect(screen.getByLabelText('Filter hosts by state')).toHaveValue('UP');

    fireEvent.click(screen.getByRole('button', { name: 'History Back' }));
    expect(screen.getByLabelText('Filter hosts by state')).toHaveValue('DOWN');
    expect(screen.getByTestId('current-url')).toHaveTextContent('/hosts?state=DOWN');
  });

  it('prevents false-green "All clear" in ProblemsWidget when api.problemsPage rejects and offers Retry', async () => {
    const spy = vi
      .spyOn(api, 'problemsPage')
      .mockRejectedValueOnce(new ApiError(503, 'Broker unavailable'))
      .mockResolvedValueOnce({ items: [], total: 0, limit: 8 });

    renderAt(<ProblemsWidget config={{ limit: 8 }} />);

    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent(/Broker unavailable/i);
    });
    expect(screen.queryByText(/All clear/i)).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Retry/i }));
    await waitFor(() => {
      expect(spy).toHaveBeenCalledTimes(2);
      expect(screen.getByText(/All clear — no open root problems\./i)).toBeInTheDocument();
    });
  });

  it('surfaces EventConsolePage load-more errors with Retry without wiping loaded events', async () => {
    const spy = vi
      .spyOn(enterpriseApi, 'events')
      .mockResolvedValueOnce({
        total: 2,
        open_problems_count: 1,
        has_more: true,
        next_cursor: 'cursor-page-2',
        events: [
          {
            id: 'ev-1',
            kind: 'problem',
            object_type: 'host',
            host_name: 'core-01',
            state: 'DOWN',
            message: 'Unreachable',
            occurred_at: '2026-12-28T00:00:00Z',
          },
        ],
      })
      .mockRejectedValueOnce(new Error('page 2 failed'))
      .mockResolvedValueOnce({
        total: 2,
        open_problems_count: 1,
        has_more: false,
        events: [
          {
            id: 'ev-2',
            kind: 'state_change',
            object_type: 'host',
            host_name: 'core-02',
            state: 'UP',
            message: 'Recovered',
            occurred_at: '2026-12-27T23:00:00Z',
          },
        ],
      });

    renderAt(<EventConsolePage user={adminUser} />, '/events');
    await waitFor(() => {
      expect(screen.getByText('core-01')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'Load older events' }));
    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent('page 2 failed');
    });
    expect(screen.getByText('core-01')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Retry/i }));
    await waitFor(() => {
      expect(spy).toHaveBeenCalledTimes(3);
      expect(screen.getByText('core-02')).toBeInTheDocument();
    });
  });
});
