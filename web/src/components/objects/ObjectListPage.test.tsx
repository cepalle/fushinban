// SPDX-License-Identifier: AGPL-3.0-or-later

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import type { AuthUser, HostStatus, ServiceStatus } from '../../api/types';
import { HostsPage } from '../../pages/HostsPage';
import { ServicesPage } from '../../pages/ServicesPage';
import { SavedFiltersMenu } from '../SavedFiltersMenu';
import { INVENTORY_DENSITY_STORAGE_KEY } from './objectList';

const EMPTY = { items: [], total: 0, limit: 100 };
const operator: AuthUser = { id: 1, username: 'ops', display_name: 'Ops', role: 'operator' };

const service: ServiceStatus = {
  host_name: 'web-01',
  description: 'HTTP /health',
  display_name: 'HTTP /health',
  realm: 'default',
  attempt: 3,
  max_attempts: 3,
  active_checks_enabled: true,
  passive_checks_enabled: true,
  notifications_enabled: true,
  latency_ms: 1,
  execution_time_ms: 12,
  percent_state_change: 0,
  updated_at: '2026-12-31T12:00:00Z',
  state: 2,
  state_type: 1,
  output: 'refused',
  acknowledged: false,
  in_downtime: false,
  flapping: false,
  is_problem: true,
  is_impact: false,
  business_impact: 2,
  effective_business_impact: 2,
  last_check: '2026-12-31T12:00:00Z',
  last_state_change: '2026-12-31T11:00:00Z',
};

const okService: ServiceStatus = {
  ...service,
  host_name: 'web-02',
  description: 'HTTPS /ready',
  display_name: 'HTTPS /ready',
  state: 0,
  is_problem: false,
  output: 'HTTP 200 OK - healthy response',
};

const downHost: HostStatus = {
  name: 'db-01',
  alias: 'Primary DB',
  address: '10.0.1.10',
  realm: 'EU-West',
  state: 1,
  state_type: 1,
  attempt: 3,
  max_attempts: 3,
  output: 'CRITICAL - Host unreachable via ICMP ping timeout',
  acknowledged: false,
  in_downtime: false,
  flapping: false,
  active_checks_enabled: true,
  passive_checks_enabled: true,
  notifications_enabled: true,
  business_impact: 5,
  effective_business_impact: 5,
  is_problem: true,
  is_impact: false,
  latency_ms: 2,
  execution_time_ms: 10,
  percent_state_change: 0,
  updated_at: '2026-12-31T12:00:00Z',
  last_check: '2026-12-31T12:00:00Z',
  last_state_change: '2026-12-31T11:30:00Z',
};

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <div data-testid="where">{pathname + decodeURIComponent(search)}</div>;
};

const open = (address: string, page: React.ReactElement) =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[address]}>
        <Where />
        {page}
      </MemoryRouter>
    </QueryClientProvider>,
  );

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

describe('ObjectListPage', () => {
  it('reads the filters of hosts from their own address and sends them under their API name', async () => {
    const hosts = vi.spyOn(api, 'hostsPage').mockResolvedValue(EMPTY);
    open('/hosts?hostgroup=web&unhandled=true&state=DOWN', <HostsPage />);
    await waitFor(() =>
      expect(hosts).toHaveBeenCalledWith(
        expect.objectContaining({ hostgroup: 'web', unhandled: true, state: 'DOWN' }),
      ),
    );
  });

  it('reads the filters of services from their own address and sends them under their API name', async () => {
    const services = vi.spyOn(api, 'servicesPage').mockResolvedValue(EMPTY);
    open('/services?servicegroup=http&bp=true', <ServicesPage />);
    await waitFor(() =>
      expect(services).toHaveBeenCalledWith(
        expect.objectContaining({ servicegroup: 'http', bp_only: true }),
      ),
    );
  });

  it('sends the commands on services with the host and the service', async () => {
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [service], total: 1, limit: 100 });
    const bulk = vi.spyOn(api, 'bulkCommand').mockResolvedValue({
      action: 'force_check',
      requested: 1,
      succeeded: 1,
      failed: 0,
      denied: 0,
      results: [{ host_name: 'web-01', service_desc: 'HTTP /health', status: 'ok' }],
    });
    open('/services', <ServicesPage user={operator} />);
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Select all visible services' }));
    fireEvent.click(screen.getByRole('button', { name: /recheck/i }));
    await waitFor(() =>
      expect(bulk).toHaveBeenCalledWith({
        action: 'force_check',
        targets: [{ host_name: 'web-01', service_desc: 'HTTP /health' }],
      }),
    );
  });

  it('exposes URL-synced quick-filter facet chips (Problems, Unhandled, BP Rules) and Reset filters', async () => {
    const services = vi.spyOn(api, 'servicesPage').mockResolvedValue(EMPTY);
    open('/services', <ServicesPage />);
    await waitFor(() => expect(services).toHaveBeenCalled());

    fireEvent.click(screen.getByRole('button', { name: 'Problems only' }));
    fireEvent.click(screen.getByRole('button', { name: 'Unhandled only' }));
    fireEvent.click(screen.getByRole('button', { name: 'BP Rules only' }));

    await waitFor(() =>
      expect(services).toHaveBeenLastCalledWith(
        expect.objectContaining({ problem: true, unhandled: true, bp_only: true }),
      ),
    );
    expect(screen.getByTestId('where').textContent).toContain('problem=true');
    expect(screen.getByTestId('where').textContent).toContain('unhandled=true');
    expect(screen.getByTestId('where').textContent).toContain('bp=true');
    expect(screen.getByTestId('active-filters-count')).toHaveTextContent('3 filters active');

    fireEvent.click(screen.getByRole('button', { name: 'Reset filters' }));
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: 'Reset filters' })).not.toBeInTheDocument();
    });
  });

  it('supports keyboard triage (j/k, Space select, Enter inspect, a/d/r), density toggle, severity borders, output tooltips & hover actions', async () => {
    vi.spyOn(api, 'servicesPage').mockResolvedValue({
      items: [service, okService],
      total: 2,
      limit: 100,
    });
    const recheckSpy = vi.spyOn(api, 'forceCheck').mockResolvedValue({ ok: true });
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([]);

    open('/services?inspect=object%3Fhost%3Dweb-02%26service%3DHTTPS%2B%252Fready', <ServicesPage user={operator} />);
    await screen.findByText('HTTP /health');

    // Output tooltip + severity left border + inspected row aria-current
    const outputEl = screen.getByTitle('refused');
    expect(outputEl).toBeInTheDocument();
    const probRow = screen.getByText('HTTP /health').closest('tr');
    const okRow = screen.getByText('HTTPS /ready').closest('tr');
    expect(probRow).toHaveAttribute('data-urgency', 'critical');
    expect(probRow?.className).toContain('border-l-[3px]');
    expect(okRow).toHaveAttribute('data-urgency', 'ok');
    expect(okRow).toHaveAttribute('aria-current', 'true');

    // Density toggle persists to localStorage
    fireEvent.click(screen.getByRole('button', { name: 'Compact' }));
    expect(localStorage.getItem(INVENTORY_DENSITY_STORAGE_KEY)).toBe('compact');
    expect(screen.getByTestId('services-virtual-scroll')).toHaveAttribute('data-density', 'compact');

    // Hover quick-action Force check on problem row
    fireEvent.click(screen.getByRole('button', { name: 'Force check HTTP /health' }));
    await waitFor(() =>
      expect(recheckSpy).toHaveBeenCalledWith('service', 'web-01', 'HTTP /health'),
    );

    // Keyboard triage: j -> active row 0, Space -> toggle bulk selection, Enter -> inspect, r -> recheck, a -> ack modal, d -> downtime modal
    fireEvent.keyDown(window, { key: 'j' });
    expect(probRow).toHaveAttribute('data-triage-active', 'true');

    fireEvent.keyDown(window, { key: ' ' });
    expect(screen.getByText('1 service(s) selected')).toBeInTheDocument();

    fireEvent.keyDown(window, { key: 'Enter' });
    expect(screen.getByTestId('where').textContent).toContain('host=web-01');

    fireEvent.keyDown(window, { key: 'a' });
    expect(screen.getByRole('dialog')).toHaveTextContent('Acknowledge Problem');
    fireEvent.keyDown(document, { key: 'Escape' });

    fireEvent.keyDown(window, { key: 'd' });
    expect(screen.getByRole('dialog')).toHaveTextContent('Schedule Downtime');
  });

  it('streams server-side CSV on Export CSV with active filters and triggers download', async () => {
    const createObjectURL = vi.fn(() => 'blob:test');
    const revokeObjectURL = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { value: createObjectURL, configurable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeObjectURL, configurable: true });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);

    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [downHost],
      total: 2,
      limit: 100,
    });
    const exportSpy = vi.spyOn(api, 'exportHostsCSV').mockResolvedValue({
      blob: new Blob(['name,state\r\ndb-01,DOWN\r\n'], { type: 'text/csv;charset=utf-8' }),
      truncated: false,
      rowCount: 1,
    });

    open('/hosts?problem=true', <HostsPage />);
    await screen.findByText('db-01');

    fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }));

    await waitFor(() => {
      expect(screen.getByRole('status')).toHaveTextContent('Exported 1 hosts to CSV.');
    });
    expect(exportSpy).toHaveBeenCalledWith(
      expect.objectContaining({ problem: true }),
      expect.any(AbortSignal),
    );
    expect(clickSpy).toHaveBeenCalled();
  });

  it('displays the active saved filter name pill in SavedFiltersMenu when URL params match a saved filter', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([
      {
        id: 'v-eu',
        name: 'EU Outages',
        kind: 'list',
        owner: 'ops',
        shared: false,
        filters: { list: 'hosts', problem: 'true', realm: 'EU-West' },
        layout: {},
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
    ]);

    open('/hosts?problem=true&realm=EU-West', <SavedFiltersMenu page="hosts" user={operator} />);
    expect(await screen.findByTestId('active-saved-filter')).toHaveTextContent('EU Outages');
  });

  it('tracks keyboard triage highlight and actions by object key across refetches/reorders (H5)', async () => {
    const prependedService: ServiceStatus = {
      ...service,
      host_name: 'edge-00',
      description: 'TLS Cert',
      display_name: 'TLS Cert',
    };
    let currentItems: ServiceStatus[] = [service, okService];
    vi.spyOn(api, 'servicesPage').mockImplementation(() =>
      Promise.resolve({ items: currentItems, total: currentItems.length, limit: 100 }),
    );
    const recheckSpy = vi.spyOn(api, 'forceCheck').mockResolvedValue({ ok: true });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/services']}>
          <Where />
          <ServicesPage user={operator} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await screen.findByText('HTTP /health');

    // Highlight first item (web-01 / HTTP /health)
    fireEvent.keyDown(window, { key: 'j' });
    expect(screen.getByText('HTTP /health').closest('tr')).toHaveAttribute(
      'data-triage-active',
      'true',
    );

    // Prepend a new service and refetch — highlight must stay pinned to web-01 / HTTP /health
    currentItems = [prependedService, service, okService];
    await qc.invalidateQueries();
    await screen.findByText('TLS Cert');

    expect(screen.getByText('TLS Cert').closest('tr')).not.toHaveAttribute('data-triage-active');
    expect(screen.getByText('HTTP /health').closest('tr')).toHaveAttribute(
      'data-triage-active',
      'true',
    );

    // Pressing 'r' acts on web-01 / HTTP /health, NOT the newly prepended edge-00 / TLS Cert
    fireEvent.keyDown(window, { key: 'r' });
    await waitFor(() =>
      expect(recheckSpy).toHaveBeenCalledWith('service', 'web-01', 'HTTP /health'),
    );
  });

  it('offers Cancel export button and aborts in-flight CSV export on cancel or unmount (L7)', async () => {
    const createObjectURL = vi.fn(() => 'blob:test');
    Object.defineProperty(URL, 'createObjectURL', { value: createObjectURL, configurable: true });
    let capturedSignal: AbortSignal | undefined;
    let exportCalls = 0;

    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [downHost], total: 1, limit: 100 });
    vi.spyOn(api, 'exportHostsCSV').mockImplementation((_params, signal) => {
      exportCalls += 1;
      capturedSignal = signal;
      return new Promise(() => undefined); // stays pending until aborted
    });

    const { unmount } = open('/hosts', <HostsPage />);
    await screen.findByText('db-01');

    // Start export, then click Cancel export
    fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }));
    const cancelBtn = await screen.findByRole('button', { name: 'Cancel export' });
    expect(capturedSignal?.aborted).toBe(false);

    fireEvent.click(cancelBtn);
    expect(capturedSignal?.aborted).toBe(true);
    await waitFor(() => {
      expect(screen.getByRole('status')).toHaveTextContent('CSV export cancelled.');
      expect(screen.queryByRole('button', { name: 'Cancel export' })).not.toBeInTheDocument();
    });
    expect(createObjectURL).not.toHaveBeenCalled();

    // Start a second export and unmount while in flight -> must abort cleanly without downloading
    fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }));
    await screen.findByRole('button', { name: 'Cancel export' });
    expect(exportCalls).toBe(2);
    const secondSignal = capturedSignal;
    expect(secondSignal?.aborted).toBe(false);

    unmount();
    expect(secondSignal?.aborted).toBe(true);
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it('prevents hyphenated host names from wrapping across narrow lines', async () => {
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [{ ...downHost, name: 'checkout-worker-01' }],
      total: 1,
      limit: 100,
    });
    open('/hosts', <HostsPage user={operator} />);
    const link = await screen.findByRole('link', { name: 'checkout-worker-01' });
    expect(link.className).toContain('whitespace-nowrap');
  });
});
