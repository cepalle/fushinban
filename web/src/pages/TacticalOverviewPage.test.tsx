// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { exploreApi } from '../api/explore';
import * as sse from '../api/sse';
import type { OverviewStats, StreamEvent, TopologySnapshot } from '../api/types';
import { exploreResponse, problemGroup, problemGroups } from '../__tests__/exploreFixtures';
import {
  daemonKpiAccent,
  extractBrokTarget,
  hostKpiAccent,
  problemKpiAccent,
  serviceKpiAccent,
  summarizeDaemonRoles,
} from './tacticalOverview';
import { TacticalOverviewPage } from './TacticalOverviewPage';

const sampleOverview: OverviewStats = {
  total_hosts: 10,
  total_services: 20,
  hosts_by_state: { UP: 9, DOWN: 1 },
  services_by_state: { OK: 18, WARNING: 2 },
  root_problems: 1,
  impacted_nodes: 4,
  unhandled_problems: 1,
  bp_rule_services: 2,
  daemons_healthy: 5,
  daemons_total: 6,
  top_impacts: [
    {
      object_type: 'host',
      host_name: 'core-gw-01',
      realm: 'Europe',
      state: 'DOWN',
      state_type: 1,
      business_impact: 5,
      effective_business_impact: 5,
      impacts: ['web-01', 'web-02'],
      acknowledged: false,
      in_downtime: false,
      flapping: false,
      output: 'PING CRITICAL - Packet loss = 100%',
    },
  ],
};

const baseDaemon = {
  realm: 'All',
  address: '127.0.0.1',
  active: true,
  spare: false,
  config_hash: 'abc12345',
  version: '1.0.0',
  last_heartbeat: '2027-01-01T10:00:00Z',
  started_at: '2027-01-01T09:00:00Z',
  stats: {},
};

const sampleTopology: TopologySnapshot = {
  config_hash: 'abc12345',
  source: '/etc/fushinban',
  realms: [{ name: 'All', default: true }],
  daemons: [
    { ...baseDaemon, name: 'arbiter-1', role: 'arbiter', port: 7770, healthy: true },
    { ...baseDaemon, name: 'sched-1', role: 'scheduler', port: 7768, healthy: true },
    { ...baseDaemon, name: 'poll-1', role: 'poller', port: 7771, healthy: false },
    { ...baseDaemon, name: 'react-1', role: 'reactionner', port: 7769, healthy: true },
    { ...baseDaemon, name: 'broker-1', role: 'broker', port: 7772, healthy: true },
    { ...baseDaemon, name: 'recv-1', role: 'receiver', port: 7773, healthy: true },
  ],
};

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/']}>
        <TacticalOverviewPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('tacticalOverview pure helpers', () => {
  it('computes KPI accents, daemon role health rollups, and brok inspect targets', () => {
    expect(hostKpiAccent(sampleOverview)).toBe('critical');
    expect(serviceKpiAccent(sampleOverview)).toBe('warning');
    expect(problemKpiAccent(sampleOverview)).toBe('critical');
    expect(daemonKpiAccent(sampleOverview)).toBe('warning');

    const roles = summarizeDaemonRoles(sampleTopology.daemons);
    expect(roles.find((r) => r.role === 'arbiter')?.health).toBe('healthy');
    expect(roles.find((r) => r.role === 'poller')?.health).toBe('down');
    expect(summarizeDaemonRoles(undefined).every((r) => r.health === 'unknown')).toBe(true);

    const svcEvent: StreamEvent = {
      type: 'update_service_status',
      timestamp: '2027-01-01T10:00:00Z',
      source: 'scheduler-1',
      data: { host_name: 'web-01', description: 'HTTP' },
    };
    expect(extractBrokTarget(svcEvent)).toEqual({
      label: 'web-01 / HTTP',
      inspectTarget: { kind: 'object', host: 'web-01', service: 'HTTP' },
    });

    const sysEvent: StreamEvent = {
      type: 'program_status',
      timestamp: '2027-01-01T10:00:00Z',
      source: 'arbiter-1',
      data: {},
    };
    expect(extractBrokTarget(sysEvent)).toEqual({
      label: 'arbiter-1',
      inspectTarget: null,
    });
  });
});

describe('Unified TacticalOverviewPage', () => {
  it('merges symptom & BI views into Active Root Problems, binds live daemon links, and supports LiveBrokStream pause + inspect links', async () => {
    vi.spyOn(api, 'overview').mockResolvedValue(sampleOverview);
    vi.spyOn(api, 'topology').mockResolvedValue(sampleTopology);
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(
      problemGroups([problemGroup('00ab', { service_desc: 'Disk /', total: 3, unhandled: 3 })]),
    );
    vi.spyOn(exploreApi, 'explore').mockImplementation(({ groupBy }) =>
      Promise.resolve(exploreResponse(groupBy, [])),
    );

    const stream: StreamEvent[] = [
      {
        type: 'update_host_status',
        timestamp: '2027-01-01T10:00:00Z',
        source: 'scheduler-1',
        data: { name: 'core-gw-01' },
      },
    ];
    const eventsSpy = vi.spyOn(sse, 'useStreamEvents').mockImplementation(() => stream);

    const { rerender } = renderPage();

    // Unified card heading starts in By symptom mode
    expect(await screen.findByRole('heading', { name: 'Active Root Problems' })).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: /Disk \// })).toBeInTheDocument();

    // Live per-role daemon health links route to /topology
    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'Poll' })).toHaveAttribute('title', 'poller: 0/1 healthy');
    });
    expect(screen.getByRole('link', { name: 'Arbiter' })).toHaveAttribute('href', '/topology');

    // Switch to By BI mode inside the same unified card
    fireEvent.click(screen.getByRole('button', { name: 'By BI' }));
    const gwLinks = screen.getAllByRole('link', { name: 'core-gw-01' });
    expect(gwLinks.length).toBeGreaterThanOrEqual(2);
    for (const link of gwLinks) {
      expect(link).toHaveAttribute('href', expect.stringContaining('inspect=object'));
    }
    expect(screen.getByRole('link', { name: 'One by one →' })).toHaveAttribute(
      'href',
      '/problems?group=none',
    );

    // Live Brok Stream freezes when paused and shows new events on Resume
    fireEvent.click(screen.getByRole('button', { name: 'Pause' }));
    expect(screen.getByText('Paused')).toBeInTheDocument();

    eventsSpy.mockReturnValue([
      {
        type: 'update_service_status',
        timestamp: '2027-01-01T10:01:00Z',
        source: 'scheduler-1',
        data: { host_name: 'db-01', description: 'PostgreSQL' },
      },
      ...stream,
    ]);
    rerender(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/']}>
          <TacticalOverviewPage />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.queryByRole('link', { name: 'db-01 / PostgreSQL' })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Resume' }));
    expect(screen.getByRole('link', { name: 'db-01 / PostgreSQL' })).toHaveAttribute(
      'href',
      expect.stringContaining('inspect=object'),
    );
  });
});
