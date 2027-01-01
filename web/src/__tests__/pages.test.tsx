// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import type { AuthUser, ConfigObjectsResponse, DiscoveryRun } from '../api/types';
import { UsersPage } from '../pages/UsersPage';
import { DiscoveryPage } from '../pages/DiscoveryPage';
import { HistoryPage } from '../pages/HistoryPage';
import { ConfigPage } from '../pages/ConfigPage';
import { HostDetailPage } from '../pages/HostDetailPage';
import { ServiceDetailPage } from '../pages/ServiceDetailPage';
import { Layout } from '../components/Layout';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Cluster Admin',
  created_at: '2026-12-01T08:00:00Z',
};

const operatorUser: AuthUser = {
  id: 2,
  username: 'ops',
  role: 'operator',
  display_name: 'On-Call Operator',
  created_at: '2026-12-05T09:30:00Z',
};

const viewerUser: AuthUser = {
  id: 3,
  username: 'viewer',
  role: 'viewer',
  display_name: 'Read Only',
  created_at: '2026-12-10T10:00:00Z',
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
});

describe('UsersPage (Users & RBAC)', () => {
  it('shows a read-only notice for non-admin users without fetching users', () => {
    const listSpy = vi.spyOn(api, 'listUsers');
    renderWithProviders(<UsersPage user={viewerUser} />);

    expect(screen.getByText('Administrator Access Required')).toBeInTheDocument();
    expect(screen.getAllByText('viewer').length).toBeGreaterThanOrEqual(2);
    expect(listSpy).not.toHaveBeenCalled();
  });

  it('lists users, disables self-delete, and supports create, edit, and delete modals', async () => {
    const listSpy = vi.spyOn(api, 'listUsers').mockResolvedValue([adminUser, operatorUser, viewerUser]);
    const createSpy = vi.spyOn(api, 'createUser').mockResolvedValue({
      id: 4,
      username: 'alice',
      display_name: 'Alice SRE',
      role: 'operator',
      created_at: '2026-12-28T11:00:00Z',
    });
    const updateSpy = vi.spyOn(api, 'updateUser').mockResolvedValue({
      ...operatorUser,
      role: 'admin',
      display_name: 'Lead Operator',
    });
    const deleteSpy = vi.spyOn(api, 'deleteUser').mockResolvedValue({ ok: true });

    renderWithProviders(<UsersPage user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByText('Cluster Admin')).toBeInTheDocument();
    });
    expect(listSpy).toHaveBeenCalled();
    expect(screen.getByText('On-Call Operator')).toBeInTheDocument();

    const requireRow = (label: string): HTMLTableRowElement => {
      const row = screen.getByText(label).closest('tr');
      if (!row) throw new Error(`Expected table row for ${label}`);
      return row;
    };

    // Self delete button is disabled
    const adminRow = requireRow('Cluster Admin');
    expect(within(adminRow).getByRole('button', { name: /Delete/i })).toBeDisabled();

    // Create new user modal enforces minLength=8 and maxLength=72 on password inputs
    fireEvent.click(screen.getByRole('button', { name: /New User/i }));
    const createDialog = screen.getByRole('dialog');
    const createPwd = within(createDialog).getByLabelText('Password');
    expect(createPwd).toHaveAttribute('minLength', '8');
    expect(createPwd).toHaveAttribute('maxLength', '72');
    fireEvent.change(within(createDialog).getByLabelText('Username'), { target: { value: 'alice' } });
    fireEvent.change(within(createDialog).getByLabelText('Display Name'), { target: { value: 'Alice SRE' } });
    fireEvent.change(within(createDialog).getByLabelText('Role'), { target: { value: 'operator' } });
    fireEvent.change(createPwd, { target: { value: 'supersecret' } });
    fireEvent.click(within(createDialog).getByRole('button', { name: 'Create User' }));

    await waitFor(() => {
      expect(createSpy).toHaveBeenCalledWith({
        username: 'alice',
        display_name: 'Alice SRE',
        role: 'operator',
        password: 'supersecret',
      });
    });

    // Edit operator user without resetting password; reset input also enforces 8..72 bounds
    const opsRow = requireRow('On-Call Operator');
    fireEvent.click(within(opsRow).getByRole('button', { name: /Edit/i }));
    const editDialog = screen.getByRole('dialog');
    const editPwd = within(editDialog).getByLabelText(/Reset Password/i);
    expect(editPwd).toHaveAttribute('minLength', '8');
    expect(editPwd).toHaveAttribute('maxLength', '72');
    fireEvent.change(within(editDialog).getByLabelText('Display Name'), { target: { value: 'Lead Operator' } });
    fireEvent.change(within(editDialog).getByLabelText('Role'), { target: { value: 'admin' } });
    fireEvent.click(within(editDialog).getByRole('button', { name: 'Save Changes' }));

    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith(2, {
        display_name: 'Lead Operator',
        role: 'admin',
      });
    });

    // Delete viewer user via confirmation modal
    const viewerRow = requireRow('Read Only');
    fireEvent.click(within(viewerRow).getByRole('button', { name: /Delete/i }));
    const deleteDialog = screen.getByRole('dialog');
    fireEvent.click(within(deleteDialog).getByRole('button', { name: 'Confirm Delete' }));

    await waitFor(() => {
      expect(deleteSpy).toHaveBeenCalledWith(3);
    });
  });
});

describe('DiscoveryPage (Network Discovery)', () => {
  const historicalRun: DiscoveryRun = {
    id: 'run-old',
    targets: '10.0.0.5',
    ports: [80, 5432],
    triggered_by: 'admin',
    started_at: '2026-12-28T09:00:00Z',
    completed_at: '2026-12-28T09:00:02Z',
    hosts_found: 1,
    results: [
      {
        address: '10.0.0.5',
        hostname: 'db-legacy-01',
        open_ports: [5432],
        matched_rules: ['postgres-rule'],
        host_template: 'linux-db',
        suggested_groups: ['databases'],
        suggested_services: ['PostgreSQL Port'],
      },
    ],
    generated_cfg: 'define host {\n  host_name db-legacy-01\n  address 10.0.0.5\n}',
  };

  const freshRun: DiscoveryRun = {
    id: 'run-new',
    targets: '127.0.0.1',
    ports: [80, 443, 8090],
    triggered_by: 'ops',
    started_at: '2026-12-28T11:00:00Z',
    completed_at: '2026-12-28T11:00:01Z',
    hosts_found: 1,
    results: [
      {
        address: '127.0.0.1',
        hostname: 'fushinban-edge-01',
        open_ports: [80, 8090],
        http_title: 'Fushinban Console',
        matched_rules: ['http-web', 'fushinban-api'],
        host_template: 'generic-web',
        suggested_groups: ['web-servers'],
        suggested_services: ['HTTP', 'Shinken API'],
      },
    ],
    generated_cfg: 'define host {\n  host_name fushinban-edge-01\n  address 127.0.0.1\n}',
  };

  it('launches a scan, renders discovered hosts & cfg, validates inline, and switches history', async () => {
    vi.spyOn(api, 'listDiscoveryRuns').mockResolvedValue([historicalRun]);
    vi.spyOn(enterpriseApi, 'listDiscoveryRules').mockResolvedValue([]);
    vi.spyOn(enterpriseApi, 'listSources').mockResolvedValue([]);
    const scanSpy = vi.spyOn(api, 'runDiscovery').mockResolvedValue(freshRun);
    const valSpy = vi.spyOn(api, 'validateConfig').mockResolvedValueOnce({
      valid: true,
      hash: 'abc123def',
    });

    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

    renderWithProviders(<DiscoveryPage user={adminUser} />);

    // Persisted historical run loads initially
    await waitFor(() => {
      expect(screen.getByText('db-legacy-01')).toBeInTheDocument();
    });

    // Launch new scan
    fireEvent.change(screen.getByLabelText(/Targets/i), { target: { value: '127.0.0.1' } });
    fireEvent.change(screen.getByLabelText(/TCP Ports/i), { target: { value: '80, 443, 8090' } });
    fireEvent.click(screen.getByRole('button', { name: /Run Scan/i }));

    await waitFor(() => {
      expect(scanSpy).toHaveBeenCalledWith({ targets: '127.0.0.1', ports: [80, 443, 8090] });
    });

    expect(screen.getByText('fushinban-edge-01')).toBeInTheDocument();
    expect(screen.getByText('Fushinban Console')).toBeInTheDocument();
    expect(screen.getByText('http-web')).toBeInTheDocument();
    expect(screen.getByText('tpl: generic-web')).toBeInTheDocument();
    expect(screen.getByText('Shinken API')).toBeInTheDocument();

    // Copy generated cfg
    fireEvent.click(screen.getByRole('button', { name: /^Copy$/i }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith(freshRun.generated_cfg);
    });

    // Validate generated cfg inline (valid)
    fireEvent.click(screen.getByRole('button', { name: /Validate in Sandbox/i }));
    await waitFor(() => {
      expect(valSpy).toHaveBeenCalledWith(freshRun.generated_cfg, 'discovery-run-new.cfg');
      expect(screen.getByText(/Sandbox Valid · SHA-256 abc123def/)).toBeInTheDocument();
    });

    // Select previous run from history and verify invalid sandbox feedback
    fireEvent.click(screen.getByRole('button', { name: /10\.0\.0\.5/i }));
    expect(screen.getByText('db-legacy-01')).toBeInTheDocument();

    valSpy.mockResolvedValueOnce({
      valid: false,
      errors: [{ severity: 'error', object: 'host:db-legacy-01', line: 3, message: 'missing check_command' }],
    });
    fireEvent.click(screen.getByRole('button', { name: /Validate in Sandbox/i }));
    await waitFor(() => {
      expect(screen.getByText(/Sandbox Failed · 1 error\(s\)/)).toBeInTheDocument();
      expect(screen.getByText(/missing check_command/)).toBeInTheDocument();
    });
  });

  it('disables Run Scan and skips listDiscoveryRuns for operator and viewer users (admin-only gate), and cleans up clipboard timer', async () => {
    const listSpy = vi.spyOn(api, 'listDiscoveryRuns').mockResolvedValue([historicalRun]);
    const rulesSpy = vi.spyOn(enterpriseApi, 'listDiscoveryRules').mockResolvedValue([]);
    const sourcesSpy = vi.spyOn(enterpriseApi, 'listSources').mockResolvedValue([]);
    const { unmount } = renderWithProviders(<DiscoveryPage user={operatorUser} />);

    expect(screen.getByRole('button', { name: /Run Scan/i })).toBeDisabled();
    expect(screen.getByText(/Admin role required to run scans/i)).toBeInTheDocument();
    expect(listSpy).not.toHaveBeenCalled();
    expect(rulesSpy).not.toHaveBeenCalled();
    expect(sourcesSpy).not.toHaveBeenCalled();
    unmount();

    const viewerView = renderWithProviders(<DiscoveryPage user={viewerUser} />);
    expect(screen.getByRole('button', { name: /Run Scan/i })).toBeDisabled();
    expect(screen.getByText(/Admin role required to run scans/i)).toBeInTheDocument();
    expect(listSpy).not.toHaveBeenCalled();
    expect(rulesSpy).not.toHaveBeenCalled();
    expect(sourcesSpy).not.toHaveBeenCalled();
    viewerView.unmount();

    const clearSpy = vi.spyOn(globalThis, 'clearTimeout');
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });
    const adminView = renderWithProviders(<DiscoveryPage user={adminUser} />);
    await waitFor(() => {
      expect(screen.getByText('db-legacy-01')).toBeInTheDocument();
    });
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(rulesSpy).toHaveBeenCalledTimes(1);
    expect(sourcesSpy).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole('button', { name: /^Copy$/i }));
    await waitFor(() => expect(writeText).toHaveBeenCalled());
    adminView.unmount();
    expect(clearSpy).toHaveBeenCalled();
  });

  it('shows QueryStateGuard error banner when discovery history fails to load', async () => {
    vi.spyOn(api, 'listDiscoveryRuns').mockRejectedValue(new Error('discovery backend down'));
    vi.spyOn(enterpriseApi, 'listDiscoveryRules').mockResolvedValue([]);
    vi.spyOn(enterpriseApi, 'listSources').mockResolvedValue([]);
    renderWithProviders(<DiscoveryPage user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByTestId('query-error-banner')).toBeInTheDocument();
    });
    expect(screen.getByText(/discovery backend down/i)).toBeInTheDocument();
  });
});

describe('ConfigPage (Validator & Compiled Object Browser)', () => {
  const sampleConfig: ConfigObjectsResponse = {
    hash: 'sha256-deadbeef',
    source: '/etc/fushinban',
    loaded_at: '2026-12-28T10:00:00Z',
    counts: { hosts: 2, services: 1, commands: 1, contacts: 1, time_periods: 1, realms: 1 },
    hosts: [
      {
        name: 'web-01',
        alias: 'Frontend Web',
        address: '10.0.1.10',
        realm: 'EU',
        check_command: 'check_ping',
        business_impact: 4,
        event_handler: 'restart_nginx',
        check_modulations: ['night_check'],
      },
      {
        name: 'db-01',
        alias: 'Primary Postgres',
        address: '10.0.2.20',
        realm: 'All',
        check_command: 'check_tcp!5432',
        business_impact: 5,
      },
    ],
    services: [
      {
        host_name: 'web-01',
        description: 'Checkout BP',
        bp_rule: 'web-01 & db-01',
        realm: 'EU',
        check_period: '24x7',
        business_impact: 5,
      },
    ],
    commands: [{ name: 'check_ping', command_line: 'builtin://check_tcp $HOSTADDRESS$ 80' }],
    time_periods: [
      {
        name: '24x7',
        alias: 'Always On',
        weekdays: { '1': [{ start_min: 0, end_min: 1440 }] },
      },
    ],
    contacts: [
      {
        name: 'oncall',
        alias: 'SRE Primary',
        email: 'sre@example.com',
        host_notification_period: '24x7',
        service_notification_period: '24x7',
        contact_groups: ['sre-team'],
      },
    ],
    check_modulations: [{ name: 'night_check', check_command: 'check_slow', check_period: 'night' }],
    result_modulations: [
      { name: 'crit_to_warn', exit_codes_match: [2], exit_code_modulation: 1, modulation_period: 'maintenance' },
    ],
    business_impact_modulations: [{ name: 'peak_bi', business_impact: 5, modulation_period: 'workhours' }],
    macro_modulations: [{ name: 'strict_thresh', modulation_period: 'peak', macros: { _WARN: '50' } }],
    discovery_rules: [
      {
        name: 'detect-postgres',
        matches_ports: [5432],
        matches_banner: 'PostgreSQL',
        host_template: 'db-template',
        add_host_groups: ['pg-cluster'],
        add_services: ['PG Connections'],
        realm: 'All',
      },
    ],
    realms: [{ name: 'All', default: true, realm_members: ['EU'] }],
    host_dependencies: [{ host_name: 'core-gw', dependent_host_name: 'web-01', execution_failure_criteria: ['d'] }],
    service_dependencies: [
      {
        host_name: 'db-01',
        service_description: 'Postgres',
        dependent_host_name: 'web-01',
        dependent_service_description: 'API',
        notification_failure_criteria: ['c'],
      },
    ],
    service_escalations: [
      {
        host_name: 'web-01',
        service_description: 'Checkout BP',
        first_notification: 2,
        last_notification: 5,
        contacts: ['oncall'],
      },
    ],
  };

  it('lazy-loads compiled objects only when Compiled Objects tab is active and filters live with search', async () => {
    const cfgSpy = vi.spyOn(api, 'configObjects').mockResolvedValue(sampleConfig);
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({ files: [] });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);
    renderWithProviders(<ConfigPage user={adminUser} />);

    // Opening ConfigPage on default File Editor tab (or Validator/Legacy Importer) must NOT fetch /api/v1/config.
    expect(screen.getByRole('button', { name: /Hot Reload Arbiter/i })).toBeInTheDocument();
    expect(cfgSpy).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('tab', { name: 'Validator Sandbox' }));
    expect(cfgSpy).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('tab', { name: 'Legacy Importer' }));
    expect(cfgSpy).not.toHaveBeenCalled();

    // Switching to Compiled Objects triggers lazy fetch and renders object browser.
    fireEvent.click(screen.getByRole('tab', { name: 'Compiled Objects' }));
    await waitFor(() => {
      expect(screen.getByText('web-01')).toBeInTheDocument();
    });
    expect(cfgSpy).toHaveBeenCalledTimes(1);
    expect(screen.getByText('db-01')).toBeInTheDocument();

    // Live debounced search filtering on Hosts
    const searchInput = screen.getByLabelText('Filter compiled objects');
    fireEvent.change(searchInput, { target: { value: 'db-01' } });
    await waitFor(() => {
      expect(screen.queryByText('web-01')).not.toBeInTheDocument();
    });
    expect(screen.getByText('db-01')).toBeInTheDocument();

    fireEvent.change(searchInput, { target: { value: '' } });
    await waitFor(() => {
      expect(screen.getByText('web-01')).toBeInTheDocument();
    });

    // Services tab
    fireEvent.click(screen.getByRole('tab', { name: /Services/i }));
    expect(screen.getByText(/BP: web-01 & db-01/)).toBeInTheDocument();

    // Commands tab
    fireEvent.click(screen.getByRole('tab', { name: /Commands/i }));
    expect(screen.getByText('builtin://check_tcp $HOSTADDRESS$ 80')).toBeInTheDocument();

    // TimePeriods tab
    fireEvent.click(screen.getByRole('tab', { name: /TimePeriods/i }));
    expect(screen.getByText(/Mon 00:00-24:00/)).toBeInTheDocument();

    // Contacts tab
    fireEvent.click(screen.getByRole('tab', { name: /Contacts/i }));
    expect(screen.getByText('sre@example.com')).toBeInTheDocument();

    // Modulations tab (all 4 kinds)
    fireEvent.click(screen.getByRole('tab', { name: /Modulations/i }));
    expect(screen.getByText('night_check')).toBeInTheDocument();
    expect(screen.getByText('crit_to_warn')).toBeInTheDocument();
    expect(screen.getByText('peak_bi')).toBeInTheDocument();
    expect(screen.getByText('strict_thresh')).toBeInTheDocument();
    expect(screen.getByText('_WARN=50')).toBeInTheDocument();

    // Discovery Rules tab
    fireEvent.click(screen.getByRole('tab', { name: /Discovery Rules/i }));
    expect(screen.getByText('detect-postgres')).toBeInTheDocument();
    expect(screen.getByText('PG Connections')).toBeInTheDocument();

    // Realms tab
    fireEvent.click(screen.getByRole('tab', { name: /Realms/i }));
    expect(screen.getByText('DEFAULT')).toBeInTheDocument();
    expect(screen.getByText('EU')).toBeInTheDocument();

    // Dependencies & Escalations tab
    fireEvent.click(screen.getByRole('tab', { name: /Dependencies & Escalations/i }));
    expect(screen.getByText('core-gw')).toBeInTheDocument();
    expect(screen.getByText('db-01/Postgres')).toBeInTheDocument();
    expect(screen.getByText(/web-01\/Checkout BP \(#2\.\.#5\)/)).toBeInTheDocument();
  });

  it('renders reload errors with role="alert" instead of role="status"', async () => {
    vi.spyOn(api, 'configObjects').mockResolvedValue(sampleConfig);
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({ files: [] });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);
    vi.spyOn(api, 'reloadConfig').mockRejectedValueOnce(new Error('arbiter reload refused'));

    renderWithProviders(<ConfigPage user={adminUser} />);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /Hot Reload Arbiter/i })).toBeInTheDocument();
    });
    fireEvent.click(screen.getByRole('button', { name: /Hot Reload Arbiter/i }));

    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent('arbiter reload refused');
    });
  });
});

describe('HostDetailPage & ServiceDetailPage v2 upgrades', () => {
  it('renders event handler, modulations, toggles, and ack/downtime/comment actions on HostDetailPage', async () => {
    vi.spyOn(api, 'hostDetail').mockResolvedValue({
      host: {
        name: 'web-01',
        alias: 'Web Node 1',
        address: '10.0.1.10',
        realm: 'EU',
        state: 1,
        state_type: 1,
        attempt: 3,
        max_attempts: 3,
        output: 'CRITICAL - Connection refused',
        latency_ms: 1.2,
        execution_time_ms: 12.5,
        flapping: false,
        percent_state_change: 0,
        acknowledged: true,
        in_downtime: true,
        active_checks_enabled: true,
        passive_checks_enabled: true,
        notifications_enabled: false,
        business_impact: 4,
        effective_business_impact: 5,
        is_problem: true,
        is_impact: false,
        event_handler: 'restart_nginx',
        event_handler_enabled: true,
        active_modulations: ['night_check', 'peak_bi'],
        updated_at: '2026-12-28T11:00:00Z',
      },
      services: [],
      acknowledgements: [
        {
          id: 'ack-1',
          author: 'ops',
          comment: 'Investigating outage',
          sticky: true,
          persistent: false,
          created_at: '2026-12-28T10:50:00Z',
        },
      ],
      downtimes: [
        {
          id: 'dt-1',
          object_type: 'host',
          host_name: 'web-01',
          author: 'ops',
          comment: 'Kernel patch window',
          start_time: '2026-12-28T10:00:00Z',
          end_time: '2026-12-28T14:00:00Z',
          active: true,
          cancelled: false,
        },
      ],
      comments: [
        {
          id: 'cmt-1',
          author: 'admin',
          content: 'Ticket INC-4242 opened',
          persistent: true,
          created_at: '2026-12-28T10:55:00Z',
        },
      ],
      history: [],
      host_history: [],
      metrics: [],
    });

    const toggleSpy = vi.spyOn(api, 'toggleFeature').mockResolvedValue({ ok: true });
    const removeAckSpy = vi.spyOn(api, 'removeAck').mockResolvedValue({ ok: true });
    const cancelDtSpy = vi.spyOn(api, 'cancelDowntime').mockResolvedValue({ ok: true });
    const delCmtSpy = vi.spyOn(api, 'deleteComment').mockResolvedValue({ ok: true });

    renderWithProviders(
      <Routes>
        <Route path="/hosts/:name" element={<HostDetailPage user={operatorUser} />} />
      </Routes>,
      ['/hosts/web-01'],
    );

    await waitFor(() => {
      expect(screen.getByText('web-01')).toBeInTheDocument();
    });

    // Event handler & active modulations
    expect(screen.getByText('restart_nginx')).toBeInTheDocument();
    expect(screen.getByText('night_check')).toBeInTheDocument();
    expect(screen.getByText('peak_bi')).toBeInTheDocument();

    // Toggles
    fireEvent.click(screen.getByRole('button', { name: /Checks Enabled/i }));
    await waitFor(() => {
      expect(toggleSpy).toHaveBeenCalledWith({
        object_type: 'host',
        host_name: 'web-01',
        service_desc: undefined,
        feature: 'checks',
        enabled: false,
      });
    });

    fireEvent.click(screen.getByRole('button', { name: /Notifications Disabled/i }));
    await waitFor(() => {
      expect(toggleSpy).toHaveBeenCalledWith({
        object_type: 'host',
        host_name: 'web-01',
        service_desc: undefined,
        feature: 'notifications',
        enabled: true,
      });
    });

    // Annotations actions
    expect(screen.getByText('Investigating outage')).toBeInTheDocument();
    expect(screen.getByText('Kernel patch window')).toBeInTheDocument();
    expect(screen.getByText('Ticket INC-4242 opened')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Remove Ack/i }));
    await waitFor(() => expect(removeAckSpy).toHaveBeenCalledWith('host', 'web-01', undefined));

    fireEvent.click(screen.getByRole('button', { name: /Cancel Downtime/i }));
    await waitFor(() => expect(cancelDtSpy).toHaveBeenCalledWith('dt-1', 'web-01'));

    fireEvent.click(screen.getByRole('button', { name: /Delete Comment/i }));
    await waitFor(() => expect(delCmtSpy).toHaveBeenCalledWith('cmt-1', 'web-01'));
  });

  it('renders service event handler, modulations, toggles, and annotations on ServiceDetailPage', async () => {
    vi.spyOn(api, 'serviceDetail').mockResolvedValue({
      service: {
        host_name: 'web-01',
        description: 'HTTP',
        display_name: 'HTTP',
        realm: 'EU',
        state: 2,
        state_type: 1,
        attempt: 3,
        max_attempts: 3,
        output: 'HTTP 503 Service Unavailable',
        latency_ms: 0.8,
        execution_time_ms: 42.1,
        flapping: false,
        percent_state_change: 0,
        acknowledged: true,
        in_downtime: false,
        active_checks_enabled: true,
        passive_checks_enabled: true,
        notifications_enabled: true,
        business_impact: 3,
        effective_business_impact: 3,
        is_problem: true,
        is_impact: false,
        event_handler: 'reload_http',
        event_handler_enabled: false,
        active_modulations: ['crit_to_warn'],
        updated_at: '2026-12-28T11:00:00Z',
      },
      acknowledgements: [
        {
          id: 'ack-s1',
          author: 'admin',
          comment: 'Upstream deploy in progress',
          sticky: true,
          persistent: true,
          created_at: '2026-12-28T10:40:00Z',
        },
      ],
      downtimes: [],
      comments: [
        {
          id: 'cmt-s1',
          author: 'ops',
          content: 'Monitoring closely',
          persistent: false,
          created_at: '2026-12-28T10:45:00Z',
        },
      ],
      history: [],
      metrics: [],
    });

    const toggleSpy = vi.spyOn(api, 'toggleFeature').mockResolvedValue({ ok: true });
    const removeAckSpy = vi.spyOn(api, 'removeAck').mockResolvedValue({ ok: true });

    renderWithProviders(
      <Routes>
        <Route path="/services/:host/:service" element={<ServiceDetailPage user={adminUser} />} />
      </Routes>,
      ['/services/web-01/HTTP'],
    );

    await waitFor(() => {
      expect(screen.getByText('HTTP')).toBeInTheDocument();
    });

    expect(screen.getByText('reload_http')).toBeInTheDocument();
    expect(screen.getByText('crit_to_warn')).toBeInTheDocument();
    expect(screen.getByText('Upstream deploy in progress')).toBeInTheDocument();
    expect(screen.getByText('Monitoring closely')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Notifications Enabled/i }));
    await waitFor(() => {
      expect(toggleSpy).toHaveBeenCalledWith({
        object_type: 'service',
        host_name: 'web-01',
        service_desc: 'HTTP',
        feature: 'notifications',
        enabled: false,
      });
    });

    fireEvent.click(screen.getByRole('button', { name: /Remove Ack/i }));
    await waitFor(() => expect(removeAckSpy).toHaveBeenCalledWith('service', 'web-01', 'HTTP'));
  });

  it('hides mutating toggle and annotation buttons for viewer users on HostDetailPage', async () => {
    vi.spyOn(api, 'hostDetail').mockResolvedValue({
      host: {
        name: 'edge-02',
        alias: 'Edge Node 2',
        address: '10.0.1.12',
        realm: 'EU',
        state: 0,
        state_type: 1,
        attempt: 1,
        max_attempts: 3,
        output: 'PING OK',
        latency_ms: 0.4,
        execution_time_ms: 3.1,
        flapping: false,
        percent_state_change: 0,
        acknowledged: true,
        in_downtime: false,
        active_checks_enabled: true,
        passive_checks_enabled: true,
        notifications_enabled: true,
        business_impact: 2,
        effective_business_impact: 2,
        is_problem: false,
        is_impact: false,
        updated_at: '2026-12-28T11:00:00Z',
      },
      services: [],
      acknowledgements: [
        {
          id: 'ack-v1',
          author: 'ops',
          comment: 'Read-only ack visibility',
          sticky: true,
          persistent: false,
          created_at: '2026-12-28T10:50:00Z',
        },
      ],
      downtimes: [],
      comments: [
        {
          id: 'cmt-v1',
          author: 'ops',
          content: 'Read-only comment visibility',
          persistent: false,
          created_at: '2026-12-28T10:52:00Z',
        },
      ],
      history: [],
      host_history: [],
      metrics: [],
    });

    renderWithProviders(
      <Routes>
        <Route path="/hosts/:name" element={<HostDetailPage user={viewerUser} />} />
      </Routes>,
      ['/hosts/edge-02'],
    );

    await waitFor(() => {
      expect(screen.getByText('edge-02')).toBeInTheDocument();
    });
    expect(screen.getByText('Read-only ack visibility')).toBeInTheDocument();
    expect(screen.getByText('Read-only comment visibility')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Checks Enabled/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Remove Ack/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Delete Comment/i })).not.toBeInTheDocument();
    expect(screen.queryByTestId('long-output-panel')).not.toBeInTheDocument();
  });

  it('renders collapsible long_output <pre> panel on HostDetailPage and ServiceDetailPage when non-empty', async () => {
    vi.spyOn(api, 'hostDetail').mockResolvedValue({
      host: {
        name: 'web-01',
        alias: 'Web 01',
        address: '10.0.1.10',
        realm: 'EU',
        state: 1,
        state_type: 1,
        attempt: 3,
        max_attempts: 3,
        output: 'CRITICAL - Disk full',
        long_output: '/var/log: 99% used\n/tmp: 95% used\naction: rotate logs',
        latency_ms: 0.5,
        execution_time_ms: 4.1,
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
        updated_at: '2026-12-28T11:00:00Z',
      },
      services: [],
      acknowledgements: [],
      downtimes: [],
      comments: [],
      history: [],
      host_history: [],
      metrics: [],
    });

    const hostView = renderWithProviders(
      <Routes>
        <Route path="/hosts/:name" element={<HostDetailPage user={viewerUser} />} />
      </Routes>,
      ['/hosts/web-01'],
    );

    await waitFor(() => {
      expect(screen.getByTestId('long-output-panel')).toBeInTheDocument();
    });
    const hostToggle = screen.getByRole('button', { name: /Extended Output/i });
    expect(hostToggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByTestId('long-output-pre')).not.toBeInTheDocument();

    fireEvent.click(hostToggle);
    expect(hostToggle).toHaveAttribute('aria-expanded', 'true');
    const hostPre = screen.getByTestId('long-output-pre');
    expect(hostPre.tagName).toBe('PRE');
    expect(hostPre).toHaveTextContent('/var/log: 99% used');
    expect(hostPre).toHaveTextContent('action: rotate logs');

    fireEvent.click(hostToggle);
    expect(hostToggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByTestId('long-output-pre')).not.toBeInTheDocument();
    hostView.unmount();

    vi.spyOn(api, 'serviceDetail').mockResolvedValue({
      service: {
        host_name: 'web-01',
        description: 'HTTP',
        display_name: 'HTTP',
        realm: 'EU',
        state: 2,
        state_type: 1,
        attempt: 3,
        max_attempts: 3,
        output: 'CRITICAL - 503',
        long_output: 'Upstream timeout on backend-1\nUpstream timeout on backend-2',
        latency_ms: 0.5,
        execution_time_ms: 8.2,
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
        updated_at: '2026-12-28T11:00:00Z',
      },
      acknowledgements: [],
      downtimes: [],
      comments: [],
      history: [],
      metrics: [],
    });

    renderWithProviders(
      <Routes>
        <Route path="/services/:host/:service" element={<ServiceDetailPage user={viewerUser} />} />
      </Routes>,
      ['/services/web-01/HTTP'],
    );

    await waitFor(() => {
      expect(screen.getByTestId('long-output-panel')).toBeInTheDocument();
    });
    const svcToggle = screen.getByRole('button', { name: /Extended Output/i });
    fireEvent.click(svcToggle);
    const svcPre = screen.getByTestId('long-output-pre');
    expect(svcPre.tagName).toBe('PRE');
    expect(svcPre).toHaveTextContent('Upstream timeout on backend-1');
    expect(svcPre).toHaveTextContent('Upstream timeout on backend-2');
  });
});

describe('HistoryPage RBAC, exact-page-size pagination & audit details', () => {
  it('hides Audit Log tab for non-admins and does not treat exact page-size without next_cursor as hasNext', async () => {
    const exactPage = Array.from({ length: 100 }, (_, i) => ({
      id: i + 1,
      object_type: 'host' as const,
      host_name: `host-${i + 1}`,
      state: 'UP',
      state_type: 1,
      attempt: 1,
      output: 'OK',
      occurred_at: '2026-12-28T10:00:00Z',
    }));
    const historySpy = vi.spyOn(api, 'historyPage').mockResolvedValue({
      items: exactPage,
      next_cursor: undefined,
    });

    const { unmount } = renderWithProviders(<HistoryPage user={viewerUser} />);
    await waitFor(() => {
      expect(historySpy).toHaveBeenCalledWith('state', '', 100, { cursor: undefined, offset: 0 });
    });
    expect(screen.queryByRole('tab', { name: 'Audit Log' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Next history page' })).toBeDisabled();
    unmount();

    historySpy.mockResolvedValueOnce({ items: exactPage, next_cursor: undefined });
    historySpy.mockResolvedValueOnce({
      items: [
        {
          id: 900,
          actor: 'admin',
          action: 'config.reload',
          target: 'arbiter',
          details: { config_hash: 'sha256-xyz' },
          occurred_at: '2026-12-28T12:00:00Z',
        },
      ],
      next_cursor: undefined,
    });
    renderWithProviders(<HistoryPage user={adminUser} />);
    const auditTab = screen.getByRole('tab', { name: 'Audit Log' });
    expect(auditTab).toBeInTheDocument();
    fireEvent.click(auditTab);
    await waitFor(() => {
      expect(screen.getByText('config.reload')).toBeInTheDocument();
    });
    expect(screen.getByText('{"config_hash":"sha256-xyz"}')).toBeInTheDocument();
  });
});

describe('Layout navigation RBAC & About modal', () => {
  it('shows Discovery to all users, Users & RBAC only to admins, and opens accessible About modal', () => {
    vi.spyOn(api, 'overview').mockResolvedValue({
      hosts_by_state: {},
      services_by_state: {},
      total_hosts: 0,
      total_services: 0,
      unhandled_problems: 0,
      root_problems: 0,
      impacted_nodes: 0,
      bp_rule_services: 0,
      daemons_total: 0,
      daemons_healthy: 0,
      storage_backend: 'PostgreSQL 16',
      top_impacts: [],
    });
    const { unmount } = renderWithProviders(
      <Routes>
        <Route element={<Layout user={viewerUser} streamStatus="live" onLogout={() => undefined} />}>
          <Route index element={<div>Home</div>} />
        </Route>
      </Routes>,
    );
    expect(screen.getByRole('link', { name: 'Discovery' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Users & RBAC' })).not.toBeInTheDocument();
    unmount();

    renderWithProviders(
      <Routes>
        <Route element={<Layout user={adminUser} streamStatus="live" onLogout={() => undefined} />}>
          <Route index element={<div>Home</div>} />
        </Route>
      </Routes>,
    );
    expect(screen.getByRole('link', { name: 'Discovery' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Users & RBAC' })).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'About Fushinban' }));
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveAttribute('aria-modal', 'true');
    expect(within(dialog).getByText(/AGPL-3\.0-or-later/)).toBeInTheDocument();
    expect(within(dialog).getByRole('link', { name: /github\.com\/cepalle\/fushinban/i })).toHaveAttribute(
      'href',
      'https://github.com/cepalle/fushinban',
    );
    expect(within(dialog).getByText(/Nagios 3\/4 & Shinken 2\.x Compatibility/i)).toBeInTheDocument();
    expect(within(dialog).getByText(/NSCA v3/i)).toBeInTheDocument();
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});
