// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api, clearSession } from '../api/client';
import type { AuthUser, CheckInspectResponse, CheckTestResponse } from '../api/types';
import { OperationsPage } from '../pages/OperationsPage';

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

const delegatedEditorUser: AuthUser = {
  id: 3,
  username: 'editor',
  role: 'operator',
  display_name: 'Delegated Config Editor',
  can_manage_config: true,
};

const viewerUser: AuthUser = {
  id: 4,
  username: 'viewer',
  role: 'viewer',
  display_name: 'Read-Only Viewer',
};

function renderWithProviders(
  ui: React.ReactElement,
  initialEntries: React.ComponentProps<typeof MemoryRouter>['initialEntries'] = ['/operations'],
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

function mockOperationsBaseline() {
  vi.spyOn(api, 'listContactDowntimes').mockResolvedValue([]);
  vi.spyOn(api, 'getConfigContacts').mockResolvedValue(['oncall-sre']);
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
  vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 20 });
  vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 20 });
}

const sampleBuiltinInspect: CheckInspectResponse = {
  host_name: 'web-01',
  service_desc: 'HTTPS API',
  object_type: 'service',
  command_name: 'check_http_auth',
  command_line_redacted:
    'builtin://check_http -H $HOSTADDRESS$ -p $ARG1$ -S -H-auth $_SERVICEAPI_KEY$ -u $USER1$',
  resolved_argv_redacted: [
    'builtin://check_http',
    '-H',
    '10.0.1.10',
    '-p',
    '443',
    '-S',
    '--token',
    '[REDACTED]',
  ],
  macros: [
    { token: '$HOSTADDRESS$', source: 'host', value: '10.0.1.10', redacted: false },
    { token: '$ARG1$', source: 'arg', value: '443', redacted: false },
    { token: '$_SERVICEAPI_KEY$', source: 'service_custom_var', value: '[REDACTED]', redacted: true },
    { token: '$USER1$', source: 'user_macro', value: '[REDACTED]', redacted: true },
  ],
  is_builtin: true,
  builtin_plugin: 'check_http',
  can_test_builtin: true,
  check_interval: '5m0s',
  retry_interval: '1m0s',
  max_check_attempts: 3,
  check_period: '24x7',
  active_checks_enabled: true,
  passive_checks_enabled: true,
  poller_tag: 'dmz-eu',
  realm: 'EU-West',
};

const sampleExternalInspect: CheckInspectResponse = {
  host_name: 'legacy-db',
  object_type: 'host',
  command_name: 'check_nrpe_disk',
  command_line_redacted: '/usr/lib/nagios/plugins/check_nrpe -H $HOSTADDRESS$ -c check_disk',
  resolved_argv_redacted: [
    '/usr/lib/nagios/plugins/check_nrpe',
    '-H',
    '10.0.2.50',
    '-c',
    'check_disk',
  ],
  macros: [{ token: '$HOSTADDRESS$', source: 'host', value: '10.0.2.50', redacted: false }],
  is_builtin: false,
  can_test_builtin: false,
  check_interval: '3m0s',
  retry_interval: '30s',
  max_check_attempts: 4,
  check_period: 'workhours',
  active_checks_enabled: true,
  passive_checks_enabled: false,
  realm: 'Legacy',
};

const sampleLiveTestResponse: CheckTestResponse = {
  ok: false,
  exit_code: 1,
  state: 'WARNING',
  duration_ms: 84.5,
  output: 'HTTP WARNING: HTTP/1.1 200 OK - response time 1.25s (token=[REDACTED])',
  long_output: 'TLSv1.3 handshake: 12ms\nPeer CN: api.example.internal\nStatus: 200 OK',
  resolved_argv: ['builtin://check_http', '-H', '10.0.1.10', '-p', '443', '-S'],
  command_name: 'check_http_auth',
  builtin_plugin: 'check_http',
  perfdata: [
    {
      label: 'time',
      value: 1.25,
      uom: 's',
      warn: 1,
      crit: 2,
      min: 0,
      max: 10,
      status: 'warning',
    },
    {
      label: 'size',
      value: 4096,
      uom: 'B',
      min: 0,
      status: 'ok',
    },
    {
      label: 'error_rate',
      value: 12.5,
      uom: '%',
      warn: 5,
      crit: 10,
      min: 0,
      max: 100,
      status: 'critical',
    },
  ],
};

afterEach(() => {
  vi.restoreAllMocks();
  clearSession();
});

describe('Cycle 6B Track 4: Live Check & Plugin Diagnostics Workbench UI', () => {
  it('inspects a check via deep-link, displays macro provenance with redacted secret badges, copies argv, and runs admin live test with perfdata table', async () => {
    mockOperationsBaseline();
    const scrollIntoViewMock = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoViewMock;

    const writeTextMock = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: writeTextMock },
    });

    const inspectSpy = vi.spyOn(api, 'inspectCheck').mockResolvedValue(sampleBuiltinInspect);
    const testSpy = vi.spyOn(api, 'testCheck').mockResolvedValue(sampleLiveTestResponse);

    renderWithProviders(<OperationsPage user={adminUser} />, [
      '/operations?check_host=web-01&check_service=HTTPS+API#check-diagnostics',
    ]);

    const section = await screen.findByTestId('check-diagnostics-section');
    expect(section).toHaveAttribute('id', 'check-diagnostics');
    expect(scrollIntoViewMock).toHaveBeenCalled();

    // Pre-populated from ?check_host & ?check_service without polluting Notification Simulator.
    expect(within(section).getByLabelText('Check Host')).toHaveValue('web-01');
    expect(within(section).getByLabelText('Check Service')).toHaveValue('HTTPS API');
    const notifySection = screen.getByTestId('notify-diagnostics-section');
    expect(within(notifySection).getByLabelText('Target Host')).toHaveValue('');

    // Supply Command Override and submit Inspect Check.
    fireEvent.change(within(section).getByLabelText('Command Override (optional)'), {
      target: { value: 'check_http!-p 443 -S' },
    });
    fireEvent.click(within(section).getByTestId('check-inspect-submit'));

    await waitFor(() => {
      expect(inspectSpy).toHaveBeenCalledWith({
        host_name: 'web-01',
        service_desc: 'HTTPS API',
        command_override: 'check_http!-p 443 -S',
      });
    });

    // Effective command summary, built-in badge, redacted argv code block, and scheduling pills.
    expect(await within(section).findByTestId('check-command-name')).toHaveTextContent(
      'check_http_auth',
    );
    expect(within(section).getByTestId('check-builtin-badge')).toHaveTextContent(
      'Built-in: check_http',
    );
    const argvBlock = within(section).getByTestId('check-resolved-argv');
    expect(argvBlock).toHaveTextContent(
      'builtin://check_http -H 10.0.1.10 -p 443 -S --token [REDACTED]',
    );

    // 1-click Copy copies the redacted shell preview.
    fireEvent.click(within(section).getByTestId('check-copy-argv'));
    await waitFor(() => {
      expect(writeTextMock).toHaveBeenCalledWith(
        'builtin://check_http -H 10.0.1.10 -p 443 -S --token [REDACTED]',
      );
      expect(within(section).getByTestId('check-copy-argv')).toHaveTextContent('Copied');
    });

    const meta = within(section).getByTestId('check-scheduling-meta');
    expect(meta).toHaveTextContent('5m0s');
    expect(meta).toHaveTextContent('1m0s');
    expect(meta).toHaveTextContent('3');
    expect(meta).toHaveTextContent('24x7');
    expect(meta).toHaveTextContent('dmz-eu');
    expect(meta).toHaveTextContent('EU-West');

    // Macro provenance table with Redacted lock badges on sensitive macros.
    const macroTable = within(section).getByTestId('check-macro-table');
    expect(macroTable).toHaveTextContent('$HOSTADDRESS$');
    expect(macroTable).toHaveTextContent('10.0.1.10');
    expect(macroTable).toHaveTextContent('$_SERVICEAPI_KEY$');
    expect(macroTable).toHaveTextContent('Service Custom Var');
    expect(macroTable).toHaveTextContent('$USER1$');
    expect(macroTable).toHaveTextContent('User Macro');
    expect(within(macroTable).getAllByTestId('macro-redacted-badge')).toHaveLength(2);

    // Admin Live One-Shot Built-in Check Tester (clamping timeout 25 -> 15).
    const testBtn = within(section).getByTestId('check-test-submit');
    expect(testBtn).not.toBeDisabled();
    fireEvent.change(within(section).getByLabelText('Timeout (1–15s)'), {
      target: { value: '25' },
    });
    const scrollCallsBeforeTest = scrollIntoViewMock.mock.calls.length;
    fireEvent.click(testBtn);

    await waitFor(() => {
      expect(testSpy).toHaveBeenCalledWith({
        host_name: 'web-01',
        service_desc: 'HTTPS API',
        command_override: 'check_http!-p 443 -S',
        timeout_sec: 15,
      });
    });

    // Result card scrolled into view with exit code, WARNING amber badge, duration, output & collapsible long_output.
    const resultCard = await within(section).findByTestId('check-test-result');
    await waitFor(() => {
      expect(scrollIntoViewMock.mock.calls.length).toBeGreaterThan(scrollCallsBeforeTest);
    });
    expect(within(resultCard).getByTestId('check-test-state-badge')).toHaveTextContent('WARNING');
    expect(within(resultCard).getByTestId('check-test-state-badge').className).toContain('amber');
    expect(within(resultCard).getByTestId('check-test-exit-code')).toHaveTextContent('Exit 1');
    expect(within(resultCard).getByTestId('check-test-duration')).toHaveTextContent('84.5ms');
    expect(within(resultCard).getByTestId('check-test-output')).toHaveTextContent(
      'HTTP WARNING: HTTP/1.1 200 OK - response time 1.25s (token=[REDACTED])',
    );

    // Long output starts collapsed and expands on click.
    expect(within(resultCard).queryByTestId('check-test-long-output')).not.toBeInTheDocument();
    const longToggle = within(resultCard).getByTestId('check-test-long-output-toggle');
    expect(longToggle).toHaveTextContent('Long Output (3 lines)');
    fireEvent.click(longToggle);
    expect(within(resultCard).getByTestId('check-test-long-output')).toHaveTextContent(
      'Peer CN: api.example.internal',
    );

    // Parsed Perfdata & Threshold Evaluation Table (OK / WARNING / CRITICAL rows).
    const perfTable = within(resultCard).getByTestId('check-test-perfdata-table');
    expect(perfTable).toHaveTextContent('time');
    expect(perfTable).toHaveTextContent('1.25s');
    expect(perfTable).toHaveTextContent('1s');
    expect(perfTable).toHaveTextContent('2s');
    expect(perfTable).toHaveTextContent('0s / 10s');
    expect(perfTable).toHaveTextContent('WARNING');
    expect(perfTable).toHaveTextContent('size');
    expect(perfTable).toHaveTextContent('4096B');
    expect(perfTable).toHaveTextContent('OK');
    expect(perfTable).toHaveTextContent('error_rate');
    expect(perfTable).toHaveTextContent('12.5%');
    expect(perfTable).toHaveTextContent('CRITICAL');
  });

  it('disables Run Live Test Check with clear tooltip and notice when can_test_builtin is false', async () => {
    mockOperationsBaseline();
    vi.spyOn(api, 'inspectCheck').mockResolvedValue(sampleExternalInspect);
    const testSpy = vi.spyOn(api, 'testCheck').mockResolvedValue(sampleLiveTestResponse);

    renderWithProviders(<OperationsPage user={adminUser} />, ['/operations']);
    const section = await screen.findByTestId('check-diagnostics-section');

    fireEvent.change(within(section).getByLabelText('Check Host'), {
      target: { value: 'legacy-db' },
    });
    fireEvent.click(within(section).getByTestId('check-inspect-submit'));

    expect(await within(section).findByTestId('check-external-badge')).toHaveTextContent(
      'External Plugin',
    );

    const testBtn = within(section).getByTestId('check-test-submit');
    expect(testBtn).toBeDisabled();
    expect(testBtn).toHaveAttribute(
      'title',
      expect.stringContaining('External OS binaries cannot be executed via the web tester'),
    );
    expect(within(section).getByTestId('check-test-blocked-notice')).toHaveTextContent(
      /External OS binaries cannot be executed via the web tester/i,
    );
    expect(testSpy).not.toHaveBeenCalled();
  });

  it('allows viewers and operators to inspect checks while showing read-only live tester notices and gating command override', async () => {
    mockOperationsBaseline();
    const inspectSpy = vi.spyOn(api, 'inspectCheck').mockResolvedValue(sampleExternalInspect);

    // 1. Viewer: can inspect, no Command Override input, read-only notice for live tester.
    const viewerView = renderWithProviders(<OperationsPage user={viewerUser} />, ['/operations']);
    const viewerSection = await screen.findByTestId('check-diagnostics-section');
    expect(
      within(viewerSection).queryByLabelText('Command Override (optional)'),
    ).not.toBeInTheDocument();
    expect(within(viewerSection).queryByTestId('check-test-submit')).not.toBeInTheDocument();
    expect(within(viewerSection).getByTestId('check-test-readonly-notice')).toHaveTextContent(
      /Read-only \(viewer\): Admin role required to run live check tests/i,
    );

    fireEvent.change(within(viewerSection).getByLabelText('Check Host'), {
      target: { value: 'legacy-db' },
    });
    fireEvent.click(within(viewerSection).getByTestId('check-inspect-submit'));
    await waitFor(() => {
      expect(inspectSpy).toHaveBeenCalledWith({ host_name: 'legacy-db' });
    });
    expect(await within(viewerSection).findByTestId('check-command-name')).toHaveTextContent(
      'check_nrpe_disk',
    );
    viewerView.unmount();

    // 2. Operator without delegated config rights: no Command Override, read-only live tester notice.
    const opView = renderWithProviders(<OperationsPage user={operatorUser} />, ['/operations']);
    const opSection = await screen.findByTestId('check-diagnostics-section');
    expect(
      within(opSection).queryByLabelText('Command Override (optional)'),
    ).not.toBeInTheDocument();
    expect(within(opSection).queryByTestId('check-test-submit')).not.toBeInTheDocument();
    expect(within(opSection).getByTestId('check-test-readonly-notice')).toHaveTextContent(
      /Read-only \(operator\): Admin role required to run live check tests/i,
    );
    opView.unmount();

    // 3. Operator with delegated config rights (can_manage_config): sees Command Override, still read-only for live tester.
    renderWithProviders(<OperationsPage user={delegatedEditorUser} />, ['/operations']);
    const editorSection = await screen.findByTestId('check-diagnostics-section');
    expect(within(editorSection).getByLabelText('Command Override (optional)')).toBeInTheDocument();
    expect(within(editorSection).queryByTestId('check-test-submit')).not.toBeInTheDocument();
    expect(within(editorSection).getByTestId('check-test-readonly-notice')).toHaveTextContent(
      /Read-only \(operator\)/i,
    );
  });

  it('queries debounced host and service FilterCombobox options and validates API client requests', async () => {
    mockOperationsBaseline();
    const hostsPageSpy = vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [
        {
          name: 'edge-gw-01',
          alias: 'Edge GW 01',
          address: '10.1.0.1',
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
          host_name: 'edge-gw-01',
          description: 'TLS Handshake',
          display_name: 'TLS Handshake',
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
    const section = await screen.findByTestId('check-diagnostics-section');

    fireEvent.change(within(section).getByLabelText('Check Host'), {
      target: { value: 'edge-gw' },
    });
    await waitFor(() => {
      expect(hostsPageSpy).toHaveBeenCalledWith({ q: 'edge-gw', limit: 20 });
    });

    fireEvent.click(within(section).getByRole('button', { name: 'Service' }));
    fireEvent.change(within(section).getByLabelText('Check Service'), {
      target: { value: 'TLS' },
    });
    await waitFor(() => {
      expect(servicesPageSpy).toHaveBeenCalledWith({
        host: 'edge-gw',
        q: 'TLS',
        limit: 20,
      });
    });

    // Verify wire contract for api.inspectCheck and api.testCheck through fetch + Zod validation.
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        new Response(JSON.stringify(sampleBuiltinInspect), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(sampleLiveTestResponse), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );

    const inspected = await api.inspectCheck({ host_name: 'web-01', service_desc: 'HTTPS API' });
    expect(inspected.command_name).toBe('check_http_auth');
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      '/api/v1/checks/inspect',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ host_name: 'web-01', service_desc: 'HTTPS API' }),
      }),
    );

    const tested = await api.testCheck({
      host_name: 'web-01',
      service_desc: 'HTTPS API',
      timeout_sec: 10,
    });
    expect(tested.exit_code).toBe(1);
    expect(tested.perfdata).toHaveLength(3);
    expect(fetchMock).toHaveBeenNthCalledWith(
      2,
      '/api/v1/admin/checks/test',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ host_name: 'web-01', service_desc: 'HTTPS API', timeout_sec: 10 }),
      }),
    );
  });

  it('renders amber policy-blocked notice on netguard blocks and BP Rule Engine badge on bp_rule targets', async () => {
    mockOperationsBaseline();

    const bpInspect: CheckInspectResponse = {
      ...sampleExternalInspect,
      host_name: 'app-cluster',
      service_desc: 'Checkout SLA',
      object_type: 'service',
      command_name: 'bp_rule',
      command_line_redacted: 'bp_rule: web-01,HTTP & db-01,Postgres',
      resolved_argv_redacted: [],
      macros: [],
      is_builtin: false,
      can_test_builtin: false,
    };

    const blockedResponse: CheckTestResponse = {
      ok: false,
      exit_code: 2,
      state: 'BLOCKED',
      blocked_by_policy: true,
      duration_ms: 2.1,
      output:
        'Blocked by server network guard policy (configure FUSHINBAN_DISCOVERY_ALLOWED_CIDRS to allow this private/loopback target): TCP CRITICAL - 10.0.1.10:443 unreachable: netguard: target address blocked by network policy: private address 10.0.1.10',
      long_output: '',
      resolved_argv: ['builtin://check_tcp', '-H', '10.0.1.10', '-p', '443'],
      command_name: 'check_tcp',
      builtin_plugin: 'check_tcp',
      perfdata: [],
    };

    vi.spyOn(api, 'inspectCheck').mockResolvedValueOnce(bpInspect);
    vi.spyOn(api, 'testCheck').mockResolvedValueOnce(blockedResponse);

    renderWithProviders(<OperationsPage user={adminUser} />, ['/operations']);
    const section = await screen.findByTestId('check-diagnostics-section');

    // 1. BP rule target displays BP Rule Engine badge and explanation (not External Plugin).
    fireEvent.click(within(section).getByRole('button', { name: 'Service' }));
    fireEvent.change(within(section).getByLabelText('Check Host'), {
      target: { value: 'app-cluster' },
    });
    fireEvent.change(within(section).getByLabelText('Check Service'), {
      target: { value: 'Checkout SLA' },
    });
    fireEvent.click(within(section).getByTestId('check-inspect-submit'));

    expect(await within(section).findByTestId('check-bprule-badge')).toHaveTextContent(
      'BP Rule Engine',
    );
    expect(within(section).queryByTestId('check-external-badge')).not.toBeInTheDocument();
    expect(within(section).getByTestId('check-test-blocked-notice')).toHaveTextContent(
      /Business Process \(BP\) rule engine/i,
    );
    expect(within(section).getByTestId('check-test-submit')).toBeDisabled();

    // 2. Switch to host target and run live test returning blocked_by_policy: true.
    fireEvent.click(within(section).getByRole('button', { name: 'Host' }));
    fireEvent.change(within(section).getByRole('combobox', { name: 'Check Host' }), {
      target: { value: 'web-01' },
    });
    fireEvent.click(within(section).getByTestId('check-test-submit'));

    const resultCard = await within(section).findByTestId('check-test-result');
    const stateBadge = within(resultCard).getByTestId('check-test-state-badge');
    expect(stateBadge).toHaveTextContent('BLOCKED');
    expect(stateBadge.className).toContain('amber');
    const policyNotice = within(resultCard).getByTestId('check-test-policy-blocked-notice');
    expect(policyNotice).toHaveTextContent('Blocked by Network Guard Policy');
    expect(policyNotice).toHaveTextContent('FUSHINBAN_DISCOVERY_ALLOWED_CIDRS');
  });
});
