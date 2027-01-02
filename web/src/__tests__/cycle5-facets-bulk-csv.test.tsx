// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApiError, ResponseValidationError, api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { LONG_TIMEOUT_MS, requestTimeout } from '../api/requestTimeout';
import type { AuthUser, HostStatus, ServiceStatus } from '../api/types';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { MAX_BULK_TARGETS, executeBulkCommandChunks } from '../hooks/useBulkCommands';
import { HostsPage } from '../pages/HostsPage';
import { ServicesPage } from '../pages/ServicesPage';

const operatorUser: AuthUser = {
  id: 1,
  username: 'ops',
  display_name: 'Operations',
  role: 'operator',
};

const viewerUser: AuthUser = {
  id: 2,
  username: 'viewer',
  display_name: 'Read Only',
  role: 'viewer',
};

const hostFixture = (overrides: Partial<HostStatus> = {}): HostStatus => ({
  name: 'edge-01',
  alias: 'Edge 01',
  address: '10.10.0.1',
  realm: 'EU-West',
  state: 1,
  state_type: 0,
  attempt: 1,
  max_attempts: 3,
  output: 'CRITICAL - packet loss 100%',
  acknowledged: false,
  in_downtime: false,
  flapping: true,
  active_checks_enabled: false,
  passive_checks_enabled: true,
  notifications_enabled: false,
  business_impact: 4,
  effective_business_impact: 4,
  is_problem: true,
  is_impact: false,
  latency_ms: 1,
  execution_time_ms: 10,
  percent_state_change: 42,
  updated_at: '2027-01-02T10:00:00Z',
  last_check: '2027-01-02T10:00:00Z',
  last_state_change: '2027-01-02T09:50:00Z',
  ...overrides,
});

const serviceFixture = (overrides: Partial<ServiceStatus> = {}): ServiceStatus => ({
  host_name: 'web-01',
  description: 'HTTP /ready',
  display_name: 'HTTP /ready',
  realm: 'EU-West',
  state: 2,
  state_type: 1,
  attempt: 3,
  max_attempts: 3,
  output: 'CRITICAL - 503 Service Unavailable',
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
  latency_ms: 2,
  execution_time_ms: 15,
  percent_state_change: 0,
  updated_at: '2027-01-02T10:00:00Z',
  last_check: '2027-01-02T10:00:00Z',
  last_state_change: '2027-01-02T09:40:00Z',
  ...overrides,
});

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <div data-testid="where">{pathname + decodeURIComponent(search)}</div>;
};

function callUrl(input: RequestInfo | URL | undefined): string {
  if (typeof input === 'string') return input;
  if (input instanceof URL) return input.toString();
  if (input instanceof Request) return input.url;
  return '';
}

function renderAt(address: string, ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[address]}>
        <Where />
        {ui}
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('Cycle 5 API client: facets query encoding, bulkCommand & streaming CSV exports', () => {
  it('encodes all 6 tri-state facets (including explicit false) and hostgroup on hostsPage/servicesPage', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ items: [], total: 0, limit: 100 }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await api.hostsPage({
      flapping: true,
      in_downtime: false,
      acknowledged: true,
      state_type: 'soft',
      checks_disabled: true,
      notifications_disabled: false,
    });

    const hostsUrl = callUrl(fetchMock.mock.calls[0]?.[0]);
    const hostsParams = new URLSearchParams(hostsUrl.split('?')[1]);
    expect(hostsParams.get('flapping')).toBe('true');
    expect(hostsParams.get('in_downtime')).toBe('false');
    expect(hostsParams.get('acknowledged')).toBe('true');
    expect(hostsParams.get('state_type')).toBe('soft');
    expect(hostsParams.get('checks_disabled')).toBe('true');
    expect(hostsParams.get('notifications_disabled')).toBe('false');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ items: [], total: 0, limit: 100 }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await api.servicesPage({
      hostgroup: 'web-tier',
      servicegroup: 'http-checks',
      flapping: false,
      in_downtime: true,
      acknowledged: false,
      state_type: 'hard',
      checks_disabled: false,
      notifications_disabled: true,
    });

    const servicesUrl = callUrl(fetchMock.mock.calls[1]?.[0]);
    const servicesParams = new URLSearchParams(servicesUrl.split('?')[1]);
    expect(servicesParams.get('hostgroup')).toBe('web-tier');
    expect(servicesParams.get('servicegroup')).toBe('http-checks');
    expect(servicesParams.get('flapping')).toBe('false');
    expect(servicesParams.get('in_downtime')).toBe('true');
    expect(servicesParams.get('acknowledged')).toBe('false');
    expect(servicesParams.get('state_type')).toBe('hard');
    expect(servicesParams.get('checks_disabled')).toBe('false');
    expect(servicesParams.get('notifications_disabled')).toBe('true');
  });

  it('validates POST /api/v1/commands/bulk via Zod and rejects malformed payloads', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          action: 'disable_notifications',
          requested: 2,
          succeeded: 1,
          failed: 0,
          denied: 1,
          results: [
            { host_name: 'edge-01', status: 'ok' },
            { host_name: 'secret-01', status: 'denied', error: 'outside contact scope' },
          ],
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    );

    const res = await api.bulkCommand({
      action: 'disable_notifications',
      targets: [{ host_name: 'edge-01' }, { host_name: 'secret-01' }],
    });

    expect(res).toMatchObject({
      action: 'disable_notifications',
      requested: 2,
      succeeded: 1,
      failed: 0,
      denied: 1,
    });
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/v1/commands/bulk');
    expect(fetchMock.mock.calls[0]?.[1]?.method).toBe('POST');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ action: 'invalid_action', requested: 1 }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    await expect(
      api.bulkCommand({ action: 'force_check', targets: [{ host_name: 'edge-01' }] }),
    ).rejects.toBeInstanceOf(ResponseValidationError);
  });

  it('streams exportHostsCSV / exportServicesCSV with cookies, X-Export-Truncated header, AbortSignal, and long timeout', async () => {
    expect(requestTimeout('/api/v1/hosts/export.csv?flapping=true').ms).toBe(LONG_TIMEOUT_MS);
    expect(requestTimeout('/api/v1/services/export.csv?hostgroup=db').ms).toBe(LONG_TIMEOUT_MS);
    expect(requestTimeout('/api/v1/commands/bulk', 'POST').ms).toBe(LONG_TIMEOUT_MS);

    const fetchMock = vi.spyOn(globalThis, 'fetch');
    fetchMock.mockResolvedValueOnce(
      new Response('name,state\r\nedge-01,DOWN\r\n', {
        status: 200,
        headers: {
          'Content-Type': 'text/csv; charset=utf-8',
          'X-Export-Truncated': 'true',
        },
      }),
    );

    const hostExport = await api.exportHostsCSV({
      flapping: true,
      state_type: 'hard',
      notifications_disabled: true,
    });
    expect(hostExport.truncated).toBe(true);
    expect(hostExport.rowCount).toBe(1);
    expect(hostExport.blob).toBeInstanceOf(Blob);
    const hostExportUrl = callUrl(fetchMock.mock.calls[0]?.[0]);
    expect(hostExportUrl).toContain('/api/v1/hosts/export.csv?');
    expect(hostExportUrl).toContain('flapping=true');
    expect(hostExportUrl).toContain('state_type=hard');
    expect(hostExportUrl).toContain('notifications_disabled=true');
    expect(fetchMock.mock.calls[0]?.[1]?.credentials).toBe('include');

    fetchMock.mockResolvedValueOnce(
      new Response('\uFEFFhost_name,description,output\r\nweb-01,HTTP,"line1\r\nline2"\r\nweb-02,PING,OK\r\n', {
        status: 200,
        headers: {
          'Content-Type': 'text/csv; charset=utf-8',
          'X-Export-Truncated': 'false',
        },
      }),
    );

    const svcExport = await api.exportServicesCSV({ hostgroup: 'web-tier', checks_disabled: true });
    expect(svcExport.truncated).toBe(false);
    expect(svcExport.rowCount).toBe(2);
    const svcExportUrl = callUrl(fetchMock.mock.calls[1]?.[0]);
    expect(svcExportUrl).toContain('/api/v1/services/export.csv?');
    expect(svcExportUrl).toContain('hostgroup=web-tier');
    expect(svcExportUrl).toContain('checks_disabled=true');

    // Already-aborted AbortSignal rejects immediately with AbortError without invoking fetch
    const aborted = new AbortController();
    aborted.abort();
    const callsBefore = fetchMock.mock.calls.length;
    await expect(api.exportHostsCSV({}, aborted.signal)).rejects.toMatchObject({
      name: 'AbortError',
    });
    expect(fetchMock.mock.calls.length).toBe(callsBefore);
  });
});

describe('Cycle 5 URL-synced Inventory Facets on HostsPage & ServicesPage', () => {
  it('syncs all 6 facets (flapping, in_downtime, acknowledged, checks_disabled, notifications_disabled, state_type) with URL, Saved Filters & Reset filters on HostsPage', async () => {
    const hostsSpy = vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [hostFixture()],
      total: 1,
      limit: 100,
    });
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([]);

    renderAt('/hosts', <HostsPage user={operatorUser} />);
    await screen.findByText('edge-01');

    // Runtime disabled flags are rendered on host rows
    expect(screen.getByTitle('Checks Disabled')).toHaveTextContent('CHK OFF');
    expect(screen.getByTitle('Notifications Disabled')).toHaveTextContent('MUTED');

    fireEvent.click(screen.getByRole('button', { name: 'Flapping' }));
    fireEvent.click(screen.getByRole('button', { name: 'In Downtime' }));
    fireEvent.click(screen.getByRole('button', { name: 'Acknowledged' }));
    fireEvent.click(screen.getByRole('button', { name: 'Checks Off' }));
    fireEvent.click(screen.getByRole('button', { name: 'Alerts Off' }));

    const stateTypeGroup = screen.getByRole('group', { name: 'State type' });
    fireEvent.click(within(stateTypeGroup).getByRole('button', { name: 'SOFT' }));

    await waitFor(() => {
      expect(hostsSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({
          flapping: true,
          in_downtime: true,
          acknowledged: true,
          checks_disabled: true,
          notifications_disabled: true,
          state_type: 'soft',
        }),
      );
    });

    const locationText = screen.getByTestId('where').textContent;
    expect(locationText).toContain('flapping=true');
    expect(locationText).toContain('in_downtime=true');
    expect(locationText).toContain('acknowledged=true');
    expect(locationText).toContain('checks_disabled=true');
    expect(locationText).toContain('notifications_disabled=true');
    expect(locationText).toContain('state_type=soft');
    expect(screen.getByTestId('active-filters-count')).toHaveTextContent('6 filters active');

    // 1-click Reset filters clears every facet
    fireEvent.click(screen.getByRole('button', { name: 'Reset filters' }));
    await waitFor(() => {
      expect(screen.queryByTestId('active-filters-count')).not.toBeInTheDocument();
    });
    expect(screen.getByTestId('where').textContent).toBe('/hosts');
    await waitFor(() => {
      expect(hostsSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({
          flapping: undefined,
          in_downtime: undefined,
          acknowledged: undefined,
          checks_disabled: undefined,
          notifications_disabled: undefined,
          state_type: undefined,
        }),
      );
    });
  });

  it('supports searchable Hostgroup combobox alongside Realm and Servicegroup plus all 6 facets on ServicesPage', async () => {
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: ['EU-West', 'US-East'],
      host_groups: ['web-tier', 'db-tier'],
      service_groups: ['http-checks', 'replication'],
    });
    const servicesSpy = vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [serviceFixture()],
      total: 1,
      limit: 100,
    });

    renderAt(
      '/services?hostgroup=web-tier&state_type=hard&flapping=true',
      <ServicesPage user={operatorUser} />,
    );

    await waitFor(() => {
      expect(servicesSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          hostgroup: 'web-tier',
          state_type: 'hard',
          flapping: true,
        }),
      );
    });

    // Wait for filter values to hydrate the combobox options, then switch hostgroup
    const hostgroupCombobox = await screen.findByRole('combobox', {
      name: 'Filter services by hostgroup',
    });
    expect(hostgroupCombobox).toHaveValue('web-tier');

    fireEvent.focus(hostgroupCombobox);
    fireEvent.click(await screen.findByRole('option', { name: 'db-tier' }));
    await waitFor(() => {
      expect(servicesSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ hostgroup: 'db-tier', state_type: 'hard', flapping: true }),
      );
    });
    expect(screen.getByTestId('where').textContent).toContain('hostgroup=db-tier');
  });

  it('recognizes Cycle 5 facet query params in SavedFiltersMenu', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([
      {
        id: 'v-flap',
        name: 'Muted Flapping Web',
        kind: 'list',
        owner: 'ops',
        shared: false,
        filters: {
          list: 'services',
          hostgroup: 'web-tier',
          flapping: 'true',
          notifications_disabled: 'true',
          state_type: 'soft',
        },
        layout: {},
        created_at: '2027-01-02T00:00:00Z',
        updated_at: '2027-01-02T00:00:00Z',
      },
    ]);

    renderAt(
      '/services?hostgroup=web-tier&flapping=true&notifications_disabled=true&state_type=soft',
      <SavedFiltersMenu page="services" user={operatorUser} />,
    );
    expect(await screen.findByTestId('active-saved-filter')).toHaveTextContent(
      'Muted Flapping Web',
    );
  });
});

describe('Cycle 5 Universal Single-Call Bulk Operations', () => {
  it('executes single-call bulk commands with exact succeeded/failed/denied reporting and confirmed disable_notifications', async () => {
    const s1 = serviceFixture({ host_name: 'web-01', description: 'HTTP' });
    const s2 = serviceFixture({ host_name: 'web-02', description: 'HTTPS' });
    const s3 = serviceFixture({ host_name: 'db-01', description: 'PG' });

    vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [s1, s2, s3],
      total: 3,
      limit: 100,
    });
    const bulkSpy = vi
      .spyOn(api, 'bulkCommand')
      .mockResolvedValueOnce({
        action: 'force_check',
        requested: 3,
        succeeded: 1,
        failed: 1,
        denied: 1,
        results: [
          { host_name: 'web-01', service_desc: 'HTTP', status: 'ok' },
          {
            host_name: 'web-02',
            service_desc: 'HTTPS',
            status: 'failed',
            error: 'scheduler timeout',
          },
          {
            host_name: 'db-01',
            service_desc: 'PG',
            status: 'denied',
            error: 'outside contact scope',
          },
        ],
      })
      .mockResolvedValueOnce({
        action: 'disable_notifications',
        requested: 3,
        succeeded: 3,
        failed: 0,
        denied: 0,
        results: [
          { host_name: 'web-01', service_desc: 'HTTP', status: 'ok' },
          { host_name: 'web-02', service_desc: 'HTTPS', status: 'ok' },
          { host_name: 'db-01', service_desc: 'PG', status: 'ok' },
        ],
      })
      .mockResolvedValueOnce({
        action: 'enable_checks',
        requested: 3,
        succeeded: 2,
        failed: 0,
        denied: 1,
        results: [
          { host_name: 'web-01', service_desc: 'HTTP', status: 'ok' },
          { host_name: 'web-02', service_desc: 'HTTPS', status: 'ok' },
          {
            host_name: 'db-01',
            service_desc: 'PG',
            status: 'denied',
            error: 'outside contact scope',
          },
        ],
      });

    renderAt('/services', <ServicesPage user={operatorUser} />);
    await screen.findByText('HTTP');

    // 1. Bulk Recheck across 3 services -> ONE bulkCommand call, reports exact succeeded/failed/denied
    fireEvent.click(screen.getByLabelText('Select all visible services'));
    fireEvent.click(screen.getByRole('button', { name: /Bulk Recheck/i }));

    await waitFor(() => expect(bulkSpy).toHaveBeenCalledTimes(1));
    expect(bulkSpy).toHaveBeenNthCalledWith(1, {
      action: 'force_check',
      targets: [
        { host_name: 'web-01', service_desc: 'HTTP' },
        { host_name: 'web-02', service_desc: 'HTTPS' },
        { host_name: 'db-01', service_desc: 'PG' },
      ],
    });
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Bulk recheck: 1 succeeded, 1 failed, 1 denied (web-02/HTTPS: scheduler timeout)',
    );

    // 2. Bulk Disable Alerts -> opens confirmation dialog -> sends ONE disable_notifications call
    fireEvent.click(screen.getByLabelText('Select all visible services'));
    fireEvent.click(screen.getByRole('button', { name: 'Disable Alerts' }));
    const confirmDialog = screen.getByRole('dialog');
    expect(confirmDialog).toHaveTextContent('Confirm Bulk Disable Alerts');
    expect(bulkSpy).toHaveBeenCalledTimes(1);

    fireEvent.click(within(confirmDialog).getByRole('button', { name: 'Disable alerts on 3' }));
    await waitFor(() => expect(bulkSpy).toHaveBeenCalledTimes(2));
    expect(bulkSpy).toHaveBeenNthCalledWith(2, {
      action: 'disable_notifications',
      targets: [
        { host_name: 'web-01', service_desc: 'HTTP' },
        { host_name: 'web-02', service_desc: 'HTTPS' },
        { host_name: 'db-01', service_desc: 'PG' },
      ],
    });
    expect(screen.getByRole('status')).toHaveTextContent(
      'Bulk disable alerts: 3 service(s) updated.',
    );

    // 3. Bulk Enable Checks -> executes immediately without confirmation, reports denied count cleanly
    fireEvent.click(screen.getByLabelText('Select all visible services'));
    fireEvent.click(screen.getByRole('button', { name: 'Enable Checks' }));
    await waitFor(() => expect(bulkSpy).toHaveBeenCalledTimes(3));
    expect(bulkSpy).toHaveBeenNthCalledWith(3, {
      action: 'enable_checks',
      targets: [
        { host_name: 'web-01', service_desc: 'HTTP' },
        { host_name: 'web-02', service_desc: 'HTTPS' },
        { host_name: 'db-01', service_desc: 'PG' },
      ],
    });
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Bulk enable checks: 2 succeeded, 1 denied (db-01/PG: outside contact scope)',
    );

    // 4. Bulk Schedule Downtime -> single bulkCommand call with action='downtime' + start/end times
    bulkSpy.mockResolvedValueOnce({
      action: 'downtime',
      requested: 3,
      succeeded: 3,
      failed: 0,
      denied: 0,
      results: [
        { host_name: 'web-01', service_desc: 'HTTP', status: 'ok' },
        { host_name: 'web-02', service_desc: 'HTTPS', status: 'ok' },
        { host_name: 'db-01', service_desc: 'PG', status: 'ok' },
      ],
    });
    fireEvent.click(screen.getByLabelText('Select all visible services'));
    fireEvent.click(screen.getByRole('button', { name: /Bulk Downtime/i }));
    const dtDialog = screen.getByRole('dialog');
    fireEvent.click(within(dtDialog).getByRole('button', { name: 'Apply to 3' }));
    await waitFor(() => expect(bulkSpy).toHaveBeenCalledTimes(4));
    const dtReq = bulkSpy.mock.calls[3]?.[0];
    expect(dtReq).toMatchObject({
      action: 'downtime',
      targets: [
        { host_name: 'web-01', service_desc: 'HTTP' },
        { host_name: 'web-02', service_desc: 'HTTPS' },
        { host_name: 'db-01', service_desc: 'PG' },
      ],
    });
    expect(dtReq?.start_time).toMatch(/^\d{4}-\d{2}-\d{2}T/);
    expect(dtReq?.end_time).toMatch(/^\d{4}-\d{2}-\d{2}T/);

    // 5. Bulk Disable Checks -> confirmation dialog supports Cancel and Confirm
    bulkSpy.mockResolvedValueOnce({
      action: 'disable_checks',
      requested: 3,
      succeeded: 3,
      failed: 0,
      denied: 0,
      results: [
        { host_name: 'web-01', service_desc: 'HTTP', status: 'ok' },
        { host_name: 'web-02', service_desc: 'HTTPS', status: 'ok' },
        { host_name: 'db-01', service_desc: 'PG', status: 'ok' },
      ],
    });
    fireEvent.click(screen.getByLabelText('Select all visible services'));
    fireEvent.click(screen.getByRole('button', { name: 'Disable Checks' }));
    const checksDialog = screen.getByRole('dialog');
    expect(checksDialog).toHaveTextContent('Confirm Bulk Disable Checks');
    fireEvent.click(within(checksDialog).getByRole('button', { name: 'Cancel' }));
    expect(bulkSpy).toHaveBeenCalledTimes(4);

    fireEvent.click(screen.getByRole('button', { name: 'Disable Checks' }));
    fireEvent.click(
      within(screen.getByRole('dialog')).getByRole('button', { name: 'Disable checks on 3' }),
    );
    await waitFor(() => expect(bulkSpy).toHaveBeenCalledTimes(5));
    expect(bulkSpy).toHaveBeenNthCalledWith(5, {
      action: 'disable_checks',
      targets: [
        { host_name: 'web-01', service_desc: 'HTTP' },
        { host_name: 'web-02', service_desc: 'HTTPS' },
        { host_name: 'db-01', service_desc: 'PG' },
      ],
    });
    expect(screen.getByRole('status')).toHaveTextContent(
      'Bulk disable checks: 3 service(s) updated.',
    );
  });

  it('hides all bulk toggles for viewers and surfaces API errors cleanly on bulk rejection', async () => {
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [hostFixture()],
      total: 1,
      limit: 100,
    });

    const viewerRender = renderAt('/hosts', <HostsPage user={viewerUser} />);
    await screen.findByText('edge-01');
    expect(screen.queryByRole('button', { name: 'Disable Alerts' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Disable Checks' })).not.toBeInTheDocument();
    viewerRender.unmount();

    vi.spyOn(api, 'bulkCommand').mockRejectedValueOnce(
      new ApiError(403, 'all targets are outside your contact scope'),
    );

    renderAt('/hosts', <HostsPage user={operatorUser} />);
    await screen.findByText('edge-01');
    fireEvent.click(screen.getByLabelText('Select host edge-01'));
    fireEvent.click(screen.getByRole('button', { name: 'Enable Alerts' }));

    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent(
        'all targets are outside your contact scope',
      );
    });
    // Selection preserved on HTTP failure so operator can adjust selection
    expect(screen.getByText('1 host(s) selected')).toBeInTheDocument();
  });

  it('preserves earlier chunk successes, invalidates queries, and surfaces partial counts + error when a >500-target chunk throws', async () => {
    const allTargets = Array.from({ length: MAX_BULK_TARGETS + 100 }, (_, i) => ({
      host_name: `bulk-h-${i}`,
    }));
    const sendChunk = vi
      .fn()
      .mockResolvedValueOnce({
        action: 'force_check' as const,
        requested: 500,
        succeeded: 495,
        failed: 3,
        denied: 2,
        results: [{ host_name: 'bulk-h-0', status: 'ok' as const }],
      })
      .mockRejectedValueOnce(new ApiError(502, 'upstream cluster daemon unavailable'));

    const outcome = await executeBulkCommandChunks(
      { action: 'force_check', targets: allTargets },
      sendChunk,
    );
    expect(sendChunk).toHaveBeenCalledTimes(2);
    expect(outcome.completedChunks).toBe(1);
    expect(outcome.abortedTargets).toBe(100);
    expect(outcome.response).toMatchObject({
      requested: 500,
      succeeded: 495,
      failed: 3,
      denied: 2,
    });
    expect(outcome.chunkError).toBeInstanceOf(ApiError);

    // End-to-end hook integration on HostsPage with 600 hosts: invalidates queries when totalSucceeded > 0
    // and surfaces accumulated counts + failing chunk error instead of discarding chunk 1 successes.
    const manyHosts = Array.from({ length: MAX_BULK_TARGETS + 100 }, (_, i) =>
      hostFixture({ name: `chunk-host-${String(i).padStart(3, '0')}` }),
    );
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: manyHosts,
      total: manyHosts.length,
      limit: 100,
    });
    const bulkSpy = vi
      .spyOn(api, 'bulkCommand')
      .mockResolvedValueOnce({
        action: 'force_check',
        requested: 500,
        succeeded: 495,
        failed: 3,
        denied: 2,
        results: [],
      })
      .mockRejectedValueOnce(new ApiError(502, 'upstream cluster daemon unavailable'));

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries');

    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/hosts']}>
          <HostsPage user={operatorUser} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const selectAll = await screen.findByLabelText('Select all visible hosts');
    fireEvent.click(selectAll);
    fireEvent.click(screen.getByRole('button', { name: /Bulk Recheck/i }));

    await waitFor(() => expect(bulkSpy).toHaveBeenCalledTimes(2));
    expect(bulkSpy.mock.calls[0]?.[0].targets).toHaveLength(500);
    expect(bulkSpy.mock.calls[1]?.[0].targets).toHaveLength(100);
    expect(invalidateSpy).toHaveBeenCalled();
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Bulk recheck: 495 succeeded, 103 failed, 2 denied (upstream cluster daemon unavailable)',
    );
  });
});

describe('Cycle 5 Streaming 50k CSV Export UX', () => {
  it('displays truncation warning banner when X-Export-Truncated is true and supports cancel on ServicesPage', async () => {
    const createObjectURL = vi.fn(() => 'blob:csv-stream');
    const revokeObjectURL = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { value: createObjectURL, configurable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeObjectURL, configurable: true });
    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => undefined);

    vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [serviceFixture()],
      total: 52_000,
      limit: 100,
    });

    let pendingSignal: AbortSignal | undefined;
    const exportSpy = vi
      .spyOn(api, 'exportServicesCSV')
      .mockResolvedValueOnce({
        blob: new Blob(['host_name,description\r\nweb-01,HTTP /ready\r\n'], {
          type: 'text/csv; charset=utf-8',
        }),
        truncated: true,
        rowCount: 1,
      })
      .mockImplementationOnce((_params, signal) => {
        pendingSignal = signal;
        return new Promise(() => undefined);
      });

    renderAt('/services?hostgroup=web-tier&flapping=true', <ServicesPage user={operatorUser} />);
    await screen.findByText('HTTP /ready');

    // Truncated export downloads file AND shows the 50,000-row cap warning banner
    fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }));
    await waitFor(() => {
      expect(screen.getByRole('status')).toHaveTextContent(
        'Export capped at 50,000 rows — narrow your filters to export the rest.',
      );
    });
    expect(exportSpy).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({ hostgroup: 'web-tier', flapping: true }),
      expect.any(AbortSignal),
    );
    expect(clickSpy).toHaveBeenCalledTimes(1);

    // Second export cancelled mid-stream -> aborts signal and does not trigger another download
    fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }));
    const cancelBtn = await screen.findByRole('button', { name: 'Cancel export' });
    expect(pendingSignal?.aborted).toBe(false);

    fireEvent.click(cancelBtn);
    expect(pendingSignal?.aborted).toBe(true);
    await waitFor(() => {
      expect(screen.getByRole('status')).toHaveTextContent('CSV export cancelled.');
    });
    expect(clickSpy).toHaveBeenCalledTimes(1);
  });
});
