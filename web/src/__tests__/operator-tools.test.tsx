// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { exploreApi } from '../api/explore';
import type { AuthUser, ConfigObjectsResponse, DiscoveryRun } from '../api/types';
import { ObjectBrowser } from '../components/config/ObjectBrowser';
import { HostsPage } from '../pages/HostsPage';
import { ServicesPage } from '../pages/ServicesPage';
import { BulkActionModal } from '../components/BulkActionModal';
import { CommandModal } from '../components/CommandModals';
import { RuntimeControlsStrip } from '../components/ObjectAnnotations';
import { PerfdataPanel } from '../components/detail/PerfdataPanel';
import { Layout } from '../components/Layout';
import { TacticalOverviewPage } from '../pages/TacticalOverviewPage';
import { ProblemsPage } from '../pages/ProblemsPage';
import { DiscoveryPage } from '../pages/DiscoveryPage';
import { buildPerfdataCsv, csvEscapeCell, runBounded, sanitizeCommandField } from '../utils/bulkActions';
import { exploreResponse, problemGroups } from './exploreFixtures';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Admin User',
};

const viewerUser: AuthUser = {
  id: 2,
  username: 'viewer',
  role: 'viewer',
  display_name: 'Viewer User',
};

function renderWithProviders(ui: React.ReactElement, initialEntries: string[] = ['/']) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={initialEntries}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  document.documentElement.classList.remove('fushinban-wall-mode');
});

describe('CSV cells and bulk commands', () => {
  it('neutralizes CSV formula injection and quotes RFC 4180 delimiters', () => {
    expect(csvEscapeCell('=CMD|"/C calc"!A0')).toBe('"\'=CMD|""/C calc""!A0"');
    expect(csvEscapeCell('+SUM(A1:A2)')).toBe("'+SUM(A1:A2)");
    expect(csvEscapeCell('-1+2')).toBe("'-1+2");
    expect(csvEscapeCell('@evil')).toBe("'@evil");
    // L8: formula characters preceded by whitespace/spaces/tabs/newlines must also be neutralized
    expect(csvEscapeCell('   =1+1')).toBe("'   =1+1");
    expect(csvEscapeCell(' \t+SUM(A1:A2)')).toBe("' \t+SUM(A1:A2)");
    expect(csvEscapeCell('\n=CMD|calc')).toBe('"\'\n=CMD|calc"');
    expect(csvEscapeCell(' \r\n@evil')).toBe('"\' \r\n@evil"');
    expect(csvEscapeCell('\tplain')).toBe("'\tplain");
    expect(csvEscapeCell('\nplain')).toBe('"\'\nplain"');
    expect(csvEscapeCell('  plain')).toBe('  plain');
    expect(csvEscapeCell(-42.5)).toBe('-42.5');
    expect(csvEscapeCell('plain')).toBe('plain');

    const csv = buildPerfdataCsv('=rt', [
      {
        time: '2026-12-30T10:00:00Z',
        host_name: 'web-01',
        metric: '=rt',
        value: 12.5,
        uom: 'ms',
        warn: 100,
        crit: 200,
      },
    ]);
    expect(csv).toContain('time,metric,value,uom,warn,crit,min,max');
    expect(csv).toContain("'=rt");
  });

  it('sanitizes external command fields and aggregates bounded bulk results', async () => {
    expect(sanitizeCommandField('foo;bar\nbaz\r\nqux')).toBe('foo bar baz qux');

    const res = await runBounded(
      ['a', 'b', 'c'],
      2,
      (x) => (x === 'b' ? Promise.reject(new Error('boom')) : Promise.resolve(x)),
      (x) => x,
    );
    expect(res.succeeded).toBe(2);
    expect(res.failed).toBe(1);
    expect(res.errors).toEqual(['b: boom']);
  });
});

describe('ObjectBrowser & DepsEscalationsTab host escalations', () => {
  it('renders host escalations and counts them in the tab badge', () => {
    const cfg: ConfigObjectsResponse = {
      hash: 'abc123',
      source: 'demo',
      loaded_at: '2026-12-30T00:00:00Z',
      host_dependencies: [],
      service_dependencies: [],
      host_escalations: [
        {
          host_name: 'core-db-01',
          first_notification: 2,
          last_notification: 5,
          escalation_period: 'workhours',
          contacts: ['lead-sre'],
          contact_groups: ['exec'],
        },
      ],
      service_escalations: [
        {
          host_name: 'web-01',
          service_description: 'HTTP',
          first_notification: 3,
          last_notification: 0,
          escalation_period: '24x7',
          contacts: ['oncall'],
        },
      ],
    };

    renderWithProviders(<ObjectBrowser cfg={cfg} />);
    const tab = screen.getByRole('tab', { name: /Dependencies & Escalations/i });
    expect(tab).toHaveTextContent('2');
    fireEvent.click(tab);

    expect(screen.getByText('Host Escalations (1)')).toBeInTheDocument();
    expect(screen.getByText('core-db-01 (#2..#5)')).toBeInTheDocument();
    expect(screen.getByText(/lead-sre, @exec/)).toBeInTheDocument();
    expect(screen.getByText('Service Escalations (1)')).toBeInTheDocument();
  });
});

describe('HostsPage & ServicesPage filters and bulk actions', () => {
  it('filters hosts by realm/hostgroup and executes bulk recheck and bulk ack for operators', async () => {
    const hostsSpy = vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [
        {
          name: 'web-01',
          alias: 'Web 1',
          address: '10.0.0.1',
          realm: 'eu-west',
          state: 1,
          state_type: 1,
          attempt: 3,
          max_attempts: 3,
          output: 'DOWN',
          acknowledged: false,
          in_downtime: false,
          flapping: false,
          active_checks_enabled: true,
          passive_checks_enabled: true,
          notifications_enabled: true,
          business_impact: 3,
          effective_business_impact: 3,
          is_problem: true,
          is_impact: false,
          latency_ms: 1,
          execution_time_ms: 10,
          percent_state_change: 0,
          updated_at: '2026-12-30T10:00:00Z',
        },
        {
          name: 'web-02',
          alias: 'Web 2',
          address: '10.0.0.2',
          realm: 'eu-west',
          state: 1,
          state_type: 1,
          attempt: 3,
          max_attempts: 3,
          output: 'DOWN',
          acknowledged: false,
          in_downtime: false,
          flapping: false,
          active_checks_enabled: true,
          passive_checks_enabled: true,
          notifications_enabled: true,
          business_impact: 3,
          effective_business_impact: 3,
          is_problem: true,
          is_impact: false,
          latency_ms: 1,
          execution_time_ms: 10,
          percent_state_change: 0,
          updated_at: '2026-12-30T10:00:00Z',
        },
      ],
      total: 2,
      limit: 100,
    });
    const bulkSpy = vi
      .spyOn(api, 'bulkCommand')
      .mockResolvedValueOnce({
        action: 'force_check',
        requested: 2,
        succeeded: 2,
        failed: 0,
        denied: 0,
        results: [
          { host_name: 'web-01', status: 'ok' },
          { host_name: 'web-02', status: 'ok' },
        ],
      })
      .mockResolvedValueOnce({
        action: 'acknowledge',
        requested: 1,
        succeeded: 1,
        failed: 0,
        denied: 0,
        results: [{ host_name: 'web-01', status: 'ok' }],
      });

    renderWithProviders(<HostsPage user={adminUser} />);
    await waitFor(() => {
      expect(screen.getByText('web-01')).toBeInTheDocument();
    });

    fireEvent.change(screen.getByLabelText('Filter hosts by realm'), {
      target: { value: 'eu-west' },
    });
    fireEvent.change(screen.getByLabelText('Filter hosts by hostgroup'), {
      target: { value: 'web-tier' },
    });
    await waitFor(() => {
      expect(hostsSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ realm: 'eu-west', hostgroup: 'web-tier' }),
      );
    });

    // Select all and single-call bulk recheck
    fireEvent.click(await screen.findByLabelText('Select all visible hosts'));
    expect(screen.getByText('2 host(s) selected')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /Bulk Recheck/i }));
    await waitFor(() => {
      expect(bulkSpy).toHaveBeenCalledTimes(1);
    });
    expect(bulkSpy).toHaveBeenCalledWith({
      action: 'force_check',
      targets: [{ host_name: 'web-01' }, { host_name: 'web-02' }],
    });
    expect(screen.getByRole('status')).toHaveTextContent('Bulk recheck: 2 host(s) updated.');

    // Select one and single-call bulk ack
    fireEvent.click(screen.getByLabelText('Select host web-01'));
    fireEvent.click(screen.getByRole('button', { name: /Bulk Ack/i }));
    const dialog = screen.getByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText('Note'), { target: { value: 'INC-42' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Apply to 1' }));
    await waitFor(() => {
      expect(bulkSpy).toHaveBeenCalledTimes(2);
    });
    expect(bulkSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({
        action: 'acknowledge',
        targets: [{ host_name: 'web-01' }],
        comment: 'INC-42',
      }),
    );
  });

  it('hides bulk checkboxes for viewers and passes servicegroup/realm filters on ServicesPage', async () => {
    const svcSpy = vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [
        {
          host_name: 'db-01',
          description: 'PostgreSQL',
          display_name: 'PostgreSQL',
          realm: 'core',
          state: 2,
          state_type: 1,
          attempt: 3,
          max_attempts: 3,
          output: 'CRITICAL',
          acknowledged: false,
          in_downtime: false,
          flapping: false,
          active_checks_enabled: true,
          passive_checks_enabled: true,
          notifications_enabled: true,
          business_impact: 4,
          effective_business_impact: 4,
          is_problem: true,
          is_impact: false,
          latency_ms: 1,
          execution_time_ms: 12,
          percent_state_change: 0,
          updated_at: '2026-12-30T10:00:00Z',
        },
      ],
      total: 1,
      limit: 100,
    });

    renderWithProviders(<ServicesPage user={viewerUser} />);
    await waitFor(() => {
      expect(screen.getByText('PostgreSQL')).toBeInTheDocument();
    });
    expect(screen.queryByLabelText('Select all visible services')).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('Filter services by realm'), {
      target: { value: 'core' },
    });
    fireEvent.change(screen.getByLabelText('Filter services by servicegroup'), {
      target: { value: 'databases' },
    });
    await waitFor(() => {
      expect(svcSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ realm: 'core', servicegroup: 'databases' }),
      );
    });
  });
});

describe('CommandModal & RuntimeControlsStrip extended controls', () => {
  it('supports expiring ack via typed api.acknowledge with expire_time', async () => {
    const ackSpy = vi.spyOn(api, 'acknowledge').mockResolvedValue({ ok: true });
    const rawSpy = vi.spyOn(api, 'sendRawCommand').mockResolvedValue({
      ok: true,
      parsed_kind: 'ACKNOWLEDGE',
    });
    const onSuccess = vi.fn();
    const onClose = vi.fn();

    renderWithProviders(
      <CommandModal
        kind="ack"
        objectType="service"
        hostName="web-01"
        serviceDesc="HTTP"
        author="alice"
        onClose={onClose}
        onSuccess={onSuccess}
      />,
    );

    const futureIso = new Date(Date.now() + 2 * 3600 * 1000).toISOString().slice(0, 16);
    fireEvent.change(screen.getByLabelText('Note'), { target: { value: 'Fix;soon' } });
    fireEvent.change(screen.getByLabelText(/Expire at/i), { target: { value: futureIso } });
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }));

    await waitFor(() => {
      expect(ackSpy).toHaveBeenCalledTimes(1);
    });
    expect(rawSpy).not.toHaveBeenCalled();
    expect(ackSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        object_type: 'service',
        host_name: 'web-01',
        service_desc: 'HTTP',
        comment: 'Fix;soon',
        sticky: true,
        persistent: false,
        notify: true,
        expire_time: new Date(Date.parse(futureIso)).toISOString(),
      }),
    );
    expect(onSuccess).toHaveBeenCalled();
  });

  it('supports custom notification bitmask and custom downtime validation', async () => {
    const rawSpy = vi.spyOn(api, 'sendRawCommand').mockResolvedValue({
      ok: true,
      parsed_kind: 'SEND_CUSTOM_NOTIFICATION',
    });

    const { unmount } = renderWithProviders(
      <CommandModal
        kind="custom_notification"
        objectType="host"
        hostName="web-01"
        author="ops"
        onClose={vi.fn()}
        onSuccess={vi.fn()}
      />,
    );

    fireEvent.change(screen.getByLabelText('Comment'), { target: { value: 'Check now' } });
    fireEvent.click(screen.getByLabelText(/Broadcast/i));
    fireEvent.click(screen.getByLabelText(/Forced/i));
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }));

    await waitFor(() => {
      expect(rawSpy).toHaveBeenCalledTimes(1);
    });
    expect(rawSpy.mock.calls[0]?.[0]).toMatch(/SEND_CUSTOM_HOST_NOTIFICATION;web-01;3;ops;Check now$/);
    unmount();

    const dtSpy = vi.spyOn(api, 'scheduleDowntime').mockResolvedValue({ ok: true });
    renderWithProviders(
      <CommandModal
        kind="downtime"
        objectType="host"
        hostName="web-01"
        onClose={vi.fn()}
        onSuccess={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: 'Custom' }));
    fireEvent.change(screen.getByLabelText('Start Time'), {
      target: { value: '2026-12-30T18:00' },
    });
    fireEvent.change(screen.getByLabelText('End Time'), {
      target: { value: '2026-12-30T16:00' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }));
    expect(screen.getByRole('alert')).toHaveTextContent('End time must be after start time.');
    expect(dtSpy).not.toHaveBeenCalled();

    fireEvent.change(screen.getByLabelText('End Time'), {
      target: { value: '2026-12-30T20:00' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }));
    await waitFor(() => {
      expect(dtSpy).toHaveBeenCalledTimes(1);
    });
  });

  it('toggles passive checks, event handler, and flap detection via raw commands', async () => {
    const rawSpy = vi.spyOn(api, 'sendRawCommand').mockResolvedValue({
      ok: true,
      parsed_kind: 'TOGGLE',
    });
    const onRefresh = vi.fn();

    renderWithProviders(
      <RuntimeControlsStrip
        objectType="service"
        hostName="web-01"
        serviceDesc="HTTP"
        canOperate
        activeChecksEnabled
        passiveChecksEnabled
        notificationsEnabled
        eventHandler="restart_nginx"
        eventHandlerEnabled={false}
        onRefresh={onRefresh}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: 'Passive Enabled' }));
    await waitFor(() => {
      expect(rawSpy).toHaveBeenCalledWith(expect.stringMatching(/DISABLE_PASSIVE_SVC_CHECKS;web-01;HTTP$/));
    });

    fireEvent.click(screen.getByRole('button', { name: 'Event Handler Disabled' }));
    await waitFor(() => {
      expect(rawSpy).toHaveBeenCalledWith(expect.stringMatching(/ENABLE_SVC_EVENT_HANDLER;web-01;HTTP$/));
    });

    fireEvent.click(screen.getByRole('button', { name: 'Off' }));
    await waitFor(() => {
      expect(rawSpy).toHaveBeenCalledWith(expect.stringMatching(/DISABLE_SVC_FLAP_DETECTION;web-01;HTTP$/));
    });
  });

  it('resets BulkActionModal state cleanly when closed and reopened', () => {
    const onClose = vi.fn();
    const onSubmitAck = vi.fn();
    const onSubmitDowntime = vi.fn();

    const { rerender } = renderWithProviders(
      <BulkActionModal
        kind="ack"
        count={2}
        objectLabel="host(s)"
        busy={false}
        onClose={onClose}
        onSubmitAck={onSubmitAck}
        onSubmitDowntime={onSubmitDowntime}
      />,
    );

    const noteInput = screen.getByLabelText('Note');
    fireEvent.change(noteInput, { target: { value: 'Stale note from previous bulk op' } });
    expect(noteInput).toHaveValue('Stale note from previous bulk op');

    rerender(
      <BulkActionModal
        kind={null}
        count={2}
        objectLabel="host(s)"
        busy={false}
        onClose={onClose}
        onSubmitAck={onSubmitAck}
        onSubmitDowntime={onSubmitDowntime}
      />,
    );

    rerender(
      <BulkActionModal
        kind="ack"
        count={3}
        objectLabel="host(s)"
        busy={false}
        onClose={onClose}
        onSubmitAck={onSubmitAck}
        onSubmitDowntime={onSubmitDowntime}
      />,
    );

    expect(screen.getByLabelText('Note')).toHaveValue('');
  });
});

describe('PerfdataPanel zoom and CSV export', () => {
  it('steps time range with zoom buttons and triggers CSV download', () => {
    vi.useFakeTimers();
    const onSelectRange = vi.fn();
    const origCreateObjectURL = Reflect.get(URL, 'createObjectURL') as unknown;
    const origRevokeObjectURL = Reflect.get(URL, 'revokeObjectURL') as unknown;
    const createObjSpy = vi.fn(() => 'blob:mock');
    const revokeSpy = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { value: createObjSpy, configurable: true, writable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeSpy, configurable: true, writable: true });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);

    try {
      renderWithProviders(
        <PerfdataPanel
          metrics={['rta']}
          selectedMetric="rta"
          onSelectMetric={vi.fn()}
          range="1h"
          onSelectRange={onSelectRange}
          points={[
            {
              time: '2026-12-30T10:00:00Z',
              host_name: 'web-01',
              metric: 'rta',
              value: 10.5,
              uom: 'ms',
              warn: 50,
              crit: 100,
            },
          ]}
          isError={false}
          error={null}
          onRetry={vi.fn()}
        />,
      );

      fireEvent.click(screen.getByLabelText('Zoom in time range'));
      expect(onSelectRange).toHaveBeenCalledWith('15m');

      fireEvent.click(screen.getByLabelText('Zoom out time range'));
      expect(onSelectRange).toHaveBeenCalledWith('6h');

      fireEvent.click(screen.getByRole('button', { name: /Export CSV of perfdata/i }));
      expect(createObjSpy).toHaveBeenCalledTimes(1);
      expect(clickSpy).toHaveBeenCalledTimes(1);

      vi.advanceTimersByTime(1000);
      expect(revokeSpy).toHaveBeenCalledWith('blob:mock');
    } finally {
      vi.useRealTimers();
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

describe('Layout GlobalSearchModal & Wall Mode', () => {
  it('opens global search via Ctrl+K and navigates to a matched host', async () => {
    vi.spyOn(api, 'overview').mockResolvedValue({
      total_hosts: 1,
      total_services: 0,
      hosts_by_state: { UP: 1 },
      services_by_state: {},
      root_problems: 0,
      impacted_nodes: 0,
      unhandled_problems: 0,
      bp_rule_services: 0,
      daemons_healthy: 6,
      daemons_total: 6,
      top_impacts: [],
      storage_backend: 'postgres',
    });
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [
        {
          name: 'edge-gw-01',
          alias: 'Edge Gateway',
          address: '10.1.0.1',
          realm: 'All',
          state: 0,
          state_type: 1,
          attempt: 1,
          max_attempts: 3,
          output: 'UP',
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
          execution_time_ms: 5,
          percent_state_change: 0,
          updated_at: '2026-12-30T10:00:00Z',
        },
      ],
      total: 1,
      limit: 8,
    });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 8 });

    renderWithProviders(
      <Routes>
        <Route element={<Layout user={adminUser} onLogout={vi.fn()} streamStatus="live" />}>
          <Route index element={<div>Home</div>} />
          <Route path="hosts/:name" element={<div>Host Detail View</div>} />
        </Route>
      </Routes>,
    );

    fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    const searchInput = screen.getByLabelText('Search pages, hosts, and services');
    fireEvent.change(searchInput, { target: { value: 'edge-gw' } });

    await waitFor(() => {
      expect(screen.getByText('edge-gw-01')).toBeInTheDocument();
    });
    fireEvent.click(screen.getByText('edge-gw-01'));
    await waitFor(() => {
      expect(screen.getByText('Host Detail View')).toBeInTheDocument();
    });
  });

  it('toggles fushinban-wall-mode on TacticalOverviewPage and ProblemsPage', () => {
    vi.spyOn(api, 'overview').mockResolvedValue({
      total_hosts: 0,
      total_services: 0,
      hosts_by_state: {},
      services_by_state: {},
      root_problems: 0,
      impacted_nodes: 0,
      unhandled_problems: 0,
      bp_rule_services: 0,
      daemons_healthy: 6,
      daemons_total: 6,
      top_impacts: [],
    });
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([]));
    vi.spyOn(exploreApi, 'explore').mockImplementation(({ groupBy }) => Promise.resolve(exploreResponse(groupBy, [])));

    const { unmount } = renderWithProviders(<TacticalOverviewPage />);
    fireEvent.click(screen.getByRole('button', { name: 'Wall Mode' }));
    expect(document.documentElement.classList.contains('fushinban-wall-mode')).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Exit Wall Mode' }));
    expect(document.documentElement.classList.contains('fushinban-wall-mode')).toBe(false);
    unmount();

    renderWithProviders(<ProblemsPage user={adminUser} />);
    fireEvent.click(screen.getByRole('button', { name: 'Wall Mode' }));
    expect(document.documentElement.classList.contains('fushinban-wall-mode')).toBe(true);
  });
});

describe('DiscoveryPage apply generated config', () => {
  it('validates, preserves optimistic SHA-256 lock, saves config, and surfaces 409 conflicts', async () => {
    const run: DiscoveryRun = {
      id: 'run-42',
      targets: '10.0.0.10',
      ports: [80],
      hosts_found: 1,
      results: [
        {
          address: '10.0.0.10',
          hostname: 'app-10',
          open_ports: [80],
          host_template: 'generic-host',
        },
      ],
      generated_cfg: 'define host { host_name app-10 }',
      triggered_by: 'admin',
      started_at: '2026-12-30T10:00:00Z',
      completed_at: '2026-12-30T10:00:01Z',
    };
    vi.spyOn(api, 'listDiscoveryRuns').mockResolvedValue([run]);
    vi.spyOn(enterpriseApi, 'listDiscoveryRules').mockResolvedValue([]);
    vi.spyOn(enterpriseApi, 'listSources').mockResolvedValue([]);
    vi.spyOn(api, 'validateConfig').mockResolvedValue({
      valid: true,
      hash: 'cfg-hash-1',
      errors: [],
      warnings: [],
      counts: { hosts: 1 },
    });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'discovery-run-42.cfg',
      content: '# old',
      size: 5,
      sha256: 'deadbeef1234',
      updated_at: '2026-12-30T09:00:00Z',
    });
    const saveSpy = vi.spyOn(api, 'saveConfigFile').mockResolvedValue({
      ok: true,
      path: 'discovery-run-42.cfg',
      sha256: 'newsha567890',
      config_hash: 'cfg-hash-2',
      message: 'Reloaded',
    });

    renderWithProviders(<DiscoveryPage user={adminUser} />);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /Apply to Config/i })).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: /Apply to Config/i }));
    fireEvent.click(screen.getByRole('button', { name: 'Validate & Apply' }));

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledWith({
        path: 'discovery-run-42.cfg',
        content: run.generated_cfg,
        message: 'Apply discovery scan run-42 (10.0.0.10)',
        expected_sha256: 'deadbeef1234',
      });
    });
    expect(screen.getByRole('status')).toHaveTextContent('Applied discovery-run-42.cfg');

    // Conflict (409) surfaces clear message
    saveSpy.mockRejectedValueOnce(new ApiError(409, 'conflict'));
    fireEvent.click(screen.getByRole('button', { name: /Apply to Config/i }));
    fireEvent.click(screen.getByRole('button', { name: 'Validate & Apply' }));
    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent(/changed concurrently/i);
    });
  });
});
