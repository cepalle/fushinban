// SPDX-License-Identifier: AGPL-3.0-or-later

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import type { AuthUser, ServiceStatus } from '../../api/types';
import { HostsPage } from '../../pages/HostsPage';
import { ServicesPage } from '../../pages/ServicesPage';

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

const open = (address: string, page: React.ReactElement) =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[address]}>{page}</MemoryRouter>
    </QueryClientProvider>,
  );

afterEach(() => vi.restoreAllMocks());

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
    const check = vi.spyOn(api, 'forceCheck').mockResolvedValue({ ok: true });
    open('/services', <ServicesPage user={operator} />);
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Select all visible services' }));
    fireEvent.click(screen.getByRole('button', { name: /recheck/i }));
    await waitFor(() => expect(check).toHaveBeenCalledWith('service', 'web-01', 'HTTP /health'));
  });
});
