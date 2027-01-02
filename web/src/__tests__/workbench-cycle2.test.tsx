// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { api } from '../api/client';
import { enterpriseApi, type SavedView } from '../api/enterprise';
import type { AuthUser, HostStatus, ServiceStatus } from '../api/types';
import { DraftWorkbench } from '../components/config/DraftWorkbench';
import { keepConfigDraft } from '../components/config/configDraftMemory';
import { createInitialConfigEditorModel } from '../components/config/configEditorMachine';
import { DashboardForm } from '../components/portal/DashboardForm';
import { MeasurePicker } from '../components/portal/MeasurePicker';
import { PortalDashboard } from '../components/portal/PortalDashboard';
import { ConfigPage } from '../pages/ConfigPage';
import { PortalsPage } from '../pages/PortalsPage';
import { TopologyPage } from '../pages/TopologyPage';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Admin',
};

const LocationProbe: React.FC = () => {
  const loc = useLocation();
  return <div data-testid="location-probe">{`${loc.pathname}${loc.search}`}</div>;
};

function renderWithRouter(ui: React.ReactElement, initialEntry = '/') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        {ui}
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('Cycle 2 Workbench — Impact Graph & Topology', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('highlights daemon config hash DRIFT on 6 Daemons tab and syncs Impact DAG filters to URL', async () => {
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: ['Europe', 'US'],
      host_groups: [],
      service_groups: [],
    });
    vi.spyOn(api, 'topology').mockResolvedValue({
      config_hash: 'aaaa1111bbbb2222',
      source: 'demo',
      realms: [{ name: 'Europe', default: true }],
      daemons: [
        {
          name: 'arbiter-1',
          role: 'arbiter',
          realm: 'Europe',
          address: '10.0.0.1',
          port: 7770,
          healthy: true,
          active: true,
          spare: false,
          config_hash: 'aaaa1111bbbb2222',
          version: '1.0.0',
          last_heartbeat: '2027-01-01T00:00:00Z',
          started_at: '2027-01-01T00:00:00Z',
          stats: {},
        },
        {
          name: 'poller-stale',
          role: 'poller',
          realm: 'Europe',
          address: '10.0.0.2',
          port: 7771,
          healthy: true,
          active: true,
          spare: false,
          config_hash: 'dead9999beef0000',
          version: '1.0.0',
          last_heartbeat: '2027-01-01T00:00:00Z',
          started_at: '2027-01-01T00:00:00Z',
          stats: {},
        },
      ],
    });
    const graphSpy = vi.spyOn(api, 'impactGraph').mockResolvedValue({
      nodes: [
        {
          id: 'host:gw-01',
          object_type: 'host',
          host_name: 'gw-01',
          label: 'gw-01',
          state: 'DOWN',
          is_problem: true,
          is_impact: false,
          is_bp_rule: false,
          business_impact: 5,
          effective_business_impact: 5,
          realm: 'Europe',
        },
      ],
      edges: [],
    });

    renderWithRouter(<TopologyPage />, '/topology');

    // Drift badges appear on the tab, summary banner, and out-of-sync daemon card
    expect(await screen.findByTestId('topology-tab-drift-badge')).toHaveTextContent('DRIFT (1)');
    expect(screen.getByTestId('topology-drift-summary')).toHaveTextContent(/1 daemon\(s\) out of sync/i);
    expect(screen.getByTestId('daemon-drift-poller-stale')).toHaveTextContent('DRIFT');

    // Switch to Impact DAG tab -> legend shows Service Dependency + minimap + filters sync to URL
    fireEvent.click(screen.getByRole('tab', { name: /Impact DAG/i }));
    await waitFor(() => {
      expect(screen.getByTestId('impact-graph-canvas')).toBeInTheDocument();
    });
    expect(screen.getByText('Service Dependency')).toBeInTheDocument();
    expect(screen.getByTestId('impact-graph-minimap')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('Filter graph by realm'), { target: { value: 'Europe' } });
    fireEvent.click(screen.getByLabelText('Problems only'));

    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toContain('realm=Europe');
      expect(screen.getByTestId('location-probe').textContent).toContain('problems_only=true');
      expect(graphSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ realm: 'Europe', problems_only: true }),
      );
    });
  });
});

describe('Cycle 2 Workbench — NOC Dashboards, Chips, Batch MeasurePicker & TV Playlist', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  const sampleView: SavedView = {
    id: 'view-1',
    name: 'Core NOC',
    kind: 'portal',
    owner: 'admin',
    shared: false,
    filters: {},
    layout: {
      version: 2,
      range: '6h',
      scope: {},
      widgets: [
        { id: 'w-1', type: 'markdown_note', title: 'Runbook', width: 6, height: 0, config: { text: 'Check DNS' } },
        { id: 'w-2', type: 'markdown_note', title: 'Contacts', width: 6, height: 0, config: { text: 'Pager' } },
      ],
    },
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
  };

  it('supports click-to-select, grip-only drag, Undo/Redo, collapsible EditorSide, Expand modal & Refresh/Pause cadence', () => {
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: [],
      host_groups: [],
      service_groups: [],
    });

    renderWithRouter(
      <PortalDashboard
        view={sampleView}
        canEdit
        onSaveLayout={vi.fn().mockResolvedValue(undefined)}
      />,
      '/portals?view=view-1',
    );

    // View mode: Refresh cadence + Pause + single-widget Fullscreen Focus modal
    const cadenceSelect = screen.getByLabelText('Refresh cadence');
    fireEvent.change(cadenceSelect, { target: { value: '30s' } });
    expect(cadenceSelect).toHaveValue('30s');
    fireEvent.click(screen.getByLabelText('Pause auto-refresh'));
    expect(cadenceSelect).toHaveValue('paused');

    fireEvent.click(screen.getByRole('button', { name: 'Expand Runbook' }));
    const focusDialog = screen.getByRole('dialog');
    expect(within(focusDialog).getByText('Runbook')).toBeInTheDocument();
    fireEvent.click(within(focusDialog).getByLabelText('Close modal'));

    // Enter edit mode
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }));
    const card1 = screen.getByTestId('dashboard-card-w-1');
    // Card section itself is not draggable; grip handle is draggable
    expect(card1).not.toHaveAttribute('draggable', 'true');
    const grip = within(card1).getByTitle('Drag to reorder');
    expect(grip).toHaveAttribute('draggable', 'true');

    // Clicking anywhere on card selects it
    fireEvent.click(card1);
    expect(within(card1).getByRole('button', { name: 'Settings of "Runbook"' })).toHaveAttribute(
      'aria-pressed',
      'true',
    );

    // Collapse & expand < xl EditorSide drawer
    const collapseBtn = screen.getByRole('button', { name: 'Collapse editor panel' });
    fireEvent.click(collapseBtn);
    expect(screen.getByRole('button', { name: 'Expand editor panel' })).toBeInTheDocument();

    // Remove a widget then Undo and Redo via toolbar buttons
    fireEvent.click(within(card1).getByRole('button', { name: 'Remove Runbook' }));
    expect(screen.queryByTestId('dashboard-card-w-1')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Undo layout change' }));
    expect(screen.getByTestId('dashboard-card-w-1')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Redo layout change' }));
    expect(screen.queryByTestId('dashboard-card-w-1')).not.toBeInTheDocument();
  });

  it('uses chip combobox for contact groups in DashboardForm and batch checkboxes in MeasurePicker', async () => {
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: [],
      host_groups: [],
      service_groups: [],
    });
    vi.spyOn(enterpriseApi, 'configObjectSchema').mockResolvedValue({
      schemas: {},
      templates: { host: [], service: [], contact: [] },
      time_periods: [],
      contacts: [],
      contact_groups: ['ops-sre', 'payments-oncall'],
      realms: [],
    });

    const onSubmit = vi.fn();
    renderWithRouter(
      <DashboardForm
        user={adminUser}
        suggestedGroups={['network-team']}
        pending={false}
        onSubmit={onSubmit}
      />,
    );

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Ops Board' } });
    fireEvent.change(screen.getByLabelText('Who sees it'), { target: { value: 'groups' } });

    const groupInput = screen.getByRole('combobox', { name: 'Contact groups' });
    fireEvent.focus(groupInput);
    fireEvent.click(await screen.findByRole('button', { name: 'ops-sre' }));
    fireEvent.change(groupInput, { target: { value: 'custom-team' } });
    fireEvent.keyDown(groupInput, { key: 'Enter' });

    fireEvent.click(screen.getByRole('button', { name: 'Create the dashboard' }));
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({
        name: 'Ops Board',
        share_scope: 'groups',
        share_groups: ['ops-sre', 'custom-team'],
      }),
    );

    // MeasurePicker batch add
    const mockHost: HostStatus = {
      name: 'web-01',
      alias: 'Web 01',
      address: '10.0.0.1',
      realm: 'All',
      state: 0,
      state_type: 1,
      attempt: 1,
      max_attempts: 3,
      output: 'PING OK',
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
      last_check: '2027-01-01T00:00:00Z',
      next_check: '2027-01-01T00:01:00Z',
      last_state_change: '2027-01-01T00:00:00Z',
      updated_at: '2027-01-01T00:00:00Z',
    };
    const mockService: ServiceStatus = {
      host_name: 'web-01',
      description: 'HTTP',
      display_name: 'HTTP',
      realm: 'All',
      state: 0,
      state_type: 1,
      attempt: 1,
      max_attempts: 3,
      output: 'HTTP OK',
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
      last_check: '2027-01-01T00:00:00Z',
      next_check: '2027-01-01T00:01:00Z',
      last_state_change: '2027-01-01T00:00:00Z',
      updated_at: '2027-01-01T00:00:00Z',
    };
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [mockHost],
      total: 1,
      limit: 12,
    });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [mockService],
      total: 1,
      limit: 500,
    });
    vi.spyOn(api, 'perfdata').mockResolvedValue({
      metric: 'rta',
      metrics: ['rta', 'pl'],
      points: [],
    });

    const onMeasuresChange = vi.fn();
    renderWithRouter(<MeasurePicker targets={[]} onChange={onMeasuresChange} />);
    const hostInput = screen.getByPlaceholderText('Type a few letters…');
    fireEvent.focus(hostInput);
    fireEvent.change(hostInput, { target: { value: 'web' } });
    fireEvent.click(await screen.findByRole('button', { name: 'web-01' }));

    const rtaBox = await screen.findByLabelText('rta');
    const plBox = screen.getByLabelText('pl');
    fireEvent.click(rtaBox);
    fireEvent.click(plBox);
    fireEvent.click(screen.getByRole('button', { name: 'Add 2 measures' }));

    expect(onMeasuresChange).toHaveBeenCalledWith([
      { host: 'web-01', service: undefined, metric: 'rta' },
      { host: 'web-01', service: undefined, metric: 'pl' },
    ]);
  });

  it('activates Wall-Mode TV Playlist HUD from ?playlist=v1,v2&every=15 on PortalsPage', async () => {
    const view2: SavedView = { ...sampleView, id: 'view-2', name: 'Payments NOC' };
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: [],
      host_groups: [],
      service_groups: [],
    });
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([sampleView, view2]);

    renderWithRouter(<PortalsPage user={adminUser} />, '/portals?playlist=view-1,view-2&every=15');

    const hud = await screen.findByTestId('playlist-hud');
    expect(within(hud).getByText('Core NOC')).toBeInTheDocument();
    expect(within(hud).getByText('1/2')).toBeInTheDocument();

    fireEvent.click(within(hud).getByRole('button', { name: 'Next dashboard' }));
    expect(within(hud).getByText('Payments NOC')).toBeInTheDocument();
    expect(within(hud).getByText('2/2')).toBeInTheDocument();

    fireEvent.click(within(hud).getByRole('button', { name: 'Pause playlist' }));
    expect(within(hud).getByText('Paused')).toBeInTheDocument();
  });
});

describe('Cycle 2 Workbench — Safer Config Editor, Diff Preview, Validate & Provenance Jump', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    keepConfigDraft(adminUser.username, createInitialConfigEditorModel());
  });

  it('supports Diff Preview, dry-run Validate with click-to-line, snippets, Diff vs current, colorized DraftWorkbench, and ObjectBrowser provenance jump', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [
        { path: 'hosts.cfg', sha256: 'sha-h1', size: 40, updated_at: '2027-01-01T00:00:00Z' },
        { path: 'services.cfg', sha256: 'sha-s1', size: 40, updated_at: '2027-01-01T00:00:00Z' },
      ],
    });
    vi.spyOn(api, 'getConfigFile').mockImplementation((path) =>
      Promise.resolve({
        path,
        content:
          path === 'services.cfg'
            ? 'define service {\n  service_description HTTP\n}\n'
            : 'define host {\n  host_name web-01\n  bad_key 1\n}\n',
        sha256: path === 'services.cfg' ? 'sha-s1' : 'sha-h1',
        size: 40,
        updated_at: '2027-01-01T00:00:00Z',
      }),
    );
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([
      {
        id: 7,
        path: 'hosts.cfg',
        previous_content: 'define host {\n  host_name web-01\n}\n',
        content: 'define host {\n  host_name web-01\n  address 10.0.0.1\n}\n',
        author: 'admin',
        message: 'Set IP',
        sha256: 'rev7sha',
        created_at: '2027-01-01T00:00:00Z',
      },
    ]);
    vi.spyOn(api, 'validateConfig').mockResolvedValue({
      valid: false,
      errors: [{ file: 'hosts.cfg', line: 3, message: 'unknown directive bad_key' }],
      warnings: [],
      counts: { hosts: 1 },
    });
    vi.spyOn(api, 'configObjects').mockResolvedValue({
      hash: 'h1',
      source: 'demo',
      loaded_at: '2027-01-01T00:00:00Z',
      counts: { hosts: 1 },
      hosts: [{ name: 'web-01', address: '10.0.0.1', realm: 'All' }],
    });
    vi.spyOn(enterpriseApi, 'configProvenance').mockResolvedValue({
      type: 'host',
      name: 'web-01',
      file: 'services.cfg',
      line: 2,
      templates: [],
      fields: [],
    });

    renderWithRouter(<ConfigPage user={adminUser} />, '/config');

    const textarea = await screen.findByLabelText<HTMLTextAreaElement>('Config file content');
    await waitFor(() => expect(textarea.value).toContain('bad_key'));

    // Dry-run Validate -> clickable Line 3 button selects line 3 in textarea
    fireEvent.click(screen.getByRole('button', { name: 'Validate' }));
    const lineBtn = await screen.findByRole('button', { name: 'Line 3' });
    fireEvent.click(lineBtn);
    expect(textarea.value.slice(textarea.selectionStart, textarea.selectionEnd)).toBe('  bad_key 1');

    // Insert snippet + Diff Preview shows added lines
    fireEvent.click(screen.getByRole('button', { name: /Insert snippet/i }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Command block' }));
    expect(textarea.value).toContain('define command');

    fireEvent.click(screen.getByRole('button', { name: /Diff Preview/i }));
    expect(screen.getByTestId('cfg-editor-diff-preview')).toBeInTheDocument();
    expect(screen.getByText(/\+ define command \{/)).toBeInTheDocument();

    // Revision history "Diff vs current" toggle
    const revCard = screen.getByTestId('config-revision-7');
    fireEvent.click(within(revCard).getByRole('button', { name: 'Diff' }));
    fireEvent.click(within(revCard).getByRole('button', { name: 'Diff vs current' }));
    expect(
      within(revCard).getByText('Comparing revision #7 against current live file'),
    ).toBeInTheDocument();

    // Reset dirty edits so provenance jump opens cleanly without discard prompt
    fireEvent.click(screen.getByRole('button', { name: 'Write' }));
    fireEvent.change(screen.getByLabelText('Config file content'), {
      target: { value: 'define host {\n  host_name web-01\n  bad_key 1\n}\n' },
    });

    // Compiled Objects -> click Open source file -> jumps back to File Editor with services.cfg
    fireEvent.click(screen.getByRole('tab', { name: 'Compiled Objects' }));
    const sourceBtn = await screen.findByRole('button', { name: 'Open source file for web-01' });
    fireEvent.click(sourceBtn);
    await waitFor(() => {
      expect(screen.getByLabelText('Config file content')).toHaveValue(
        'define service {\n  service_description HTTP\n}\n',
      );
    });
  });

  it('renders colorized unified diff rows in DraftWorkbench instead of raw preformatted text', async () => {
    vi.spyOn(enterpriseApi, 'listConfigDrafts').mockResolvedValue([
      {
        id: 'd-1',
        title: 'Colorized diff draft',
        author: 'admin',
        status: 'draft',
        changes: [{ path: 'hosts.cfg', action: 'upsert', summary: 'Update host' }],
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
    ]);
    vi.spyOn(enterpriseApi, 'validateConfigDraft').mockResolvedValue({
      draft_id: 'd-1',
      valid: true,
      errors: [],
      warnings: [],
      counts: { hosts: 1 },
      diffs: [
        {
          path: 'hosts.cfg',
          action: 'upsert',
          diff: '--- a/hosts.cfg\n+++ b/hosts.cfg\n@@ -1,2 +1,2 @@\n-  address 10.0.0.1\n+  address 10.0.0.2',
        },
      ],
    });

    renderWithRouter(<DraftWorkbench user={adminUser} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Validate' }));
    const diffBlock = await screen.findByTestId('unified-diff-hosts.cfg');
    expect(diffBlock.querySelector('[data-diff-kind="header"]')).toBeTruthy();
    expect(diffBlock.querySelector('[data-diff-kind="hunk"]')).toBeTruthy();
    expect(diffBlock.querySelector('[data-diff-kind="del"]')).toBeTruthy();
    expect(diffBlock.querySelector('[data-diff-kind="add"]')).toBeTruthy();
  });
});
