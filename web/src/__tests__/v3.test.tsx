// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, api, clearSession, getSessionUser } from '../api/client';
import type {
  AuthUser,
  ConfigObjectsResponse,
  ConfigRevision,
  ContactDowntime,
  PackManifest,
  RetentionStats,
} from '../api/types';
import { LoginPage } from '../pages/LoginPage';
import { PacksPage } from '../pages/PacksPage';
import { OperationsPage } from '../pages/OperationsPage';
import { ConfigPage } from '../pages/ConfigPage';
import { HostDetailPage } from '../pages/HostDetailPage';
import { ServiceDetailPage } from '../pages/ServiceDetailPage';
import { Layout } from '../components/Layout';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Cluster Admin',
};

const viewerUser: AuthUser = {
  id: 3,
  username: 'viewer',
  role: 'viewer',
  display_name: 'Read Only',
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

afterEach(() => {
  vi.restoreAllMocks();
  clearSession();
  window.history.replaceState(null, '', '/');
});

describe('LoginPage OIDC SSO', () => {
  it('renders SSO button when OIDC is enabled and hides it when disabled or unavailable', async () => {
    const oidcSpy = vi.spyOn(api, 'oidcConfig').mockResolvedValueOnce({
      enabled: true,
      provider_name: 'Keycloak',
      login_url: '/api/v1/auth/oidc/login',
    });

    const { unmount } = renderWithProviders(<LoginPage onLogin={vi.fn()} />, ['/login']);

    await waitFor(() => {
      const ssoLink = screen.getByRole('link', { name: /Sign in with Keycloak/i });
      expect(ssoLink).toBeInTheDocument();
      expect(ssoLink).toHaveAttribute('href', '/api/v1/auth/oidc/login');
    });
    expect(oidcSpy).toHaveBeenCalledTimes(1);
    unmount();

    // Silently ignores OIDC config failure so local login stays functional
    vi.spyOn(api, 'oidcConfig').mockRejectedValueOnce(new Error('network unavailable'));
    renderWithProviders(<LoginPage onLogin={vi.fn()} />, ['/login']);

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Sign in' })).toBeInTheDocument();
    });
    expect(screen.queryByRole('link', { name: /Sign in with/i })).not.toBeInTheDocument();
  });

  it('renders empty credential inputs by default and authenticates via HttpOnly cookie without localStorage JWT persistence', async () => {
    vi.spyOn(api, 'oidcConfig').mockResolvedValue({
      enabled: false,
      provider_name: 'SSO',
      login_url: '/api/v1/auth/oidc/login',
    });
    const loginSpy = vi.spyOn(api, 'login').mockResolvedValue({
      token: 'cookie-backed-jwt',
      expires_at: '2026-12-29T12:00:00Z',
      user: adminUser,
    });
    const onLogin = vi.fn();

    renderWithProviders(
      <Routes>
        <Route path="/login" element={<LoginPage onLogin={onLogin} />} />
        <Route path="/" element={<div>Dashboard Home</div>} />
      </Routes>,
      ['/login'],
    );

    const usernameInput = screen.getByLabelText('Username');
    const passwordInput = screen.getByLabelText('Password');
    expect(usernameInput).toHaveValue('');
    expect(passwordInput).toHaveValue('');

    fireEvent.change(usernameInput, { target: { value: 'admin' } });
    fireEvent.change(passwordInput, { target: { value: 's3cr3t-pass' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));

    await waitFor(() => {
      expect(screen.getByText('Dashboard Home')).toBeInTheDocument();
    });
    expect(loginSpy).toHaveBeenCalledWith('admin', 's3cr3t-pass');
    expect(onLogin).toHaveBeenCalledWith(adminUser);
    expect(getSessionUser()?.username).toBe('admin');
    expect(Object.keys(localStorage).filter((key) => /token|user/i.test(key))).toEqual([]);
  });

  it('displays OIDC callback errors from URL query params and redirects back to deep link after login', async () => {
    vi.spyOn(api, 'oidcConfig').mockResolvedValue({
      enabled: true,
      provider_name: 'Keycloak',
      login_url: '/api/v1/auth/oidc/login',
    });
    vi.spyOn(api, 'login').mockResolvedValue({ user: adminUser });

    renderWithProviders(
      <Routes>
        <Route path="/login" element={<LoginPage onLogin={vi.fn()} />} />
        <Route path="/hosts/:name" element={<div>Deep-linked host view</div>} />
      </Routes>,
      [
        {
          pathname: '/login',
          search: '?error=access_denied&error_description=User+cancelled',
          state: { from: '/hosts/web-01?tab=metrics' },
        },
      ],
    );

    expect(screen.getByRole('alert')).toHaveTextContent(
      'SSO sign-in failed (access_denied): User cancelled',
    );
    await waitFor(() => {
      const ssoLink = screen.getByRole('link', { name: /Sign in with Keycloak/i });
      expect(ssoLink).toHaveAttribute(
        'href',
        '/api/v1/auth/oidc/login?returnTo=%2Fhosts%2Fweb-01%3Ftab%3Dmetrics',
      );
      ssoLink.addEventListener('click', (ev) => ev.preventDefault(), { once: true });
      fireEvent.click(ssoLink);
      expect(window.sessionStorage.getItem('fushinban_oidc_return_to')).toBe(
        '/hosts/web-01?tab=metrics',
      );
    });
    fireEvent.change(screen.getByLabelText('Username'), { target: { value: 'admin' } });
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'password123' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));

    await waitFor(() => {
      expect(screen.getByText('Deep-linked host view')).toBeInTheDocument();
    });
    expect(window.sessionStorage.getItem('fushinban_oidc_return_to')).toBeNull();
  });

  it('rejects plain http external OIDC login URLs while permitting https URLs', async () => {
    vi.spyOn(api, 'oidcConfig').mockResolvedValueOnce({
      enabled: true,
      provider_name: 'InsecureSSO',
      login_url: 'http://idp.example.com/auth',
    });
    const first = renderWithProviders(<LoginPage onLogin={vi.fn()} />, ['/login']);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Sign in' })).toBeInTheDocument();
    });
    expect(screen.queryByRole('link', { name: /Sign in with InsecureSSO/i })).not.toBeInTheDocument();
    first.unmount();

    vi.spyOn(api, 'oidcConfig').mockResolvedValueOnce({
      enabled: true,
      provider_name: 'SecureSSO',
      login_url: 'https://idp.example.com/auth',
    });
    renderWithProviders(<LoginPage onLogin={vi.fn()} />, ['/login']);
    await waitFor(() => {
      expect(screen.getByRole('link', { name: /Sign in with SecureSSO/i })).toHaveAttribute(
        'href',
        'https://idp.example.com/auth',
      );
    });
  });
});

describe('PacksPage (Monitoring Packs)', () => {
  const samplePacks: PackManifest[] = [
    {
      name: 'http',
      version: '1.0.0',
      description: 'HTTP/HTTPS checks with TLS expiry and high-latency trigger.',
      category: 'web',
      tags: ['http', 'tls', 'trigger'],
      files: {
        'commands.cfg': 'define command {\n  command_name check_http_pack\n}',
        'triggers.cfg': 'define fushinban_trigger {\n  trigger_name http_slow\n}',
      },
      installed: false,
    },
    {
      name: 'postgresql',
      version: '1.0.0',
      description: 'PostgreSQL primary & replica checks.',
      category: 'database',
      tags: ['postgres', 'sql'],
      files: { 'templates.cfg': 'define host {\n  name pg-host\n}' },
      installed: true,
    },
  ];

  it('renders pack cards, previews .cfg files, and installs a pack with SHA-256 banner', async () => {
    const [httpPack, pgPack] = samplePacks;
    if (!httpPack || !pgPack) throw new Error('Expected sample packs');
    vi.spyOn(api, 'listPacks')
      .mockResolvedValueOnce(samplePacks)
      .mockResolvedValueOnce([
        { ...httpPack, installed: true },
        pgPack,
      ]);
    const installSpy = vi.spyOn(api, 'installPack').mockResolvedValue({
      ok: true,
      pack: 'http',
      path: 'packs/pack-http.cfg',
      config_hash: 'sha256-99887766',
      message: 'reloaded 11 hosts and 21 services',
    });

    renderWithProviders(<PacksPage user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByTestId('pack-card-http')).toBeInTheDocument();
    });
    expect(screen.getByTestId('pack-card-postgresql')).toBeInTheDocument();
    expect(screen.getByText('1 / 2 installed')).toBeInTheDocument();

    // Expand .cfg preview on http pack and switch files
    const httpCard = screen.getByTestId('pack-card-http');
    fireEvent.click(within(httpCard).getByRole('button', { name: /Preview \.cfg files/i }));
    expect(within(httpCard).getByText(/check_http_pack/)).toBeInTheDocument();
    fireEvent.click(within(httpCard).getByRole('button', { name: 'triggers.cfg' }));
    expect(within(httpCard).getByText(/http_slow/)).toBeInTheDocument();

    // Install pack
    fireEvent.click(within(httpCard).getByRole('button', { name: 'Install Pack' }));
    await waitFor(() => {
      expect(installSpy).toHaveBeenCalledWith('http');
      expect(screen.getByText(/SHA-256 sha256-99887766/)).toBeInTheDocument();
    });
  });

  it('hides Install Pack button for viewer users', async () => {
    vi.spyOn(api, 'listPacks').mockResolvedValue(samplePacks);
    renderWithProviders(<PacksPage user={viewerUser} />);

    await waitFor(() => {
      expect(screen.getByTestId('pack-card-http')).toBeInTheDocument();
    });
    expect(screen.queryByRole('button', { name: /Install Pack/i })).not.toBeInTheDocument();
    expect(screen.getAllByText('Admin role required').length).toBe(2);
  });
});

describe('OperationsPage (Contact Downtimes, Raw Pipe, Retention)', () => {
  const sampleDowntimes: ContactDowntime[] = [
    {
      id: 'cdt-1',
      contact_name: 'oncall-sre',
      author: 'admin',
      comment: 'Rotation handoff',
      start_time: '2026-12-28T10:00:00Z',
      end_time: '2026-12-28T14:00:00Z',
      active: true,
      cancelled: false,
      created_at: '2026-12-28T09:55:00Z',
    },
  ];

  const initialStats: RetentionStats = {
    perfdata_rows: 1240,
    hourly_rollup_rows: 48,
    history_rows: 132,
    notification_rows: 18,
    audit_rows: 64,
    output_dictionary_rows: 0,
    pruned_last_run: 5,
    rolled_up_last_run: 12,
    last_run_at: '2026-12-28T12:00:00Z',
    effective_policy: {
      perfdata_days: 7,
      hourly_rollup_days: 90,
      history_days: 90,
      notification_days: 90,
      audit_days: 365,
      comments_days: 90,
      output_dict_days: 30,
    },
  };

  it('manages contact downtimes, runs raw Nagios commands, and triggers retention rollup & prune', async () => {
    vi.spyOn(api, 'listContactDowntimes').mockResolvedValue(sampleDowntimes);
    const contactsSpy = vi.spyOn(api, 'getConfigContacts').mockResolvedValue(['oncall-sre']);
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    const cfgSpy = vi.spyOn(api, 'configObjects');
    vi.spyOn(api, 'maintenanceStats').mockResolvedValue(initialStats);
    const schedSpy = vi.spyOn(api, 'scheduleContactDowntime').mockResolvedValue({ ok: true });
    const cancelSpy = vi.spyOn(api, 'cancelContactDowntime').mockResolvedValue({ ok: true });
    const rawSpy = vi.spyOn(api, 'sendRawCommand').mockResolvedValue({ ok: true, parsed_kind: 'ADD_COMMENT' });
    const pruneSpy = vi.spyOn(api, 'runMaintenancePrune').mockResolvedValue({
      ...initialStats,
      hourly_rollup_rows: 52,
      rolled_up_last_run: 4,
      pruned_last_run: 19,
    });

    renderWithProviders(<OperationsPage user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByText('Rotation handoff')).toBeInTheDocument();
    });
    expect(contactsSpy).toHaveBeenCalledTimes(1);
    expect(cfgSpy).not.toHaveBeenCalled();

    // Schedule contact downtime
    fireEvent.change(screen.getByLabelText('Contact Name'), { target: { value: 'platform-lead' } });
    fireEvent.change(screen.getByLabelText('Comment'), { target: { value: 'PTO window' } });
    fireEvent.click(screen.getByRole('button', { name: 'Schedule Contact Downtime' }));

    await waitFor(() => {
      expect(schedSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          contact_name: 'platform-lead',
          comment: 'PTO window',
        }),
      );
    });

    // Cancel existing contact downtime
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(cancelSpy).toHaveBeenCalledWith('cdt-1');
    });

    // Execute raw Nagios external command
    fireEvent.click(screen.getByRole('button', { name: 'Execute Command' }));
    await waitFor(() => {
      expect(rawSpy).toHaveBeenCalledTimes(1);
      expect(screen.getByText('ADD_COMMENT')).toBeInTheDocument();
    });

    // Retention stats & Prune (gated behind confirmation modal)
    expect(screen.getByText('perfdata_points')).toBeInTheDocument();
    expect(screen.getByText('perfdata_hourly')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /Run Rollup & Prune Now/i }));

    const confirmDialog = screen.getByRole('dialog');
    expect(
      within(confirmDialog).getByRole('heading', { name: 'Confirm Rollup & Prune' }),
    ).toBeInTheDocument();
    expect(pruneSpy).not.toHaveBeenCalled();
    fireEvent.click(within(confirmDialog).getByRole('button', { name: /Confirm Rollup & Prune/i }));

    await waitFor(() => {
      expect(pruneSpy).toHaveBeenCalledWith({});
      expect(screen.getByText(/rolled up 4 hourly bucket\(s\), pruned 19 expired row\(s\)/i)).toBeInTheDocument();
    });
  });

  it('restricts mutating controls and admin maintenance stats for viewer users', async () => {
    vi.spyOn(api, 'listContactDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'getConfigContacts').mockResolvedValue([]);
    const statsSpy = vi.spyOn(api, 'maintenanceStats').mockResolvedValue(initialStats);

    renderWithProviders(<OperationsPage user={viewerUser} />);

    await waitFor(() => {
      expect(screen.getByText(/Admin role required to run rollup/i)).toBeInTheDocument();
    });
    expect(statsSpy).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Schedule Contact Downtime' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Execute Command' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: /Run Rollup & Prune Now/i })).not.toBeInTheDocument();
  });

  it('shows an error alert instead of empty state when contact downtimes fail to load', async () => {
    vi.spyOn(api, 'listContactDowntimes').mockRejectedValue(new Error('broker offline'));
    vi.spyOn(api, 'getConfigContacts').mockResolvedValue([]);
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'maintenanceStats').mockResolvedValue(initialStats);

    renderWithProviders(<OperationsPage user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent('broker offline');
    });
    expect(screen.queryByText('No contact downtimes scheduled.')).not.toBeInTheDocument();
  });

  it('validates TTL override inputs and blocks prune submit on zero, negative, or non-numeric values', async () => {
    vi.spyOn(api, 'listContactDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'getConfigContacts').mockResolvedValue([]);
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'maintenanceStats').mockResolvedValue(initialStats);
    const pruneSpy = vi.spyOn(api, 'runMaintenancePrune').mockResolvedValue(initialStats);

    renderWithProviders(<OperationsPage user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByText('perfdata_points')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'TTL Overrides' }));
    fireEvent.change(screen.getByLabelText('Perfdata Days'), { target: { value: '0' } });
    fireEvent.change(screen.getByLabelText('Audit Log Days'), { target: { value: '-5' } });
    fireEvent.click(screen.getByRole('button', { name: /Run Rollup & Prune Now/i }));

    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent(/positive whole numbers/i);
    });
    expect(screen.getByRole('alert')).toHaveTextContent('Perfdata Days');
    expect(screen.getByRole('alert')).toHaveTextContent('Audit Log Days');
    expect(pruneSpy).not.toHaveBeenCalled();
  });
});

describe('ConfigPage v3 (File Editor, Revisions, Notification Ways & Triggers)', () => {
  const v3Config: ConfigObjectsResponse = {
    hash: 'sha256-v3',
    source: '/etc/fushinban',
    loaded_at: '2026-12-28T12:00:00Z',
    counts: { hosts: 1, services: 1, commands: 1, contacts: 1, time_periods: 1, realms: 1 },
    hosts: [{ name: 'web-01', address: '10.0.1.11', realm: 'Europe', business_impact: 3 }],
    contacts: [{ name: 'oncall-sre', email: 'oncall@fushinban.local', notification_ways: ['pager-critical-24x7'] }],
    notification_ways: [
      {
        name: 'pager-critical-24x7',
        alias: '24x7 Critical Pager',
        host_notification_period: '24x7',
        service_notification_period: '24x7',
        host_notification_options: ['d', 'r'],
        service_notification_options: ['c', 'r'],
        host_notification_commands: ['notify-pager'],
        service_notification_commands: ['notify-pager'],
        min_business_impact: 4,
      },
    ],
    triggers: [
      {
        name: 'high-latency-annotate',
        condition: 'metric("http_ms") > 150',
        action: 'set_output',
        value: '$OUTPUT$ [SLA BREACH]',
        enabled: true,
      },
    ],
  };

  const sampleRevisions: ConfigRevision[] = [
    {
      id: 42,
      path: 'hosts.cfg',
      content: 'define host {\n  host_name web-01\n  # updated\n}',
      previous_content: 'define host {\n  host_name web-01\n}',
      author: 'admin',
      message: 'Annotate web-01',
      sha256: 'abc1234567890def',
      created_at: '2026-12-28T12:30:00Z',
    },
  ];

  it('edits files, displays structured validation errors, previews revision diffs, rolls back, and browses Notification Ways & Triggers', async () => {
    vi.spyOn(api, 'configObjects').mockResolvedValue(v3Config);
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [
        {
          path: 'hosts.cfg',
          sha256: '1122334455667788',
          size: 42,
          updated_at: '2026-12-28T12:00:00Z',
        },
      ],
    });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'hosts.cfg',
      content: 'define host {\n  host_name web-01\n}',
      sha256: '1122334455667788',
      size: 42,
      updated_at: '2026-12-28T12:00:00Z',
    });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue(sampleRevisions);
    const saveSpy = vi
      .spyOn(api, 'saveConfigFile')
      .mockRejectedValueOnce(
        new ApiError(422, 'config validation failed', [
          { object: 'host:web-01', file: 'hosts.cfg', line: 3, message: 'unknown directive bad_key' },
        ]),
      )
      .mockResolvedValueOnce({
        ok: true,
        path: 'hosts.cfg',
        sha256: 'ffeeddccbbaa9988',
        config_hash: 'cfg-hash-new',
        message: 'reloaded 11 hosts',
      });
    const rollbackSpy = vi.spyOn(api, 'rollbackConfigRevision').mockResolvedValue({
      ok: true,
      path: 'hosts.cfg',
      config_hash: 'cfg-hash-restored',
      message: 'rolled back',
    });

    renderWithProviders(<ConfigPage user={adminUser} />);

    const editorRegion = screen.getByRole('region', { name: 'Config File Editor and Revisions' });
    await waitFor(() => {
      expect(within(editorRegion).getByLabelText('Config file content')).toHaveValue(
        'define host {\n  host_name web-01\n}',
      );
    });

    // Validation error handling on save
    fireEvent.change(within(editorRegion).getByLabelText('Commit Message'), { target: { value: 'Bad change' } });
    fireEvent.click(within(editorRegion).getByRole('button', { name: 'Save & Hot Reload' }));

    await waitFor(() => {
      expect(within(editorRegion).getByText(/Arbiter rejected configuration change/i)).toBeInTheDocument();
      expect(within(editorRegion).getByText(/unknown directive bad_key/i)).toBeInTheDocument();
    });

    // Successful save & hot reload
    fireEvent.change(within(editorRegion).getByLabelText('Commit Message'), { target: { value: 'Good change' } });
    fireEvent.click(within(editorRegion).getByRole('button', { name: 'Save & Hot Reload' }));

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(2);
      expect(within(editorRegion).getByText(/Saved hosts\.cfg & reloaded Arbiter/i)).toBeInTheDocument();
    });

    // Revision diff preview + 1-click Rollback
    const revCard = within(editorRegion).getByTestId('config-revision-42');
    fireEvent.click(within(revCard).getByRole('button', { name: 'Diff' }));
    expect(within(revCard).getByText('+ # updated')).toBeInTheDocument();

    fireEvent.click(within(revCard).getByRole('button', { name: 'Rollback' }));
    const confirmDialog = screen.getByRole('dialog');
    fireEvent.click(within(confirmDialog).getByRole('button', { name: 'Confirm Rollback' }));
    await waitFor(() => {
      expect(rollbackSpy).toHaveBeenCalledWith(42);
      expect(within(editorRegion).getByText(/Rolled back hosts\.cfg to revision #42/i)).toBeInTheDocument();
    });

    // Notification Ways & Triggers tabs in Compiled Object Browser (lazy-loaded on Compiled Objects section)
    fireEvent.click(screen.getByRole('tab', { name: 'Compiled Objects' }));
    await waitFor(() => {
      expect(screen.getByRole('tab', { name: /Notification Ways/i })).toBeInTheDocument();
    });
    fireEvent.click(screen.getByRole('tab', { name: /Notification Ways/i }));
    await waitFor(() => {
      expect(screen.getByText('pager-critical-24x7')).toBeInTheDocument();
    });
    expect(screen.getByText('notify-pager')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('tab', { name: /Triggers/i }));
    expect(screen.getByText('high-latency-annotate')).toBeInTheDocument();
    expect(screen.getByText('metric("http_ms") > 150')).toBeInTheDocument();
  });

  it('shows Reload Latest Version button on HTTP 409 code="conflict"', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [{ path: 'hosts.cfg', sha256: 'sha-1', size: 10, updated_at: '2026-12-28T12:00:00Z' }],
    });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'hosts.cfg',
      content: '# v1',
      sha256: 'sha-1',
      size: 4,
      updated_at: '2026-12-28T12:00:00Z',
    });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);
    vi.spyOn(api, 'saveConfigFile').mockRejectedValueOnce(
      new ApiError(409, 'file changed remotely', undefined, {
        status: 409,
        detail: 'file changed remotely',
        code: 'conflict',
      }),
    );

    const { ConfigFileEditor } = await import('../components/ConfigFileEditor');
    renderWithProviders(<ConfigFileEditor user={adminUser} />);
    await waitFor(() => {
      expect(screen.getByLabelText('Config file content')).toHaveValue('# v1');
    });
    fireEvent.click(screen.getByRole('button', { name: 'Save & Hot Reload' }));

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Reload Latest Version' })).toBeInTheDocument();
    });
  });
});

describe('ExtInfo rendering on HostDetailPage & ServiceDetailPage', () => {
  it('renders notes, safe http/https URLs, icon_image, and coords_2d while blocking unsafe javascript URLs', async () => {
    vi.spyOn(api, 'hostDetail').mockResolvedValue({
      host: {
        name: 'web-01',
        alias: 'Frontend Web 01',
        address: '10.10.1.11',
        realm: 'Europe',
        state: 0,
        state_type: 1,
        attempt: 1,
        max_attempts: 3,
        output: 'PING OK',
        latency_ms: 0.5,
        execution_time_ms: 4.0,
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
        notes: 'Primary storefront nginx node.',
        notes_url: 'https://runbooks.example.com/web-01',
        action_url: 'javascript:alert(1)',
        icon_image: 'linux.png',
        icon_image_alt: 'Linux Server',
        coords_2d: '120,240',
        updated_at: '2026-12-28T12:00:00Z',
      },
      services: [],
      acknowledgements: [],
      downtimes: [],
      comments: [],
      history: [],
      host_history: [],
      metrics: [],
    });

    renderWithProviders(
      <Routes>
        <Route path="/hosts/:name" element={<HostDetailPage user={adminUser} />} />
      </Routes>,
      ['/hosts/web-01'],
    );

    await waitFor(() => {
      expect(screen.getByTestId('extinfo-section')).toBeInTheDocument();
    });
    expect(screen.getByText('Primary storefront nginx node.')).toBeInTheDocument();
    const notesLink = screen.getByRole('link', { name: /Notes \/ Runbook/i });
    expect(notesLink).toHaveAttribute('href', 'https://runbooks.example.com/web-01');
    // Unsafe javascript: URL must NOT be rendered as an anchor link
    expect(screen.queryByRole('link', { name: /Action URL/i })).not.toBeInTheDocument();
    expect(screen.getByText(/linux\.png \(Linux Server\)/)).toBeInTheDocument();
    expect(screen.getByText(/coords: 120,240/)).toBeInTheDocument();
  });

  it('renders ExtInfo on ServiceDetailPage including safe action_url', async () => {
    vi.spyOn(api, 'serviceDetail').mockResolvedValue({
      service: {
        host_name: 'business-services',
        description: 'E-Commerce Storefront',
        display_name: 'E-Commerce Storefront',
        realm: 'All',
        state: 0,
        state_type: 1,
        attempt: 1,
        max_attempts: 1,
        output: 'BP OK',
        latency_ms: 0.2,
        execution_time_ms: 1.0,
        flapping: false,
        percent_state_change: 0,
        acknowledged: false,
        in_downtime: false,
        active_checks_enabled: true,
        passive_checks_enabled: true,
        notifications_enabled: true,
        business_impact: 5,
        effective_business_impact: 5,
        is_problem: false,
        is_impact: false,
        notes: 'High-availability storefront.',
        action_url: 'https://grafana.example.com/d/storefront',
        updated_at: '2026-12-28T12:00:00Z',
      },
      acknowledgements: [],
      downtimes: [],
      comments: [],
      history: [],
      metrics: [],
    });

    renderWithProviders(
      <Routes>
        <Route path="/services/:host/:service" element={<ServiceDetailPage user={adminUser} />} />
      </Routes>,
      ['/services/business-services/E-Commerce%20Storefront'],
    );

    await waitFor(() => {
      expect(screen.getByTestId('extinfo-section')).toBeInTheDocument();
    });
    expect(screen.getByText('High-availability storefront.')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /Action URL/i })).toHaveAttribute(
      'href',
      'https://grafana.example.com/d/storefront',
    );
  });
});

describe('Layout v3 navigation links', () => {
  it('exposes Monitoring Packs and Operations links in sidebar', () => {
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
    renderWithProviders(
      <Routes>
        <Route element={<Layout user={adminUser} streamStatus="live" onLogout={() => undefined} />}>
          <Route index element={<div>Home</div>} />
        </Route>
      </Routes>,
    );

    expect(screen.getByRole('link', { name: 'Monitoring Packs' })).toHaveAttribute('href', '/packs');
    expect(screen.getByRole('link', { name: 'Operations' })).toHaveAttribute('href', '/operations');
    expect(screen.getByRole('link', { name: /Nagios Classic UI/i })).toHaveAttribute(
      'href',
      '/nagios/cgi-bin/tac.cgi',
    );
  });
});

describe('LegacyConfigImporter on ConfigPage', () => {
  it('analyzes legacy Shinken 2.x config, renders conversion report, and imports into Arbiter', async () => {
    const cfgSpy = vi.spyOn(api, 'configObjects');
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({ files: [] });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);

    const migrateSpy = vi
      .spyOn(api, 'migrateConfig')
      .mockResolvedValueOnce({
        ok: true,
        applied: false,
        report: {
          source_format: 'shinken-2.x',
          interval_length: 60,
          files_read: 1,
          blocks_read: 6,
          conversions: [
            {
              severity: 'converted',
              category: 'plugin',
              object: 'command:legacy_check_ping',
              before: '/usr/lib/nagios/plugins/check_ping -H $HOSTADDRESS$ -p 3',
              after: 'builtin://check_icmp -H $HOSTADDRESS$ -n 3',
              message: 'Converted legacy check_ping to pure-Go builtin://check_icmp.',
            },
          ],
          warnings: [],
          files: [{ path: 'shinken.cfg', content: 'cfg_file=hosts.cfg\n' }],
          combined_cfg: 'define command {\n    command_name legacy_check_ping\n    command_line builtin://check_icmp -H $HOSTADDRESS$ -n 3\n}\n',
          validation: { valid: true, hash: 'deadbeef01' },
          object_counts: { hosts: 1, services: 2 },
        },
      })
      .mockResolvedValueOnce({
        ok: true,
        applied: true,
        path: 'packs/imported-legacy.cfg',
        config_hash: 'cafebabe99',
        report: {
          source_format: 'shinken-2.x',
          interval_length: 60,
          files_read: 1,
          blocks_read: 6,
          conversions: [],
          warnings: [],
          files: [],
          combined_cfg: 'define host {\n    host_name legacy-app-01\n}\n',
          validation: { valid: true, hash: 'deadbeef01' },
          object_counts: { hosts: 1, services: 2 },
        },
      });

    renderWithProviders(<ConfigPage user={adminUser} />);
    fireEvent.click(screen.getByRole('tab', { name: 'Legacy Importer' }));
    expect(cfgSpy).not.toHaveBeenCalled();

    const importer = screen.getByRole('region', { name: 'Legacy Config Importer and Auto-Converter' });
    fireEvent.click(within(importer).getByRole('button', { name: 'Analyze & Convert' }));

    await waitFor(() => {
      expect(migrateSpy).toHaveBeenCalledWith(expect.objectContaining({ apply: false, convert_plugins: true }));
      expect(within(importer).getByText(/Source: shinken-2\.x/i)).toBeInTheDocument();
      expect(within(importer).getByTestId('migrated-cfg-output')).toHaveTextContent('builtin://check_icmp');
    });

    fireEvent.click(within(importer).getByRole('button', { name: 'Import into Live Arbiter' }));

    await waitFor(() => {
      expect(migrateSpy).toHaveBeenCalledWith(
        expect.objectContaining({ apply: true, target_path: 'packs/imported-legacy.cfg' }),
      );
      expect(within(importer).getByText(/Imported converted configuration into packs\/imported-legacy\.cfg/i)).toBeInTheDocument();
    });
  });
});
