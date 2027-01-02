// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import type {
  AuthUser,
  ContactDowntime,
  DiscoveryRun,
  PackManifest,
  RetentionStats,
} from '../api/types';
import { HistoryPage } from '../pages/HistoryPage';
import { WeatherPage } from '../pages/WeatherPage';
import { LivestatusPage } from '../pages/LivestatusPage';
import { PacksPage } from '../pages/PacksPage';
import { DiscoveryPage } from '../pages/DiscoveryPage';
import { OperationsPage } from '../pages/OperationsPage';
import { UsersPage } from '../pages/UsersPage';
import { LQL_HISTORY_STORAGE_KEY } from '../utils/livestatusWorkbench';
import { WEATHER_DENSITY_STORAGE_KEY } from '../utils/weatherView';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Cluster Admin',
  created_at: '2026-12-01T08:00:00Z',
};

function renderAt(ui: React.ReactElement, initialEntry = '/') {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

describe('Cycle 4 Track C — HistoryPage Forensics Workbench', () => {
  it('wires time presets, state/state_type filters, notification status/command columns, and expandable state/audit rows', async () => {
    const historySpy = vi.spyOn(api, 'historyPage').mockImplementation((tab) => {
      if (tab === 'notification') {
        return Promise.resolve({
          items: [
            {
              id: 10,
              object_type: 'service',
              host_name: 'web-01',
              service_desc: 'HTTP',
              notification_type: 'PROBLEM',
              state: 'CRITICAL',
              contact_name: 'oncall-sre',
              command_name: 'notify-by-pager',
              output: 'SMTP timeout',
              success: false,
              occurred_at: '2027-01-01T10:00:00Z',
            },
            {
              id: 11,
              object_type: 'host',
              host_name: 'db-01',
              notification_type: 'RECOVERY',
              state: 'UP',
              contact_name: 'oncall-sre',
              command_name: 'notify-by-email',
              output: '250 OK',
              success: true,
              occurred_at: '2027-01-01T10:05:00Z',
            },
          ],
        });
      }
      if (tab === 'audit') {
        return Promise.resolve({
          items: [
            {
              id: 20,
              actor: 'alice',
              action: 'INSTALL_PACK',
              target: 'http',
              details: { pack: 'http', sha256: 'deadbeef' },
              occurred_at: '2027-01-01T11:00:00Z',
            },
            {
              id: 21,
              actor: 'bob',
              action: 'RELOAD_CONFIG',
              target: 'arbiter',
              details: { hosts: 12 },
              occurred_at: '2027-01-01T11:05:00Z',
            },
          ],
        });
      }
      return Promise.resolve({
        items: [
          {
            id: 1,
            object_type: 'service',
            host_name: 'web-01',
            service_desc: 'HTTP',
            state: 'CRITICAL',
            state_type: 1,
            attempt: 3,
            output: 'HTTP 503 upstream timeout after 10s',
            occurred_at: '2027-01-01T09:00:00Z',
          },
        ],
      });
    });

    renderAt(<HistoryPage user={adminUser} />, '/history');

    // Expandable output on State Alerts with title attribute — rendered ONCE when expanded (L6)
    const outputBtn = await screen.findByRole('button', { name: /HTTP 503 upstream timeout/i });
    expect(outputBtn).toHaveAttribute('title', 'HTTP 503 upstream timeout after 10s');
    expect(outputBtn).toHaveAttribute('aria-expanded', 'false');
    fireEvent.click(outputBtn);
    expect(outputBtn).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByText('Attempt 3')).toBeInTheDocument();
    expect(screen.getAllByText('HTTP 503 upstream timeout after 10s')).toHaveLength(1);

    // Time range preset + state + HARD filter passed to api.historyPage
    fireEvent.click(screen.getByRole('button', { name: '24h' }));
    fireEvent.change(screen.getByLabelText('Filter history by state'), {
      target: { value: 'CRITICAL' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'HARD' }));

    await waitFor(() => {
      expect(historySpy).toHaveBeenLastCalledWith(
        'state',
        '',
        100,
        expect.objectContaining({ from: '24h', state: 'CRITICAL', state_type: 'HARD' }),
      );
    });

    // Notifications tab renders Delivered/Failed badges, StateBadge, and command_name
    fireEvent.click(screen.getByRole('tab', { name: 'Notifications' }));
    expect(await screen.findByText('Failed')).toBeInTheDocument();
    expect(screen.getByText('Delivered')).toBeInTheDocument();
    expect(screen.getByText('notify-by-pager')).toBeInTheDocument();
    expect(screen.getByText('notify-by-email')).toBeInTheDocument();

    // Audit Log quick filters + page-scope clarity + expandable JSON details (M18)
    fireEvent.click(screen.getByRole('tab', { name: 'Audit Log' }));
    expect(await screen.findByText('INSTALL_PACK')).toBeInTheDocument();
    expect(screen.getByText('RELOAD_CONFIG')).toBeInTheDocument();
    expect(screen.getByText('Filters current page only')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('Filter audit log by actor'), {
      target: { value: 'alice' },
    });
    expect(screen.getByText('INSTALL_PACK')).toBeInTheDocument();
    expect(screen.queryByText('RELOAD_CONFIG')).not.toBeInTheDocument();
    expect(screen.getByText('Page 1 · 1 of 2 rows')).toBeInTheDocument();

    const detailsBtn = screen.getByRole('button', { name: /"pack":"http"/i });
    fireEvent.click(detailsBtn);
    expect(detailsBtn).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByText('deadbeef')).toBeInTheDocument();

    // Non-matching client-side filter shows clear page-scoped empty state with Clear filters button
    fireEvent.change(screen.getByLabelText('Filter audit log by actor'), {
      target: { value: 'nobody' },
    });
    const emptyState = screen.getByTestId('audit-page-empty-state');
    expect(within(emptyState).getByText('No matching entries on this page.')).toBeInTheDocument();
    expect(screen.queryByText('No entries recorded yet.')).not.toBeInTheDocument();
    fireEvent.click(within(emptyState).getByRole('button', { name: 'Clear filters' }));
    expect(screen.getByText('INSTALL_PACK')).toBeInTheDocument();
    expect(screen.getByText('RELOAD_CONFIG')).toBeInTheDocument();
  });
});

describe('Cycle 4 Track C — WeatherPage NOC Service Weather', () => {
  it('filters via summary strip, search, problems-only, formats BI tiers, persists density, and offers corner InspectLink', async () => {
    vi.spyOn(enterpriseApi, 'weather').mockResolvedValue({
      group_by: 'business_impact',
      generated_at: '2027-01-01T00:00:00Z',
      tiles: [
        {
          key: '5',
          group_by: 'business_impact',
          weather: 'storm',
          worst_state: 'CRITICAL',
          health_pct: 50,
          hosts_total: 4,
          hosts_up: 2,
          hosts_down: 2,
          services_total: 8,
          services_ok: 4,
          services_warning: 0,
          services_critical: 4,
          services_unknown: 0,
          root_problems: 2,
          acknowledged: 0,
          in_downtime: 0,
          max_business_impact: 5,
        },
        {
          key: '2',
          group_by: 'business_impact',
          weather: 'sun',
          worst_state: 'OK',
          health_pct: 100,
          hosts_total: 6,
          hosts_up: 6,
          hosts_down: 0,
          services_total: 12,
          services_ok: 12,
          services_warning: 0,
          services_critical: 0,
          services_unknown: 0,
          root_problems: 0,
          acknowledged: 0,
          in_downtime: 0,
          max_business_impact: 2,
        },
      ],
    });

    renderAt(<WeatherPage />, '/weather?group_by=business_impact');

    // Formatted BI labels + corner InspectLink button
    expect(await screen.findByText('BI 5 — Critical')).toBeInTheDocument();
    expect(screen.getByText('BI 2 — Low')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Details of BI 5 — Critical' })).toBeInTheDocument();

    // Problems only hides Clear tile
    fireEvent.click(screen.getByRole('button', { name: 'Problems only' }));
    expect(screen.getByText('BI 5 — Critical')).toBeInTheDocument();
    expect(screen.queryByText('BI 2 — Low')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Problems only' }));
    expect(screen.getByText('BI 2 — Low')).toBeInTheDocument();

    // Clickable weather summary strip filters by Clear
    const summaryGroup = screen.getByRole('group', { name: 'Filter weather tiles by condition' });
    fireEvent.click(within(summaryGroup).getByRole('button', { name: /Clear/i }));
    expect(screen.queryByText('BI 5 — Critical')).not.toBeInTheDocument();
    expect(screen.getByText('BI 2 — Low')).toBeInTheDocument();

    // Compact density persists in localStorage
    fireEvent.click(screen.getByRole('button', { name: 'Compact' }));
    expect(localStorage.getItem(WEATHER_DENSITY_STORAGE_KEY)).toBe('compact');
  });
});

describe('Cycle 4 Track C — LivestatusPage LQL Power Workbench', () => {
  it('supports Ctrl+Enter, schema assist insertion, localStorage history, filter/sort, exports, and InspectLinks', async () => {
    const lqlSpy = vi.spyOn(api, 'livestatus').mockResolvedValue({
      columns: ['host_name', 'description', 'state'],
      rows: [
        ['web-02', 'TLS Cert', 1],
        ['web-01', 'HTTP', 2],
      ],
      count: 2,
      duration_ms: 2.34,
    });

    renderAt(<LivestatusPage />, '/livestatus');

    // Open Schema Assist and insert table + column + snippet
    fireEvent.click(screen.getByRole('button', { name: /LQL Schema Assist/i }));
    const assist = screen.getByTestId('lql-schema-assist');
    fireEvent.click(within(assist).getByRole('button', { name: 'GET services' }));
    fireEvent.click(within(assist).getByRole('button', { name: '+description' }));
    fireEvent.click(within(assist).getByRole('button', { name: 'Filter: state = 2' }));

    const textarea = screen.getByLabelText('Livestatus Query');
    if (!(textarea instanceof HTMLTextAreaElement)) {
      throw new Error('Expected HTMLTextAreaElement for Livestatus Query');
    }
    expect(textarea.value).toContain('GET services');
    expect(textarea.value).toContain('description');
    expect(textarea.value).toContain('Filter: state = 2');

    // Ctrl+Enter executes query and records history
    fireEvent.keyDown(textarea, { key: 'Enter', ctrlKey: true });
    await waitFor(() => expect(lqlSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole('link', { name: 'web-01' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'HTTP' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Export CSV' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Export JSON' })).toBeEnabled();
    expect(localStorage.getItem(LQL_HISTORY_STORAGE_KEY)).toContain('GET services');

    // Click column header sorts rows
    fireEvent.click(screen.getByRole('button', { name: 'state' }));
    expect(screen.getByRole('columnheader', { name: 'state' })).toHaveAttribute('aria-sort', 'ascending');

    // Instant client-side result filter
    fireEvent.change(screen.getByLabelText('Filter query results'), { target: { value: 'TLS' } });
    expect(screen.getByText('TLS Cert')).toBeInTheDocument();
    expect(screen.queryByText('HTTP')).not.toBeInTheDocument();
  });
});

describe('Cycle 4 Track D — PacksPage Breakdown, Status Filter & Reinstall Diff Modal', () => {
  const packs: PackManifest[] = [
    {
      name: 'http',
      version: '1.0.0',
      description: 'HTTP checks',
      category: 'web',
      installed: false,
      files: {
        'commands.cfg': 'define command {\n  command_name check_http_pack\n}',
        'templates.cfg': 'define host {\n  name http-host\n  register 0\n}',
      },
    },
    {
      name: 'postgresql',
      version: '1.0.0',
      description: 'PostgreSQL checks',
      category: 'database',
      installed: true,
      files: {
        'commands.cfg': 'define command {\n  command_name check_pg_new\n}',
      },
    },
  ];

  it('shows object breakdown badges, filters by install status, diffs before reinstall, and adds deep links on install banner', async () => {
    vi.spyOn(api, 'listPacks').mockResolvedValue(packs);
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'packs/pack-postgresql.cfg',
      content: 'define command {\n  command_name check_pg_old\n}',
      sha256: 'abc',
      size: 40,
      updated_at: '2027-01-01T00:00:00Z',
    });
    const installSpy = vi.spyOn(api, 'installPack').mockResolvedValue({
      ok: true,
      pack: 'postgresql',
      path: 'packs/pack-postgresql.cfg',
      config_hash: 'hash-1',
    });

    renderAt(<PacksPage user={adminUser} />, '/packs');
    await screen.findByTestId('pack-card-http');

    // Content breakdown badges
    expect(screen.getByTestId('pack-summary-http')).toHaveTextContent('1 command');
    expect(screen.getByTestId('pack-summary-http')).toHaveTextContent('1 template');

    // Status SegmentedControl filter
    const statusGroup = screen.getByRole('group', { name: 'Filter packs by install status' });
    fireEvent.click(within(statusGroup).getByRole('button', { name: 'Installed' }));
    expect(screen.queryByTestId('pack-card-http')).not.toBeInTheDocument();
    expect(screen.getByTestId('pack-card-postgresql')).toBeInTheDocument();

    // Reinstall opens confirmation ModalDialog with UnifiedDiffBlock before calling installPack
    fireEvent.click(screen.getByRole('button', { name: 'Reinstall Pack' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText('Reinstall Monitoring Pack')).toBeInTheDocument();
    expect(installSpy).not.toHaveBeenCalled();

    await waitFor(() => {
      expect(within(dialog).getByTestId('unified-diff-packs/pack-postgresql.cfg')).toBeInTheDocument();
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm Reinstall' }));

    await waitFor(() => {
      expect(installSpy).toHaveBeenCalledWith('postgresql');
      expect(screen.getByRole('link', { name: 'Open in Config Editor' })).toHaveAttribute(
        'href',
        '/config?section=editor',
      );
      expect(screen.getByRole('link', { name: 'Go to Discovery' })).toHaveAttribute(
        'href',
        '/discovery',
      );
    });
  });
});

describe('Cycle 4 Track D — DiscoveryPage Tabs, Port Presets, Host Selection & Draft Staging', () => {
  const twoHostRun: DiscoveryRun = {
    id: 'run-multi',
    targets: '10.0.0.0/24',
    ports: [80, 5432],
    triggered_by: 'admin',
    started_at: '2027-01-01T00:00:00Z',
    completed_at: '2027-01-01T00:00:02Z',
    hosts_found: 2,
    results: [
      { address: '10.0.0.10', hostname: 'web-10', open_ports: [80] },
      { address: '10.0.0.20', hostname: 'db-20', open_ports: [5432] },
    ],
    generated_cfg: [
      'define host {\n  host_name web-10\n  address 10.0.0.10\n}',
      'define host {\n  host_name db-20\n  address 10.0.0.20\n}',
    ].join('\n\n'),
  };

  it('switches URL-synced tabs, applies port profile presets, filters generated cfg by checkboxes, previews diff, and stages drafts', async () => {
    vi.spyOn(api, 'listDiscoveryRuns').mockResolvedValue([twoHostRun]);
    vi.spyOn(enterpriseApi, 'listDiscoveryRules').mockResolvedValue([]);
    vi.spyOn(enterpriseApi, 'listSources').mockResolvedValue([
      {
        source: {
          name: 'src-a',
          source_type: 'vmware',
          address: 'https://a.local',
          interval: 300_000_000_000,
          enabled: true,
        },
      },
      {
        source: {
          name: 'src-b',
          source_type: 'aws',
          address: 'us-east-1',
          interval: 600_000_000_000,
          enabled: false,
        },
      },
    ]);
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'discovery-run-multi.cfg',
      content: 'define host {\n  host_name old-host\n}',
      sha256: 'oldsha',
      size: 32,
      updated_at: '2027-01-01T00:00:00Z',
    });
    const draftSpy = vi.spyOn(enterpriseApi, 'createConfigDraft').mockResolvedValue({
      id: 'draft-disc-1',
      title: 'Discovery scan',
      author: 'admin',
      status: 'draft',
      changes: [],
      created_at: '2027-01-01T00:00:00Z',
      updated_at: '2027-01-01T00:00:00Z',
    });

    renderAt(<DiscoveryPage user={adminUser} />, '/discovery');
    await screen.findByText('web-10');

    // TCP port profile preset populates ports input
    fireEvent.click(screen.getByRole('button', { name: /Databases/i }));
    expect(screen.getByLabelText(/TCP Ports/i)).toHaveValue('3306,5432,6379,27017');

    // Deselect db-20 filters generated .cfg preview
    fireEvent.click(screen.getByLabelText('Include host db-20 in generated config'));
    expect(screen.getByText('Filtered to 1 of 2 hosts')).toBeInTheDocument();

    // Preview Diff shows UnifiedDiffBlock
    fireEvent.click(screen.getByRole('button', { name: 'Preview Diff' }));
    await waitFor(() => {
      expect(screen.getByTestId('unified-diff-discovery-run-multi.cfg')).toBeInTheDocument();
    });

    // Stage to Change Draft passes filtered cfg (only web-10)
    fireEvent.click(screen.getByRole('button', { name: 'Stage to Change Draft' }));
    await waitFor(() => {
      expect(draftSpy).toHaveBeenCalledTimes(1);
    });
    const stagedContent = draftSpy.mock.calls[0]?.[0].changes[0]?.content ?? '';
    expect(stagedContent).toContain('web-10');
    expect(stagedContent).not.toContain('db-20');
    expect(await screen.findByRole('link', { name: 'Open Change Drafts' })).toBeInTheDocument();

    // Switch to Scheduled Sources tab: shows interval, Enabled/Disabled, and per-source running indicator
    const runAControl: { finish?: () => void } = {};
    vi.spyOn(enterpriseApi, 'runSource').mockImplementation(
      () =>
        new Promise((resolve) => {
          runAControl.finish = () =>
            resolve({
              run: {
                id: 'r1',
                source_name: 'src-a',
                source_type: 'vmware',
                status: 'ok',
                assets_seen: 1,
                added_count: 0,
                changed_count: 0,
                missing_count: 0,
                started_at: '2027-01-01T00:00:00Z',
                completed_at: '2027-01-01T00:00:01Z',
              },
              added_assets: [],
              changed_assets: [],
              missing_assets: [],
            });
        }),
    );

    fireEvent.click(screen.getByRole('tab', { name: /Scheduled Sources/i }));
    expect(await screen.findByText('src-a')).toBeInTheDocument();
    expect(screen.getByText('Enabled')).toBeInTheDocument();
    expect(screen.getByText('Disabled')).toBeInTheDocument();
    expect(screen.getByText('5m')).toBeInTheDocument();

    const runButtons = screen.getAllByRole('button', { name: 'Run Now' });
    const firstRunBtn = runButtons[0];
    if (!firstRunBtn) throw new Error('Expected Run Now button');
    fireEvent.click(firstRunBtn);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /Running…/i })).toBeDisabled();
    });
    // Unrelated second source stays enabled!
    expect(screen.getByRole('button', { name: 'Run Now' })).toBeEnabled();
    await act(async () => {
      runAControl.finish?.();
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(screen.getAllByRole('button', { name: 'Run Now' })).toHaveLength(2);
    });
  });

  it('clears Sandbox Valid whenever host selection changes and filters duplicate hostnames strictly by config_host_name', async () => {
    const dupRun: DiscoveryRun = {
      id: 'run-dup',
      targets: '10.0.0.0/30',
      ports: [80, 443],
      triggered_by: 'admin',
      started_at: '2027-01-01T00:00:00Z',
      completed_at: '2027-01-01T00:00:02Z',
      hosts_found: 2,
      results: [
        { address: '10.0.0.1', hostname: 'web', config_host_name: 'web', open_ports: [80] },
        {
          address: '10.0.0.2',
          hostname: 'web',
          config_host_name: 'web-10-0-0-2',
          open_ports: [443],
        },
      ],
      generated_cfg: [
        'define host {\n  host_name web\n  address 10.0.0.1\n}',
        'define service {\n  host_name web\n  service_description HTTP\n}',
        'define host {\n  host_name web-10-0-0-2\n  address 10.0.0.2\n}',
        'define service {\n  host_name web-10-0-0-2\n  service_description HTTPS\n}',
      ].join('\n\n'),
    };
    vi.spyOn(api, 'listDiscoveryRuns').mockResolvedValue([dupRun]);
    vi.spyOn(enterpriseApi, 'listDiscoveryRules').mockResolvedValue([]);
    vi.spyOn(enterpriseApi, 'listSources').mockResolvedValue([]);
    const valSpy = vi.spyOn(api, 'validateConfig').mockResolvedValue({
      valid: true,
      hash: 'sandbox-ok',
    });

    renderAt(<DiscoveryPage user={adminUser} />, '/discovery');
    await screen.findByText('(web-10-0-0-2)');

    // Validate full run -> shows Sandbox Valid
    fireEvent.click(screen.getByRole('button', { name: 'Validate in Sandbox' }));
    expect(await screen.findByText(/Sandbox Valid/i)).toBeInTheDocument();

    // Uncheck first `web` host -> clears Sandbox Valid and keeps ONLY web-10-0-0-2 + HTTPS
    fireEvent.click(screen.getByLabelText('Include host web in generated config'));
    expect(screen.queryByText(/Sandbox Valid/i)).not.toBeInTheDocument();

    // Re-validate filtered config -> passes only web-10-0-0-2 + HTTPS, then Select All clears it again
    fireEvent.click(screen.getByRole('button', { name: 'Validate in Sandbox' }));
    expect(await screen.findByText(/Sandbox Valid/i)).toBeInTheDocument();
    const filteredCfg = valSpy.mock.calls[1]?.[0] ?? '';
    expect(filteredCfg).toContain('host_name web-10-0-0-2');
    expect(filteredCfg).toContain('service_description HTTPS');
    expect(filteredCfg).not.toContain('service_description HTTP\n');
    expect(filteredCfg).not.toContain('address 10.0.0.1');

    fireEvent.click(screen.getByLabelText('Select all discovered hosts'));
    expect(screen.queryByText(/Sandbox Valid/i)).not.toBeInTheDocument();
  });
});

describe('Cycle 4 Track D — OperationsPage & UsersPage Upgrades', () => {
  it('renders output_dictionary + storage bar, searchable command catalog + Ctrl+Enter + history click, and Active only contact downtimes', async () => {
    const downtimes: ContactDowntime[] = [
      {
        id: 'dt-active',
        contact_name: 'oncall-sre',
        author: 'admin',
        comment: 'Active shift silence',
        start_time: '2027-01-01T10:00:00Z',
        end_time: '2027-01-01T14:00:00Z',
        active: true,
        cancelled: false,
        created_at: '2027-01-01T09:55:00Z',
      },
      {
        id: 'dt-cancelled',
        contact_name: 'team-db',
        author: 'admin',
        comment: 'Cancelled window',
        start_time: '2027-01-01T08:00:00Z',
        end_time: '2027-01-01T09:00:00Z',
        active: false,
        cancelled: true,
        created_at: '2027-01-01T07:55:00Z',
      },
    ];
    const stats: RetentionStats = {
      perfdata_rows: 1000,
      hourly_rollup_rows: 200,
      history_rows: 300,
      notification_rows: 50,
      audit_rows: 150,
      output_dictionary_rows: 300,
      pruned_last_run: 0,
      rolled_up_last_run: 0,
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

    vi.spyOn(api, 'listContactDowntimes').mockResolvedValue(downtimes);
    vi.spyOn(api, 'getConfigContacts').mockResolvedValue(['oncall-sre', 'team-db']);
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'maintenanceStats').mockResolvedValue(stats);
    const rawSpy = vi.spyOn(api, 'sendRawCommand').mockResolvedValue({
      ok: true,
      parsed_kind: 'DISABLE_NOTIFICATIONS',
    });

    renderAt(<OperationsPage user={adminUser} />, '/operations');

    // output_dictionary card & storage distribution bar
    expect(await screen.findByText('output_dictionary')).toBeInTheDocument();
    expect(screen.getByTestId('storage-distribution-bar')).toHaveTextContent('Output Dictionary');

    // Active only toggle filters cancelled contact downtime
    expect(screen.getByText('Cancelled window')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Active only' }));
    expect(screen.queryByText('Cancelled window')).not.toBeInTheDocument();
    expect(screen.getByText('Active shift silence')).toBeInTheDocument();

    // Command catalog search populates textarea, Ctrl+Enter executes, and history item re-populates
    fireEvent.click(screen.getByRole('button', { name: /Command Catalog/i }));
    fireEvent.change(screen.getByLabelText('Search external commands'), {
      target: { value: 'DISABLE_HOST_NOTIFICATIONS' },
    });
    fireEvent.click(screen.getByRole('button', { name: /DISABLE_HOST_NOTIFICATIONS/i }));
    const rawInput = screen.getByLabelText('External Command Line');
    if (!(rawInput instanceof HTMLTextAreaElement)) {
      throw new Error('Expected HTMLTextAreaElement for External Command Line');
    }
    expect(rawInput.value).toContain('DISABLE_HOST_NOTIFICATIONS');

    fireEvent.keyDown(rawInput, { key: 'Enter', ctrlKey: true });
    await waitFor(() => expect(rawSpy).toHaveBeenCalledTimes(1));

    // Edit input then click Recent Pipe Commands row to restore
    fireEvent.change(rawInput, { target: { value: 'temporary' } });
    fireEvent.click(screen.getByTitle('Click to load into command editor'));
    expect(rawInput.value).toContain('DISABLE_HOST_NOTIFICATIONS');
  });

  it('disables Run Rollup & Prune Now until effective_policy loads and warns against server effective_policy defaults', async () => {
    vi.spyOn(api, 'listContactDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'getConfigContacts').mockResolvedValue([]);
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 1 });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 1 });

    let resolveStats: ((stats: RetentionStats) => void) | undefined;
    vi.spyOn(api, 'maintenanceStats').mockImplementation(
      () =>
        new Promise<RetentionStats>((resolve) => {
          resolveStats = resolve;
        }),
    );

    renderAt(<OperationsPage user={adminUser} />, '/operations');

    const pruneBtn = screen.getByRole('button', { name: 'Run Rollup & Prune Now' });
    expect(pruneBtn).toBeDisabled();

    await act(async () => {
      resolveStats?.({
        perfdata_rows: 100,
        hourly_rollup_rows: 50,
        history_rows: 200,
        notification_rows: 25,
        audit_rows: 75,
        output_dictionary_rows: 10,
        pruned_last_run: 0,
        rolled_up_last_run: 0,
        effective_policy: {
          perfdata_days: 14,
          hourly_rollup_days: 150,
          history_days: 400,
          notification_days: 120,
          audit_days: 730,
          comments_days: 90,
          output_dict_days: 30,
        },
      });
      await Promise.resolve();
    });

    await waitFor(() => expect(pruneBtn).toBeEnabled());

    // Placeholders reflect server effective_policy
    fireEvent.click(screen.getByRole('button', { name: 'TTL Overrides' }));
    const historyInput = screen.getByLabelText('State History Days');
    expect(historyInput).toHaveAttribute('placeholder', 'default (400d)');

    // Entering 180 against server history_days=400 MUST trigger aggressive-override warning
    fireEvent.change(historyInput, { target: { value: '180' } });
    fireEvent.click(pruneBtn);

    const dialog = screen.getByRole('dialog');
    expect(
      within(dialog).getByText(/shorter than the server default/i),
    ).toBeInTheDocument();
    expect(within(dialog).getByText('180d')).toBeInTheDocument();
    expect(within(dialog).getByText('400d')).toBeInTheDocument();
    expect(within(dialog).getByText('730d')).toBeInTheDocument();
  });

  it('hydrates RawCommandPipeSection presets and initial unedited textarea with live sample host/service (and falls back when empty)', async () => {
    vi.spyOn(api, 'listContactDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'getConfigContacts').mockResolvedValue([]);
    vi.spyOn(api, 'maintenanceStats').mockResolvedValue({
      perfdata_rows: 0,
      hourly_rollup_rows: 0,
      history_rows: 0,
      notification_rows: 0,
      audit_rows: 0,
      output_dictionary_rows: 0,
      pruned_last_run: 0,
      rolled_up_last_run: 0,
    });
    const sampleHostItem = {
      name: 'payment-gw-01',
      alias: 'Payment Gateway',
      address: '10.0.1.10',
      realm: 'All',
      state: 0 as const,
      state_type: 1 as const,
      attempt: 1,
      max_attempts: 3,
      output: 'OK',
      latency_ms: 1.2,
      execution_time_ms: 4.5,
      flapping: false,
      percent_state_change: 0,
      acknowledged: false,
      in_downtime: false,
      active_checks_enabled: true,
      passive_checks_enabled: true,
      notifications_enabled: true,
      business_impact: 5 as const,
      effective_business_impact: 5 as const,
      is_problem: false,
      is_impact: false,
      updated_at: '2027-01-01T00:00:00Z',
    };
    const sampleServiceItem = {
      host_name: 'db-primary-01',
      description: 'PostgreSQL',
      display_name: 'PostgreSQL',
      realm: 'All',
      state: 0 as const,
      state_type: 1 as const,
      attempt: 1,
      max_attempts: 3,
      output: 'OK',
      latency_ms: 1.5,
      execution_time_ms: 5.0,
      flapping: false,
      percent_state_change: 0,
      acknowledged: false,
      in_downtime: false,
      active_checks_enabled: true,
      passive_checks_enabled: true,
      notifications_enabled: true,
      business_impact: 4 as const,
      effective_business_impact: 4 as const,
      is_problem: false,
      is_impact: false,
      updated_at: '2027-01-01T00:00:00Z',
    };
    const hostsSpy = vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [sampleHostItem],
      total: 1,
      limit: 1,
    });
    const servicesSpy = vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [sampleServiceItem],
      total: 1,
      limit: 1,
    });

    const { unmount } = renderAt(<OperationsPage user={adminUser} />, '/operations');

    const rawInput = screen.getByLabelText('External Command Line');
    if (!(rawInput instanceof HTMLTextAreaElement)) {
      throw new Error('Expected HTMLTextAreaElement for External Command Line');
    }

    // Initial unedited textarea updates once sample host loads
    await waitFor(() => {
      expect(rawInput.value).toContain('ADD_HOST_COMMENT;payment-gw-01;');
    });
    expect(hostsSpy).toHaveBeenCalledWith({ limit: 1 });
    expect(servicesSpy).toHaveBeenCalledWith({ limit: 1 });

    // Presets insert live host/service from the cluster
    fireEvent.click(screen.getByRole('button', { name: 'Force Host Check' }));
    expect(rawInput.value).toContain('SCHEDULE_FORCED_HOST_CHECK;payment-gw-01;');

    fireEvent.click(screen.getByRole('button', { name: 'Passive Service Result' }));
    expect(rawInput.value).toContain('PROCESS_SERVICE_CHECK_RESULT;db-primary-01;PostgreSQL;');

    fireEvent.click(screen.getByRole('button', { name: 'Acknowledge Host' }));
    expect(rawInput.value).toContain('ACKNOWLEDGE_HOST_PROBLEM;payment-gw-01;');

    fireEvent.click(screen.getByRole('button', { name: 'Add Host Comment' }));
    expect(rawInput.value).toContain('ADD_HOST_COMMENT;payment-gw-01;');
    unmount();

    // User edits before sample host resolves are preserved (never clobbered)
    let resolveDelayedHost:
      | ((page: { items: typeof sampleHostItem[]; total: number; limit: number }) => void)
      | undefined;
    hostsSpy.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveDelayedHost = resolve;
        }),
    );
    servicesSpy.mockResolvedValueOnce({ items: [], total: 0, limit: 1 });
    const editedView = renderAt(<OperationsPage user={adminUser} />, '/operations');
    const editedInput = screen.getByLabelText('External Command Line');
    if (!(editedInput instanceof HTMLTextAreaElement)) {
      throw new Error('Expected HTMLTextAreaElement for External Command Line');
    }
    fireEvent.change(editedInput, {
      target: { value: '[1700000000] ADD_HOST_COMMENT;<host>;1;admin;Custom user draft' },
    });
    await act(async () => {
      resolveDelayedHost?.({ items: [sampleHostItem], total: 1, limit: 1 });
      await Promise.resolve();
    });
    expect(editedInput.value).toBe(
      '[1700000000] ADD_HOST_COMMENT;<host>;1;admin;Custom user draft',
    );
    editedView.unmount();

    // When cluster has no hosts/services, presets fall back to <host>/<service>
    hostsSpy.mockResolvedValue({ items: [], total: 0, limit: 1 });
    servicesSpy.mockResolvedValue({ items: [], total: 0, limit: 1 });
    renderAt(<OperationsPage user={adminUser} />, '/operations');
    const fallbackInput = screen.getByLabelText('External Command Line');
    if (!(fallbackInput instanceof HTMLTextAreaElement)) {
      throw new Error('Expected HTMLTextAreaElement for External Command Line');
    }
    fireEvent.click(screen.getByRole('button', { name: 'Passive Service Result' }));
    expect(fallbackInput.value).toContain('PROCESS_SERVICE_CHECK_RESULT;<host>;<service>;');
  });

  it('audits Config Editor rights, filters UsersPage by clickable role cards & search, and validates Contact scope + Effective Scope in UserModals', async () => {
    vi.spyOn(api, 'listUsers').mockResolvedValue([
      adminUser,
      {
        id: 2,
        username: 'ops-web',
        display_name: 'Web Operator',
        role: 'operator',
        contact_name: 'team-web',
        can_manage_config: true,
        created_at: '2026-12-05T09:00:00Z',
      },
      {
        id: 3,
        username: 'viewer-db',
        display_name: 'DB Viewer',
        role: 'viewer',
        contact_name: 'team-db',
        created_at: '2026-12-06T09:00:00Z',
      },
    ]);
    vi.spyOn(api, 'getConfigContacts').mockResolvedValue(['team-web', 'team-db']);

    renderAt(<UsersPage user={adminUser} />, '/users');

    // Config Editor badge visible in UsersTable
    expect(await screen.findByText('Config Editor')).toBeInTheDocument();
    expect(screen.getByText('Full (Admin)')).toBeInTheDocument();

    // Clickable Role KPI card filters table
    const roleGroup = screen.getByRole('group', { name: 'Filter users by role' });
    fireEvent.click(within(roleGroup).getByRole('button', { name: /operator/i }));
    expect(screen.getByText('Web Operator')).toBeInTheDocument();
    expect(screen.queryByText('DB Viewer')).not.toBeInTheDocument();

    // Reset role filter & search by contact
    fireEvent.click(within(roleGroup).getByRole('button', { name: /operator/i }));
    fireEvent.change(screen.getByLabelText('Search users'), { target: { value: 'team-db' } });
    expect(screen.getByText('DB Viewer')).toBeInTheDocument();
    expect(screen.queryByText('Web Operator')).not.toBeInTheDocument();

    // Open New User modal: delegation disabled without contact, warns on unknown contact, shows Effective Scope
    fireEvent.click(screen.getByRole('button', { name: /New User/i }));
    const dialog = screen.getByRole('dialog');
    const delegationCheckbox = within(dialog).getByRole('checkbox');
    expect(delegationCheckbox).toBeDisabled();
    expect(within(dialog).getByTestId('effective-scope-preview')).toHaveTextContent(
      /Read-only monitoring visibility/i,
    );

    // Typing an unknown contact enables delegation (for non-admin) and shows non-blocking warning
    const contactInput = within(dialog).getByLabelText('Contact scope (optional)');
    fireEvent.input(contactInput, { target: { value: 'ghost-contact' } });
    expect(within(dialog).getByText(/not listed in compiled config contacts/i)).toBeInTheDocument();
    expect(delegationCheckbox).toBeEnabled();

    // Switching role to admin re-disables delegation with clear explanation
    fireEvent.change(within(dialog).getByLabelText('Role'), { target: { value: 'admin' } });
    expect(delegationCheckbox).toBeDisabled();
    expect(within(dialog).getByText(/already have full configuration editing access/i)).toBeInTheDocument();
  });
});
