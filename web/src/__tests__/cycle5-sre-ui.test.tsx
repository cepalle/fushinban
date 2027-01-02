// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, api, clearSession } from '../api/client';
import type {
  AuthUser,
  HostDetailResponse,
  NotificationSimulationResult,
  ServiceDetailResponse,
  TopologySnapshot,
} from '../api/types';
import { TopologyPage } from '../pages/TopologyPage';
import { OperationsPage } from '../pages/OperationsPage';
import { HostDetailPage } from '../pages/HostDetailPage';
import { ServiceDetailPage } from '../pages/ServiceDetailPage';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Cluster Admin',
};

const operatorUser: AuthUser = {
  id: 2,
  username: 'operator',
  role: 'operator',
  display_name: 'SRE Operator',
};

const viewerUser: AuthUser = {
  id: 3,
  username: 'viewer',
  role: 'viewer',
  display_name: 'Read-Only Viewer',
};

function renderWithProviders(
  ui: React.ReactElement,
  initialEntries: React.ComponentProps<typeof MemoryRouter>['initialEntries'] = ['/'],
) {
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

const sampleTopology: TopologySnapshot = {
  config_hash: 'aaaa1111bbbb2222',
  source: '/etc/fushinban',
  realms: [{ name: 'All', default: true }],
  daemons: [
    {
      name: 'arbiter-01',
      role: 'arbiter',
      realm: 'All',
      address: '10.0.0.1',
      port: 7770,
      spare: false,
      active: true,
      healthy: true,
      config_hash: 'aaaa1111bbbb2222',
      version: '1.0.0',
      last_heartbeat: '2027-01-02T09:00:00Z',
      started_at: '2027-01-02T08:00:00Z',
      stats: {},
    },
    {
      name: 'sched-01',
      role: 'scheduler',
      realm: 'All',
      address: '10.0.0.2',
      port: 7768,
      spare: false,
      active: true,
      healthy: true,
      config_hash: 'stale000011112222',
      version: '1.0.0',
      last_heartbeat: '2027-01-02T09:00:00Z',
      started_at: '2027-01-02T08:00:00Z',
      needs_config_streak: 3,
      last_push_error: 'dial tcp 10.0.0.2:7768: connection refused',
      stats: {
        latency_p95_ms: 1450,
        latency_p95_5m_ms: 920,
        overdue_checks: 11,
        host_count: 42,
      },
    },
    {
      name: 'poller-01',
      role: 'poller',
      realm: 'All',
      address: '10.0.0.3',
      port: 7771,
      spare: false,
      active: true,
      healthy: true,
      config_hash: 'aaaa1111bbbb2222',
      version: '1.0.0',
      last_heartbeat: '2027-01-02T09:00:00Z',
      started_at: '2027-01-02T08:00:00Z',
      stats: {
        checks_executed: 500,
        checks_in_flight: 8113,
        external_in_flight: 48,
        max_slots: 64,
        exec_p95_ms: 42.5,
        exec_p95_5m_ms: 38.2,
        timeouts_1m: 2,
      },
    },
  ],
};

function mockOperationsBaseline() {
  vi.spyOn(api, 'listContactDowntimes').mockResolvedValue([]);
  vi.spyOn(api, 'getConfigContacts').mockResolvedValue(['oncall-sre', 'mgr-escalation']);
  vi.spyOn(api, 'maintenanceStats').mockResolvedValue({
    perfdata_rows: 100,
    hourly_rollup_rows: 10,
    history_rows: 20,
    notification_rows: 5,
    audit_rows: 12,
    output_dictionary_rows: 0,
    pruned_last_run: 0,
    rolled_up_last_run: 0,
    last_run_at: '2027-01-02T08:00:00Z',
  });
}

afterEach(() => {
  vi.restoreAllMocks();
  clearSession();
});

describe('Cycle 5 Topology SRE Telemetry & Targeted Satellite Resync', () => {
  it('renders Poller/Scheduler p95 telemetry, worker slots, drift/streak/error diagnostics, and admin Resync Config', async () => {
    const topoSpy = vi.spyOn(api, 'topology').mockResolvedValue(sampleTopology);
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: ['All'],
      host_groups: [],
      service_groups: [],
    });
    const resyncSpy = vi.spyOn(api, 'resyncDaemon').mockResolvedValue({
      ok: true,
      daemon: 'sched-01',
      role: 'scheduler',
      config_hash: 'aaaa1111bbbb2222',
      message: 'config slice pushed',
    });

    renderWithProviders(<TopologyPage user={adminUser} />, ['/topology']);

    // Poller telemetry pills & worker slot utilization progress bar
    expect(await screen.findByTestId('daemon-exec-p95-poller-01')).toHaveTextContent(
      'exec p95 42.5ms',
    );
    expect(screen.getByTestId('daemon-exec-p95-poller-01')).toHaveTextContent('(5m 38.2ms)');
    expect(screen.getByTestId('daemon-timeouts-poller-01')).toHaveTextContent('timeouts (1m): 2');
    const slotsEl = screen.getByTestId('daemon-slots-poller-01');
    expect(slotsEl).toHaveTextContent('48/64 (75%)');
    expect(within(slotsEl).getByRole('progressbar')).toHaveAttribute('aria-valuenow', '48');
    expect(within(slotsEl).getByRole('progressbar')).toHaveAttribute('aria-valuemax', '64');

    // Scheduler lag p95, overdue badge, sync retry streak & push error box
    expect(screen.getByTestId('daemon-lag-p95-sched-01')).toHaveTextContent('lag p95 1.45s');
    expect(screen.getByTestId('daemon-lag-p95-sched-01')).toHaveTextContent('(5m 920ms)');
    expect(screen.getByTestId('daemon-overdue-sched-01')).toHaveTextContent('overdue: 11');
    expect(screen.getByTestId('daemon-sync-streak-sched-01')).toHaveTextContent('sync retry ×3');
    expect(screen.getByTestId('daemon-push-error-sched-01')).toHaveTextContent(
      'dial tcp 10.0.0.2:7768: connection refused',
    );

    // Arbiter has no resync button; satellites do
    expect(screen.queryByTestId('daemon-resync-arbiter-01')).not.toBeInTheDocument();
    const resyncBtn = screen.getByTestId('daemon-resync-sched-01');
    fireEvent.click(resyncBtn);

    await waitFor(() => {
      expect(resyncSpy).toHaveBeenCalledWith('sched-01');
      expect(screen.getByText(/Resynced sched-01 \(aaaa1111\): config slice pushed/)).toBeInTheDocument();
    });
    // Topology query is invalidated and refetched after successful resync
    await waitFor(() => {
      expect(topoSpy).toHaveBeenCalledTimes(2);
    });
  });

  it('distinguishes 503 arbiter unavailable and 502 satellite push failed errors on resync', async () => {
    vi.spyOn(api, 'topology').mockResolvedValue(sampleTopology);
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: ['All'],
      host_groups: [],
      service_groups: [],
    });
    vi.spyOn(api, 'resyncDaemon')
      .mockRejectedValueOnce(
        new ApiError(503, 'active arbiter is unavailable', undefined, {
          status: 503,
          detail: 'active arbiter is unavailable',
          code: 'arbiter_unavailable',
        }),
      )
      .mockRejectedValueOnce(
        new ApiError(502, 'TLS handshake failed', undefined, {
          status: 502,
          detail: 'TLS handshake failed',
          code: 'resync_failed',
        }),
      );

    renderWithProviders(<TopologyPage user={adminUser} />, ['/topology']);

    const btn = await screen.findByTestId('daemon-resync-poller-01');
    fireEvent.click(btn);
    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent(
        'Arbiter unavailable (503): active arbiter is unavailable',
      );
    });

    fireEvent.click(btn);
    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent(
        'Satellite push failed (502): TLS handshake failed',
      );
    });
  });

  it('hides Resync Config buttons for viewer and operator roles', async () => {
    vi.spyOn(api, 'topology').mockResolvedValue(sampleTopology);
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: ['All'],
      host_groups: [],
      service_groups: [],
    });

    const first = renderWithProviders(<TopologyPage user={viewerUser} />, ['/topology']);
    expect(await screen.findByTestId('daemon-exec-p95-poller-01')).toBeInTheDocument();
    expect(screen.queryByTestId('daemon-resync-sched-01')).not.toBeInTheDocument();
    expect(screen.queryByTestId('daemon-resync-poller-01')).not.toBeInTheDocument();
    first.unmount();

    renderWithProviders(<TopologyPage user={operatorUser} />, ['/topology']);
    expect(await screen.findByTestId('daemon-lag-p95-sched-01')).toBeInTheDocument();
    expect(screen.queryByTestId('daemon-resync-sched-01')).not.toBeInTheDocument();
  });
});

describe('Cycle 5 Notification Routing Simulator & Live Test-Alert Diagnostics', () => {
  it('allows viewers to simulate suppressed and eligible escalated routing while showing a read-only test delivery notice', async () => {
    mockOperationsBaseline();

    const suppressedResult: NotificationSimulationResult = {
      object_type: 'service',
      host_name: 'web-01',
      service_desc: 'HTTP Latency',
      state: 'CRITICAL',
      notification_type: 'PROBLEM',
      notification_number: 1,
      timestamp: '2027-01-02T03:00:00Z',
      would_notify: false,
      suppression_reasons: ['in_downtime', 'outside_notification_period'],
      matched_escalations: [],
      contacts: [
        {
          contact_name: 'oncall-sre',
          eligible: false,
          commands: [],
          notification_ways: [],
          suppressed_reason: 'contact_downtime',
        },
      ],
    };

    const eligibleEscalatedResult: NotificationSimulationResult = {
      object_type: 'service',
      host_name: 'web-01',
      service_desc: 'HTTP Latency',
      state: 'CRITICAL',
      notification_type: 'PROBLEM',
      notification_number: 3,
      timestamp: '2027-01-02T09:00:00Z',
      would_notify: true,
      suppression_reasons: [],
      matched_escalations: ['tier2-escalation (#3..#5)'],
      contacts: [
        {
          contact_name: 'mgr-escalation',
          eligible: true,
          commands: ['notify-pager'],
          notification_ways: ['pager-24x7'],
          from_escalation: true,
        },
        {
          contact_name: 'junior-oncall',
          eligible: false,
          commands: [],
          notification_ways: [],
          suppressed_reason: 'min_business_impact',
          from_escalation: true,
        },
      ],
    };

    const simSpy = vi
      .spyOn(api, 'simulateNotifications')
      .mockResolvedValueOnce(suppressedResult)
      .mockResolvedValueOnce(eligibleEscalatedResult);

    renderWithProviders(
      <OperationsPage user={viewerUser} />,
      ['/operations?host=web-01&service=HTTP+Latency#notify-diagnostics'],
    );

    const section = await screen.findByTestId('notify-diagnostics-section');
    // Pre-populated from URL query params
    expect(within(section).getByLabelText('Target Host')).toHaveValue('web-01');
    expect(within(section).getByLabelText('Target Service')).toHaveValue('HTTP Latency');
    expect(within(section).getByLabelText('Simulated State')).toHaveValue('CRITICAL');

    // Viewer sees clean read-only notice for live test alerts and NO Send Test Alert buttons
    expect(within(section).getByTestId('test-alert-readonly-notice')).toHaveTextContent(
      /Admin role required to send live test alerts/i,
    );
    expect(within(section).queryByTestId('test-alert-submit')).not.toBeInTheDocument();

    // Run suppressed simulation
    fireEvent.click(within(section).getByTestId('sim-submit-btn'));

    await waitFor(() => {
      expect(simSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          host_name: 'web-01',
          service_desc: 'HTTP Latency',
          state: 'CRITICAL',
          notification_type: 'PROBLEM',
          notification_number: 1,
        }),
      );
      expect(within(section).getByTestId('sim-verdict-banner')).toHaveTextContent(
        'Suppressed — No alert would be sent',
      );
    });

    const gates = within(section).getByTestId('sim-suppression-gates');
    expect(gates).toHaveTextContent('In Downtime');
    expect(gates).toHaveTextContent('Outside Notification Period');
    expect(within(section).getByTestId('sim-contacts-table')).toHaveTextContent('Contact Downtime');
    expect(within(section).getByTestId('sim-contacts-table')).toHaveTextContent('Blocked');

    // Bump notification number to 3 and problem duration to 15 min to test escalation + delay
    fireEvent.change(within(section).getByLabelText('Notification # (Escalation)'), {
      target: { value: '3' },
    });
    fireEvent.change(within(section).getByLabelText('Problem Duration (min)'), {
      target: { value: '15' },
    });
    fireEvent.click(within(section).getByTestId('sim-submit-btn'));

    await waitFor(() => {
      expect(simSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({
          notification_number: 3,
          problem_duration_sec: 900,
        }),
      );
      expect(within(section).getByTestId('sim-verdict-banner')).toHaveTextContent(
        'Would Notify (1 eligible contact(s))',
      );
    });
    expect(within(section).getByTestId('sim-matched-escalations')).toHaveTextContent(
      'tier2-escalation (#3..#5)',
    );
    const table = within(section).getByTestId('sim-contacts-table');
    expect(table).toHaveTextContent('mgr-escalation');
    expect(table).toHaveTextContent('Escalated');
    expect(table).toHaveTextContent('Eligible');
    expect(table).toHaveTextContent('pager-24x7');
    expect(table).toHaveTextContent('notify-pager');
    expect(table).toHaveTextContent('Below Min Business Impact');
    // Viewer still has no row-level Send Test Alert button
    expect(within(table).queryByTestId('sim-send-test-mgr-escalation')).not.toBeInTheDocument();
  });

  it('allows admins to dispatch live test alerts from eligible simulated rows and standalone form with structured diagnostics', async () => {
    mockOperationsBaseline();

    vi.spyOn(api, 'simulateNotifications').mockResolvedValue({
      object_type: 'host',
      host_name: 'db-01',
      state: 'DOWN',
      notification_type: 'PROBLEM',
      notification_number: 1,
      timestamp: '2027-01-02T09:10:00Z',
      would_notify: true,
      suppression_reasons: [],
      matched_escalations: [],
      contacts: [
        {
          contact_name: 'oncall-sre',
          eligible: true,
          commands: ['notify-webhook-sre'],
          notification_ways: ['slack-ops'],
        },
      ],
    });

    const testSpy = vi
      .spyOn(api, 'testNotification')
      .mockResolvedValueOnce({
        ok: true,
        contact_name: 'oncall-sre',
        command: 'notify-webhook-sre',
        channel: 'notify_webhook',
        latency_ms: 84.5,
        output: 'HTTP 200 OK - delivered to webhook',
      })
      .mockResolvedValueOnce({
        ok: false,
        contact_name: 'mgr-escalation',
        command: 'notify-smtp',
        channel: 'notify_smtp',
        latency_ms: 1200,
        output: '',
        error: 'SMTP 550 mailbox unavailable',
      });

    renderWithProviders(<OperationsPage user={adminUser} />, ['/operations']);
    const section = await screen.findByTestId('notify-diagnostics-section');

    // Run simulation for host db-01
    fireEvent.change(within(section).getByLabelText('Target Host'), {
      target: { value: 'db-01' },
    });
    fireEvent.click(within(section).getByTestId('sim-submit-btn'));

    // Click row-level Send Test Alert on eligible contact -> scrolls test result card into view
    const scrollIntoViewSpy = vi.fn();
    HTMLElement.prototype.scrollIntoView = scrollIntoViewSpy;
    try {
      const rowSendBtn = await within(section).findByTestId('sim-send-test-oncall-sre');
      fireEvent.click(rowSendBtn);

      await waitFor(() => {
        expect(testSpy).toHaveBeenCalledWith({
          contact_name: 'oncall-sre',
          host_name: 'db-01',
          command_name: 'notify-webhook-sre',
        });
      });

      const resultCard = await within(section).findByTestId('test-alert-result');
      expect(resultCard).toHaveTextContent('OK');
      expect(resultCard).toHaveTextContent('oncall-sre');
      expect(resultCard).toHaveTextContent('notify_webhook');
      expect(resultCard).toHaveTextContent('notify-webhook-sre');
      expect(resultCard).toHaveTextContent('84.5ms');
      expect(resultCard).toHaveTextContent('HTTP 200 OK - delivered to webhook');
      await waitFor(() => {
        expect(scrollIntoViewSpy).toHaveBeenCalledWith({ behavior: 'smooth', block: 'nearest' });
      });
    } finally {
      Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView');
    }

    // Submit standalone Live Test-Alert form with custom channel + message -> Failed result card
    fireEvent.change(within(section).getByLabelText('Target Contact'), {
      target: { value: 'mgr-escalation' },
    });
    fireEvent.change(within(section).getByLabelText('Channel (optional)'), {
      target: { value: 'notify_smtp' },
    });
    fireEvent.change(within(section).getByLabelText('Custom Test Message (optional)'), {
      target: { value: '[FUSHINBAN TEST] Drill' },
    });
    fireEvent.click(within(section).getByTestId('test-alert-submit'));

    await waitFor(() => {
      expect(testSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({
          contact_name: 'mgr-escalation',
          channel: 'notify_smtp',
          message: '[FUSHINBAN TEST] Drill',
        }),
      );
      expect(within(section).getByTestId('test-alert-result')).toHaveTextContent('Failed');
      expect(within(section).getByTestId('test-alert-result')).toHaveTextContent(
        'SMTP 550 mailbox unavailable',
      );
    });
  });

  it('shows read-only live test alert notice for operator role as well', async () => {
    mockOperationsBaseline();
    renderWithProviders(<OperationsPage user={operatorUser} />, ['/operations']);
    const section = await screen.findByTestId('notify-diagnostics-section');
    expect(within(section).getByTestId('test-alert-readonly-notice')).toHaveTextContent(
      /Read-only \(operator\)/i,
    );
    expect(within(section).queryByTestId('test-alert-submit')).not.toBeInTheDocument();
  });

  it('deferred-scrolls and focuses Target Host on Simulate Alerts deep-link navigation', async () => {
    mockOperationsBaseline();
    const scrollIntoViewSpy = vi.fn();
    HTMLElement.prototype.scrollIntoView = scrollIntoViewSpy;
    try {
      renderWithProviders(
        <OperationsPage user={viewerUser} />,
        ['/operations?host=web-01#notify-diagnostics'],
      );
      const section = await screen.findByTestId('notify-diagnostics-section');
      const hostInput = within(section).getByLabelText('Target Host');
      await waitFor(() => {
        expect(scrollIntoViewSpy).toHaveBeenCalledWith({ behavior: 'smooth', block: 'start' });
        expect(hostInput).toHaveFocus();
      });
    } finally {
      Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView');
    }
  });

  it('populates debounced host and service autocomplete suggestions via server search', async () => {
    mockOperationsBaseline();
    const hostsPageSpy = vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [
        {
          name: 'web-prod-01',
          alias: 'Web Prod 01',
          address: '10.0.1.11',
          realm: 'All',
          state: 0,
          state_type: 1,
          attempt: 1,
          max_attempts: 3,
          output: 'OK',
          latency_ms: 1,
          execution_time_ms: 2,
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
          updated_at: '2027-01-02T09:00:00Z',
        },
      ],
      total: 1,
      limit: 20,
    });
    const servicesPageSpy = vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [
        {
          host_name: 'web-prod-01',
          description: 'HTTPS Cert Expiry',
          display_name: 'HTTPS Cert Expiry',
          realm: 'All',
          state: 0,
          state_type: 1,
          attempt: 1,
          max_attempts: 3,
          output: 'OK',
          latency_ms: 1,
          execution_time_ms: 2,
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
          updated_at: '2027-01-02T09:00:00Z',
        },
      ],
      total: 1,
      limit: 20,
    });

    renderWithProviders(<OperationsPage user={adminUser} />, ['/operations']);
    const section = await screen.findByTestId('notify-diagnostics-section');

    fireEvent.change(within(section).getByLabelText('Target Host'), {
      target: { value: 'web-prod' },
    });

    await waitFor(() => {
      expect(hostsPageSpy).toHaveBeenCalledWith({ q: 'web-prod', limit: 20 });
    });

    fireEvent.click(within(section).getByRole('button', { name: 'Service' }));
    fireEvent.change(within(section).getByLabelText('Target Service'), {
      target: { value: 'HTTPS' },
    });

    await waitFor(() => {
      expect(servicesPageSpy).toHaveBeenCalledWith({
        host: 'web-prod',
        q: 'HTTPS',
        limit: 20,
      });
    });
  });
});

describe('Cycle 5 Simulate Alerts Deep-links on Host & Service Detail Pages', () => {
  it('renders Simulate Alerts deep-link on HostDetailPage and ServiceDetailPage for viewers', async () => {
    const hostResp: HostDetailResponse = {
      host: {
        name: 'web-01',
        alias: 'Web 01',
        address: '10.0.1.10',
        realm: 'All',
        state: 1,
        state_type: 1,
        attempt: 3,
        max_attempts: 3,
        output: 'PING CRITICAL',
        latency_ms: 5,
        execution_time_ms: 12,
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
        updated_at: '2027-01-02T09:00:00Z',
      },
      services: [],
      downtimes: [],
      acknowledgements: [],
      comments: [],
      history: [],
      host_history: [],
      metrics: [],
    };
    const svcResp: ServiceDetailResponse = {
      service: {
        host_name: 'web-01',
        description: 'HTTP Latency',
        display_name: 'HTTP Latency',
        realm: 'All',
        state: 2,
        state_type: 1,
        attempt: 3,
        max_attempts: 3,
        output: 'HTTP CRITICAL - 500ms',
        latency_ms: 4,
        execution_time_ms: 15,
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
        updated_at: '2027-01-02T09:00:00Z',
      },
      downtimes: [],
      acknowledgements: [],
      comments: [],
      history: [],
      metrics: [],
    };

    vi.spyOn(api, 'hostDetail').mockResolvedValue(hostResp);
    vi.spyOn(api, 'serviceDetail').mockResolvedValue(svcResp);

    const first = renderWithProviders(
      <Routes>
        <Route path="/hosts/:name" element={<HostDetailPage user={viewerUser} />} />
      </Routes>,
      ['/hosts/web-01'],
    );
    const hostSimLink = await screen.findByRole('link', { name: /Simulate Alerts/i });
    expect(hostSimLink).toHaveAttribute('href', '/operations?host=web-01#notify-diagnostics');
    first.unmount();

    renderWithProviders(
      <Routes>
        <Route path="/services/:host/:service" element={<ServiceDetailPage user={viewerUser} />} />
      </Routes>,
      ['/services/web-01/HTTP%20Latency'],
    );
    const svcSimLink = await screen.findByRole('link', { name: /Simulate Alerts/i });
    expect(svcSimLink).toHaveAttribute(
      'href',
      '/operations?host=web-01&service=HTTP+Latency#notify-diagnostics',
    );
  });
});
